package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Generated fallback clips: a black screen, a still image or an uploaded video,
// prepared by the relay itself.
//
// The relay learns the user's real encoder settings from the OBS stream (a
// "reference") and keeps them on disk. A generator (see internal/clipgen)
// turns the reference plus a request into a clip file that carries OBS's exact
// decoder configuration, so the seamless switch works without recording
// anything. The relay does not depend on the generator's code: it only knows
// the small interface below, which keeps the heavy work (FFmpeg, encoding) out
// of the channel loop and out of this package.

// GenKind is what to generate.
type GenKind string

const (
	GenBlack GenKind = "black"
	GenImage GenKind = "image"
	GenVideo GenKind = "video"
)

// StreamObserver learns a reference from OBS's messages.
type StreamObserver interface {
	Add(msgType uint8, dtsMs int64, body []byte)
	// Reference returns the learned reference once enough of the stream was
	// seen (ready=false: keep feeding). An error means this stream cannot be
	// supported; the observer is then dropped until OBS reconnects.
	Reference() (ref any, ready bool, err error)
}

// ClipGenerator prepares clips from a reference.
type ClipGenerator interface {
	// Available reports why generation cannot run on this host (nil if it can).
	Available() error
	NewObserver() StreamObserver
	// Generate returns the clip as FLV bytes. upload is the picture for GenImage
	// and the video file for GenVideo, and is unused for GenBlack.
	// padKbps > 0 pads the clip with filler data up to that average bitrate,
	// as a constant-bitrate encoder does (see Config.PadKbps).
	Generate(ctx context.Context, ref any, kind GenKind, upload []byte, padKbps int) ([]byte, error)
	// CheckImage validates an upload cheaply (no decoding of the pixels).
	CheckImage(data []byte) error
	// CheckVideo validates an upload cheaply (size, container, codec, picture
	// size, frame rate and length, without decoding the pictures). The error's
	// text is written for the person who chose the file.
	CheckVideo(data []byte) error
	// ReferenceKey identifies the decoder configuration of a reference; two
	// references with the same key produce interchangeable clips.
	ReferenceKey(ref any) string
	MarshalReference(ref any) ([]byte, error)
	UnmarshalReference(b []byte) (any, error)
}

// Errors of the generation API.
var (
	ErrGenerationBusy       = errors.New("a fallback is already being prepared")
	ErrGenerationDisabled   = errors.New("preparing fallback clips is not set up: set data_dir in the relay configuration")
	ErrGenerationNoFFmpeg   = errors.New("preparing fallback clips needs FFmpeg with x265 on the relay host")
	ErrGenerationNeedsOBS   = errors.New("OBS has not connected yet, so the relay does not know your encoder settings")
	ErrGenerationBadRequest = errors.New("the request is not valid")
	ErrGenerationNoSaved    = errors.New("there is no saved upload to use")
)

// BadRequestReason is the part of an ErrGenerationBadRequest error that says what
// is wrong with the upload (for the person who made it).
func BadRequestReason(err error) string {
	return strings.TrimPrefix(err.Error(), ErrGenerationBadRequest.Error()+": ")
}

// GenerationState is the visible state of the generator.
type GenerationState string

const (
	GenIdle    GenerationState = "idle"
	GenWorking GenerationState = "working"
)

// GenerationStatus is shown in the channel status.
type GenerationStatus struct {
	State GenerationState `json:"state"`
	Kind  GenKind         `json:"kind,omitempty"`
	// Available says whether a clip can be prepared right now; if not, Reason
	// is "disabled", "no_ffmpeg", "needs_obs" or "unsupported_stream".
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	Error     string `json:"error,omitempty"`
	// Cached says the clip being switched to was prepared before and is only being loaded.
	Cached bool `json:"cached,omitempty"`
}

const (
	referenceFileName = "reference.bin"
	rateFileName      = "reference.rate"
	maxPadKbps        = 12000
	sourceFileName    = "fallback.json"
	imageFileName     = "fallback-image.bin"
	videoFileName     = "fallback-video.bin"
	genTempName       = "fallback.generating.tmp"
	genTimeout        = 3 * time.Minute
	// A video takes much longer; the generator bounds its own work (20 minutes), this
	// is the outer limit that lets it say so itself.
	videoGenTimeout = 22 * time.Minute
	autoBlackGrace  = 5 * time.Second
)

