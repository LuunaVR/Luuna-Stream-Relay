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

// Generated fallback clips: a black screen or a still image, prepared by the
// relay itself.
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
	// Generate returns the clip as FLV bytes. Image is only used for GenImage.
	// padKbps > 0 pads the clip with filler data up to that average bitrate,
	// as a constant-bitrate encoder does (see Config.PadKbps).
	Generate(ctx context.Context, ref any, kind GenKind, image []byte, padKbps int) ([]byte, error)
	// CheckImage validates an upload cheaply (no decoding of the pixels).
	CheckImage(data []byte) error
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
)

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
}

const (
	referenceFileName = "reference.bin"
	rateFileName      = "reference.rate"
	maxPadKbps        = 12000
	sourceFileName    = "fallback.json"
	imageFileName     = "fallback-image.bin"
	genTempName       = "fallback.generating.tmp"
	genTimeout        = 3 * time.Minute
	autoBlackGrace    = 5 * time.Second
)

type genJob struct {
	kind GenKind
	auto bool
}

type genResult struct {
	job  *genJob
	clip *Clip
	tmp  string
	err  error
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
		if json.Unmarshal(b, &f) == nil && (f.Source == "recorded" || f.Source == string(GenBlack) || f.Source == string(GenImage)) {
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
	if c.clip != nil && (c.clip.Source == string(GenBlack) || c.clip.Source == string(GenImage)) && oldKey != "" {
		c.regenerate(now)
	}
}

// regenerate prepares the current generated clip again from the saved request.
func (c *Channel) regenerate(now time.Time) {
	kind := GenKind(c.clip.Source)
	var img []byte
	if kind == GenImage {
		b, err := os.ReadFile(filepath.Join(c.cfg.ClipDir, imageFileName))
		if err != nil {
			return
		}
		img = b
	}
	if err := c.startGeneration(kind, img, true, now); err != nil {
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
	if err := c.startGeneration(GenBlack, nil, true, now); err == nil {
		c.event(now, "no fallback clip yet: preparing a black screen")
	}
}

// StartGeneration prepares a black screen or an image as the fallback clip. It
// returns as soon as the job is queued; the clip is installed when ready and
// the progress is visible in Status().Generation.
func (c *Channel) StartGeneration(kind GenKind, image []byte) error {
	if kind == GenImage {
		if c.cfg.Generator == nil {
			return ErrGenerationDisabled
		}
		if err := c.cfg.Generator.CheckImage(image); err != nil {
			return fmt.Errorf("%w: %v", ErrGenerationBadRequest, err)
		}
	}
	var out error
	if err := c.do(func(now time.Time) { out = c.startGeneration(kind, image, false, now) }); err != nil {
		return err
	}
	return out
}

func (c *Channel) startGeneration(kind GenKind, image []byte, auto bool, now time.Time) error {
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
	job := &genJob{kind: kind, auto: auto}
	c.gen = job
	c.genLast.Error = ""
	ref, dir := c.ref, c.cfg.ClipDir
	maxBytes := c.cfg.MaxClipBytes
	pad := c.padKbps()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), genTimeout)
		defer cancel()
		res := genResult{job: job}
		flv, err := g.Generate(ctx, ref, kind, image, pad)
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
				res.clip, res.tmp = clip, tmp
				if kind == GenImage {
					_ = writeFileAtomic(filepath.Join(dir, imageFileName), image)
				}
			}
		}
		select {
		case c.genResults <- res:
		case <-c.quit:
			if res.tmp != "" {
				_ = os.Remove(res.tmp)
			}
		}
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
	name := "black screen"
	if res.job.kind == GenImage {
		name = "picture"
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
		st.State, st.Kind = GenWorking, c.gen.kind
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