// ---------------------------------------------------- prepared clip cache --
// A prepared picture or video is kept next to its upload (prepared-<kind>.flv and .json), so
// choosing it again, after something else was in use, loads it at once instead of preparing it
// again (a long video takes many minutes). It is used only while it still fits: the same encoder
// settings, the same padding and the same upload.

type preparedMeta struct {
	RefKey string `json:"refKey"`
	Pad    int    `json:"pad"`
}

func preparedNames(kind GenKind) (clip, meta string) {
	return "prepared-" + string(kind) + ".flv", "prepared-" + string(kind) + ".json"
}

// savePrepared keeps a prepared clip for later. Failing to is not an error: it only means the
// next choice of it prepares it again.
func savePrepared(dir string, kind GenKind, flv []byte, m preparedMeta) {
	cn, mn := preparedNames(kind)
	if writeFileAtomic(filepath.Join(dir, cn), flv) != nil {
		return
	}
	b, _ := json.Marshal(m)
	if writeFileAtomic(filepath.Join(dir, mn), b) != nil {
		_ = os.Remove(filepath.Join(dir, cn))
	}
}

// preparedFits says whether the kept prepared clip of a kind is for these encoder settings and
// this padding. (A new upload replaces the upload and the kept clip together.)
func preparedFits(dir string, kind GenKind, want preparedMeta) bool {
	_, mn := preparedNames(kind)
	b, err := os.ReadFile(filepath.Join(dir, mn))
	if err != nil {
		return false
	}
	var have preparedMeta
	return json.Unmarshal(b, &have) == nil && have == want
}

func removePrepared(dir string, kind GenKind) {
	cn, mn := preparedNames(kind)
	_ = os.Remove(filepath.Join(dir, cn))
	_ = os.Remove(filepath.Join(dir, mn))
	removePreviewFile(dir, string(kind))
}

// removePreviewFile deletes the kept 480p preview of a clip (it is made again for the next clip).
func removePreviewFile(dir, source string) {
	_ = os.Remove(filepath.Join(dir, "preview-"+source+".mp4"))
}

// FallbackPreviewPath is the kept 480p preview of the fallback clip in use, when there is one. When
// there is none it is asked for in the background (ClipReady), so the next look finds it.
func (c *Channel) FallbackPreviewPath() (string, bool) {
	var path string
	var ok bool
	_ = c.do(func(time.Time) {
		if c.clip == nil || c.cfg.ClipDir == "" {
			return
		}
		p := filepath.Join(c.cfg.ClipDir, "preview-"+c.clip.Source+".mp4")
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			path, ok = p, true
			return
		}
		if c.cfg.ClipReady != nil && (c.clip.Source == "black" || c.clip.Source == "image" || c.clip.Source == "video" || c.clip.Source == "recorded") {
			go c.cfg.ClipReady(c.cfg.ClipDir, c.clip.Source)
		}
	})
	return path, ok
}

type genJob struct {
	kind    GenKind
	auto    bool
	install bool // switch to the clip when it is ready; otherwise it is only kept for later
	cached  bool // the kept clip is loaded, nothing is prepared
}

type genResult struct {
	job      *genJob
	clip     *Clip
	tmp      string
	prepOnly bool // prepared and kept, not switched to
	err      error
}

// ------------------------------------------------------- saved clip source --

type clipSourceFile struct {
	Source string `json:"source"`
}

func writeClipSource(dir, source string) {
	if dir == "" {
		return
	}
	b, _ := json.Marshal(clipSourceFile{Source: source})
	_ = writeFileAtomic(filepath.Join(dir, sourceFileName), b)
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// LoadSavedClip loads the clip saved in dir (recorded or generated) with the
// source it was saved with.
func LoadSavedClip(dir string, lim ClipLimits) (*Clip, error) {
	source := "recorded"
	if b, err := os.ReadFile(filepath.Join(dir, sourceFileName)); err == nil {
		var f clipSourceFile
		if json.Unmarshal(b, &f) == nil && (f.Source == "recorded" || f.Source == string(GenBlack) || f.Source == string(GenImage) || f.Source == string(GenVideo)) {
			source = f.Source
		}
	}
	return LoadClipFile(ClipPath(dir), source, lim)
}

// ------------------------------------------------------------- the channel --

// resetObserver starts learning the stream of a new connection from scratch.
func (c *Channel) resetObserver() {
	if c.cfg.Generator == nil {
		return
	}
	c.obs = c.cfg.Generator.NewObserver()
	c.obsVideo = 0
	c.refErr = ""
}

// observe is called from the loop for every ingest packet until a reference has
// been learned for this connection.
func (c *Channel) observe(p *Packet) {
	if c.obs == nil {
		return
	}
	c.obs.Add(p.MsgType, p.DTS, p.Body)
	if p.MsgType != 9 {
		return
	}
	c.obsVideo++
	if c.obsVideo%30 != 0 {
		return
	}
	ref, ready, err := c.obs.Reference()
	if err != nil {
		c.obs = nil
		c.refErr = err.Error()
		c.event(time.Now(), "cannot learn the encoder settings for generated fallbacks: %s", c.refErr)
		return
	}
	if !ready {
		return
	}
	c.obs = nil
	c.refErr = ""
	c.setReference(ref, time.Now())
}

func (c *Channel) setReference(ref any, now time.Time) {
	g := c.cfg.Generator
	oldKey := ""
	if c.ref != nil {
		oldKey = g.ReferenceKey(c.ref)
	}
	c.ref = ref
	newKey := g.ReferenceKey(ref)
	// The input bitrate measured while learning is what padding follows.
	c.noteInputRate()
	if c.cfg.ClipDir != "" {
		if b, err := g.MarshalReference(ref); err == nil && os.MkdirAll(c.cfg.ClipDir, 0o700) == nil {
			_ = writeFileAtomic(filepath.Join(c.cfg.ClipDir, referenceFileName), b)
		}
	}
	if oldKey == newKey {
		return
	}
	c.event(now, "learned the encoder settings from OBS")
	// A generated clip made for other encoder settings no longer matches:
	// prepare it again for the new ones.
	if c.clip != nil && (c.clip.Source == string(GenBlack) || c.clip.Source == string(GenImage) || c.clip.Source == string(GenVideo)) && oldKey != "" {
		c.regenerate(now)
	}
}

// regenerate prepares the current generated clip again from the saved request.
func (c *Channel) regenerate(now time.Time) {
	kind := GenKind(c.clip.Source) // an image or video is made again from its saved upload
	if err := c.startGeneration(kind, nil, true, true, now); err != nil {
		c.event(now, "could not prepare the fallback again for the new encoder settings: %s", err.Error())
		return
	}
	c.event(now, "preparing the fallback again for the new encoder settings")
}

// maybeAutoBlack prepares a black screen once when there is no fallback at all.
func (c *Channel) maybeAutoBlack(now time.Time) {
	// The grace period lets the starter install a configured clip file first.
	grace := c.cfg.AutoBlackDelay
	if grace == 0 {
		grace = autoBlackGrace
	}
	if now.Sub(c.created) < grace {
		return
	}
	if c.autoBlackTried || c.clip != nil || c.ref == nil || c.gen != nil || c.cfg.Generator == nil || c.cfg.ClipDir == "" || c.genAvailErr != nil {
		return
	}
	c.autoBlackTried = true
	if err := c.startGeneration(GenBlack, nil, true, true, now); err == nil {
		c.event(now, "no fallback clip yet: preparing a black screen")
	}
}

// uploadFileName is where the upload a generated clip was made from is kept (so
// the clip can be made again for other encoder settings); empty for kinds that
// have none.
func uploadFileName(kind GenKind) string {
	switch kind {
	case GenImage:
		return imageFileName
	case GenVideo:
		return videoFileName
	}
	return ""
}

// DeleteFallback deletes what is saved for the fallback. With no kind it drops the
// clip in use (a picture, a video or a recording) and keeps the uploads, so the
// stream goes back to the default, a black screen, which is prepared again at once
// (or as soon as OBS has connected, if the relay does not know its settings yet).
// With GenImage or GenVideo it deletes the saved upload of that kind for good, and
// does the same if the clip in use was made from it. An upload is otherwise kept
// whichever fallback is in use, so choosing one again needs no new upload.
func (c *Channel) DeleteFallback(kind GenKind) error {
	var out error
	if err := c.do(func(now time.Time) {
		switch {
		case c.gen != nil:
			out = ErrGenerationBusy
			return
		case c.rec != nil:
			out = ErrRecordingBusy
			return
		}
		dir := c.cfg.ClipDir
		inUse := c.clip != nil
		switch kind {
		case GenImage, GenVideo:
			if dir != "" {
				_ = os.Remove(filepath.Join(dir, uploadFileName(kind)))
				removePrepared(dir, kind)
			}
			inUse = inUse && c.clip.Source == string(kind)
			c.event(now, "saved %s deleted", map[GenKind]string{GenImage: "picture", GenVideo: "video"}[kind])
		}
		if !inUse {
			return
		}
		if dir != "" {
			for _, name := range []string{clipFileName, sourceFileName} {
				_ = os.Remove(filepath.Join(dir, name))
			}
			if c.clip != nil {
				removePreviewFile(dir, c.clip.Source)
			}
		}
		c.clip = nil
		c.endClipPreview()
		c.autoBlackTried = false
		c.event(now, "fallback deleted: back to the black screen")
		if err := c.startGeneration(GenBlack, nil, true, true, now); err == nil {
			c.autoBlackTried = true
		}
	}); err != nil {
		return err
	}
	return out
}

// preparedReady says a prepared clip of the kind is kept for the current encoder settings.
func (c *Channel) preparedReady(kind GenKind) bool {
	g := c.cfg.Generator
	if g == nil || c.ref == nil || c.cfg.ClipDir == "" {
		return false
	}
	if name := uploadFileName(kind); name != "" && !c.savedUpload(kind) {
		return false
	}
	return preparedFits(c.cfg.ClipDir, kind, preparedMeta{RefKey: g.ReferenceKey(c.ref), Pad: c.padKbps()})
}

// savedUpload says whether the upload of a kind is kept.
func (c *Channel) savedUpload(kind GenKind) bool {
	name := uploadFileName(kind)
	if name == "" || c.cfg.ClipDir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(c.cfg.ClipDir, name))
	return err == nil
}

// OpenSavedVideo opens the video the streamer uploaded, as it was uploaded (not the prepared
// clip), for them to download. ErrGenerationNoSaved when there is none. The caller closes it.
func (c *Channel) OpenSavedVideo() (*os.File, int64, error) {
	if c.cfg.ClipDir == "" {
		return nil, 0, ErrGenerationNoSaved
	}
	f, err := os.Open(filepath.Join(c.cfg.ClipDir, videoFileName))
	if err != nil {
		return nil, 0, ErrGenerationNoSaved
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, 0, ErrGenerationNoSaved
	}
	return f, st.Size(), nil
}

// StartGeneration prepares a black screen, an image or an uploaded video as the
// fallback clip. It returns as soon as the job is queued; the clip is installed
// when ready and the progress is visible in Status().Generation.
func (c *Channel) StartGeneration(kind GenKind, upload []byte) error {
	return c.generate(kind, upload, true)
}

// PrepareGeneration prepares an uploaded picture or video and keeps it, without switching the
// fallback to it: the streamer chooses when to use it, after it is ready (see StartGeneration with
// no upload, which switches to a kept clip at once).
func (c *Channel) PrepareGeneration(kind GenKind, upload []byte) error {
	if upload == nil || (kind != GenImage && kind != GenVideo) {
		return ErrGenerationBadRequest
	}
	return c.generate(kind, upload, false)
}

func (c *Channel) generate(kind GenKind, upload []byte, install bool) error {
	// An image or video with no upload in the call is the one kept from before.
	if (kind == GenImage || kind == GenVideo) && upload != nil {
		if c.cfg.Generator == nil {
			return ErrGenerationDisabled
		}
		check := c.cfg.Generator.CheckImage
		if kind == GenVideo {
			check = c.cfg.Generator.CheckVideo
		}
		if err := check(upload); err != nil {
			return fmt.Errorf("%w: %v", ErrGenerationBadRequest, err)
		}
	}
	var out error
	if err := c.do(func(now time.Time) { out = c.startGeneration(kind, upload, false, install, now) }); err != nil {
		return err
	}
	return out
}

func (c *Channel) startGeneration(kind GenKind, upload []byte, auto, install bool, now time.Time) error {
	g := c.cfg.Generator
	switch {
	case g == nil || c.cfg.ClipDir == "":
		return ErrGenerationDisabled
	case c.genAvailErr != nil:
		return ErrGenerationNoFFmpeg
	case c.ref == nil:
		return ErrGenerationNeedsOBS
	case c.gen != nil:
		return ErrGenerationBusy
	}
	fresh := upload != nil
	if !fresh && uploadFileName(kind) != "" && !c.savedUpload(kind) {
		return ErrGenerationNoSaved
	}
	job := &genJob{kind: kind, auto: auto, install: install}
	c.gen = job
	c.genLast.Error = ""
	ref, dir := c.ref, c.cfg.ClipDir
	maxBytes := c.cfg.MaxClipBytes
	pad := c.padKbps()
	want := preparedMeta{RefKey: g.ReferenceKey(ref), Pad: pad}
	// A kept clip that fits is loaded, not prepared again.
	job.cached = !fresh && install && preparedFits(dir, kind, want)
	timeout := genTimeout
	if kind == GenVideo {
		timeout = videoGenTimeout
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		res := genResult{job: job}
		send := func() {
			select {
			case c.genResults <- res:
			case <-c.quit:
				if res.tmp != "" {
					_ = os.Remove(res.tmp)
				}
			}
		}
		// The prepared clip kept from the last time, when it still fits: no preparing again.
		if job.cached {
			cn, _ := preparedNames(kind)
			tmp := filepath.Join(dir, genTempName)
			if b, rerr := os.ReadFile(filepath.Join(dir, cn)); rerr == nil && os.WriteFile(tmp, b, 0o600) == nil {
				if clip, lerr := LoadClipFile(tmp, string(kind), ClipLimits{MaxBytes: maxBytes}); lerr == nil {
					res.clip, res.tmp = clip, tmp
					send()
					return
				}
				_ = os.Remove(tmp)
			}
			removePrepared(dir, kind) // unreadable: prepare it again
		}
		data := upload
		if name := uploadFileName(kind); !fresh && name != "" {
			b, rerr := os.ReadFile(filepath.Join(dir, name))
			if rerr != nil {
				res.err = errors.New("the saved upload cannot be read")
				send()
				return
			}
			data = b
		}
		flv, err := g.Generate(ctx, ref, kind, data, pad)
		switch {
		case err != nil:
			res.err = err
		default:
			tmp := filepath.Join(dir, genTempName)
			if werr := os.MkdirAll(dir, 0o700); werr != nil {
				res.err = errors.New("cannot save the prepared clip")
			} else if werr := os.WriteFile(tmp, flv, 0o600); werr != nil {
				res.err = errors.New("cannot save the prepared clip")
			} else if clip, lerr := LoadClipFile(tmp, string(kind), ClipLimits{MaxBytes: maxBytes}); lerr != nil {
				_ = os.Remove(tmp)
				res.err = fmt.Errorf("the prepared clip was refused: %v", lerr)
			} else {
				if name := uploadFileName(kind); name != "" && fresh {
					_ = writeFileAtomic(filepath.Join(dir, name), upload)
				}
				savePrepared(dir, kind, flv, want)
				removePreviewFile(dir, string(kind)) // the old preview is of the old clip
				if cb := c.cfg.ClipReady; cb != nil {
					go cb(dir, string(kind))
				}
				if install {
					res.clip, res.tmp = clip, tmp
				} else {
					_ = os.Remove(tmp)
					res.prepOnly = true
				}
			}
		}
		send()
	}()
	return nil
}

// onGenerationResult runs in the loop when the generator has finished.
func (c *Channel) onGenerationResult(res genResult, now time.Time) {
	if c.gen != res.job {
		if res.tmp != "" {
			_ = os.Remove(res.tmp)
		}
		return
	}
	c.gen = nil
	fail := func(msg string) {
		if res.tmp != "" {
			_ = os.Remove(res.tmp)
		}
		c.genLast.Error = msg
		c.event(now, "preparing the fallback failed: %s (the previous clip is unchanged)", msg)
	}
	if res.err != nil {
		fail(res.err.Error())
		return
	}
	if res.prepOnly {
		c.event(now, "%s prepared and kept, not switched to yet", map[GenKind]string{GenImage: "picture", GenVideo: "video"}[res.job.kind])
		return
	}
	if c.out.state != OutputIdle && c.out.layout != nil {
		if err := c.out.layout.CheckCompatible(res.clip.Layout); err != nil {
			fail("the prepared clip does not match the running stream: " + err.Error())
			return
		}
	}
	if err := os.Rename(res.tmp, filepath.Join(c.cfg.ClipDir, clipFileName)); err != nil {
		fail("cannot save the prepared clip")
		return
	}
	writeClipSource(c.cfg.ClipDir, string(res.job.kind))
	c.clip = res.clip
	c.endClipPreview()
	name := "black screen"
	switch res.job.kind {
	case GenImage:
		name = "picture"
	case GenVideo:
		name = "video"
	}
	if res.job.cached {
		c.event(now, "fallback %s switched on (%.1f s)", name, float64(res.clip.Duration)/1000)
		return
	}
	c.event(now, "fallback %s prepared and installed (%.1f s)", name, float64(res.clip.Duration)/1000)
}

// padKbps is the average bitrate generated clips are padded to: a fixed value
// from the configuration, the input bitrate measured when the encoder settings
// were learned (default), or none.
func (c *Channel) padKbps() int {
	switch {
	case c.cfg.PadKbps < 0:
		return 0
	case c.cfg.PadKbps > 0:
		return min(c.cfg.PadKbps, maxPadKbps)
	}
	if c.refKbps == 0 && c.rateIn > 0 {
		c.noteInputRate() // not measurable yet when the settings were learned
	}
	return c.refKbps
}

// noteInputRate remembers the measured input bitrate (capped) as the padding
// target and saves it next to the learned encoder settings.
func (c *Channel) noteInputRate() {
	kbps := int(c.rateIn / 1000)
	if kbps <= 0 {
		return
	}
	if kbps > maxPadKbps {
		kbps = maxPadKbps
	}
	c.refKbps = kbps
	if c.cfg.ClipDir != "" && os.MkdirAll(c.cfg.ClipDir, 0o700) == nil {
		_ = writeFileAtomic(filepath.Join(c.cfg.ClipDir, rateFileName), []byte(strconv.Itoa(kbps)))
	}
}

// generationStatus builds the visible generator state (loop-owned data).
func (c *Channel) generationStatus() GenerationStatus {
	st := c.genLast
	st.State = GenIdle
	st.Kind = ""
	if c.gen != nil {
		st.State, st.Kind, st.Cached = GenWorking, c.gen.kind, c.gen.cached
	}
	st.Available, st.Reason = true, ""
	switch {
	case c.cfg.Generator == nil || c.cfg.ClipDir == "":
		st.Available, st.Reason = false, "disabled"
	case c.genAvailErr != nil:
		st.Available, st.Reason = false, "no_ffmpeg"
	case c.ref == nil && c.refErr != "":
		st.Available, st.Reason = false, "unsupported_stream"
		if st.Error == "" {
			st.Error = c.refErr
		}
	case c.ref == nil:
		st.Available, st.Reason = false, "needs_obs"
	}
	return st
}

// loadSavedReference restores the reference learned in an earlier run.
func (c *Channel) loadSavedReference() {
	g := c.cfg.Generator
	if g == nil || c.cfg.ClipDir == "" {
		return
	}
	b, err := os.ReadFile(filepath.Join(c.cfg.ClipDir, referenceFileName))
	if err != nil {
		return
	}
	if ref, err := g.UnmarshalReference(b); err == nil {
		c.ref = ref
		if rb, err := os.ReadFile(filepath.Join(c.cfg.ClipDir, rateFileName)); err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(rb))); err == nil && n > 0 && n <= maxPadKbps {
				c.refKbps = n
			}
		}
	}
}
