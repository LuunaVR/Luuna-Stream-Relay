package relay

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Recording the fallback clip from the live OBS input.
//
// The owner shows the fallback scene in OBS and asks the relay to record it.
// The relay writes exactly what OBS sent (headers and frames, byte for byte)
// into an FLV file, from a closed-GOP keyframe to a keyframe, then validates
// it with the same loader used for configured clips, checks it against the
// running stream, and installs it atomically. Because the clip comes from the
// same encoder with the same settings, its decoder configuration is identical
// to the live stream's, which is what makes a seamless switch possible.
//
// Disk work never touches the channel loop: the loop hands frames to a writer
// goroutine through a bounded queue and aborts the recording rather than
// waiting if the writer falls behind.

const (
	// MaxRecordSeconds is the longest accepted recording; any whole number of seconds from
	// the minimum up to it is accepted. A recording ends at the first keyframe at or after the
	// length asked for, so it can run a little longer.
	MaxRecordSeconds = 60
	defaultMinClip   = 1 // seconds
	recQueueLen      = 8192
	defaultMaxClip   = 256 << 20
	clipFileName     = "fallback.flv"
	clipTempName     = "fallback.recording.tmp"
)

var (
	ErrRecordingDisabled = errors.New("recording is not configured: set data_dir in the relay configuration")
	ErrRecordingBusy     = errors.New("a recording is already in progress")
	ErrRecordingNoInput  = errors.New("OBS is not sending a usable stream, so there is nothing to record")
	ErrRecordingLength   = errors.New("invalid recording length")
)

// ClipPath is where a channel's recorded fallback clip is stored inside dir.
func ClipPath(dir string) string { return filepath.Join(dir, clipFileName) }

// RecordingState is the recorder's state.
type RecordingState string

const (
	RecIdle      RecordingState = "idle"
	RecWaiting   RecordingState = "waiting"   // armed, waiting for the next keyframe
	RecRecording RecordingState = "recording" // writing frames
	RecSaving    RecordingState = "saving"    // validating and installing
)

// RecordingStatus is the recorder's visible state.
type RecordingStatus struct {
	State       RecordingState `json:"state"`
	WantSeconds int            `json:"wantSeconds,omitempty"`
	ElapsedMs   int64          `json:"elapsedMs,omitempty"`
	// Error explains why the last attempt failed. The previous clip is kept.
	Error   string     `json:"error,omitempty"`
	SavedAt *time.Time `json:"savedAt,omitempty"`
}

// FallbackStatus describes the clip currently used for failover.
type FallbackStatus struct {
	Loaded     bool   `json:"loaded"`
	DurationMs int64  `json:"durationMs,omitempty"`
	Bytes      int    `json:"bytes,omitempty"`
	Source     string `json:"source,omitempty"` // "recorded" or "file"
	// A picture and a video that were uploaded are kept whichever fallback is in use.
	SavedImage bool `json:"savedImage,omitempty"`
	SavedVideo bool `json:"savedVideo,omitempty"`
	// ReadyBlack, ReadyImage and ReadyVideo say a prepared clip is kept and fits the encoder settings:
	// it can be switched to at once.
	ReadyBlack bool `json:"readyBlack,omitempty"`
	ReadyImage bool `json:"readyImage,omitempty"`
	ReadyVideo bool `json:"readyVideo,omitempty"`
}

type recMsg struct {
	typ  uint8
	ts   uint32
	body []byte
	end  bool
}

type recording struct {
	want      time.Duration
	gen       uint64
	state     RecordingState
	started   bool
	startDTS  int64
	progress  int64 // ms of recorded video
	startedAt time.Time
	ch        chan recMsg
	cancel    chan struct{}
	metadata  []byte
	headers   []recMsg
}

type recResult struct {
	rec  *recording
	clip *Clip
	tmp  string
	err  error
}

// RecordingLimits reports whether recording is set up and the accepted length
// range in seconds.
func (c *Channel) RecordingLimits() (enabled bool, minSeconds, maxSeconds int) {
	return c.cfg.ClipDir != "", c.cfg.MinClipSeconds, MaxRecordSeconds
}

// StartRecording arms a recording of at least `seconds` seconds of the live
// input. It begins at the next closed-GOP keyframe and ends at one.
func (c *Channel) StartRecording(seconds int) error {
	var err error
	if derr := c.do(func(now time.Time) { err = c.startRecording(seconds, now) }); derr != nil {
		return derr
	}
	return err
}

// CancelRecording stops a recording and discards it. It is idempotent.
func (c *Channel) CancelRecording() error {
	return c.do(func(now time.Time) {
		if c.rec != nil {
			c.abortRecording("cancelled", now)
		}
	})
}

func (c *Channel) startRecording(seconds int, now time.Time) error {
	if c.cfg.ClipDir == "" {
		return ErrRecordingDisabled
	}
	if c.rec != nil {
		return ErrRecordingBusy
	}
	if min := c.cfg.MinClipSeconds; seconds < min || seconds > MaxRecordSeconds {
		return fmt.Errorf("%w: it must be between %d and %d seconds", ErrRecordingLength, min, MaxRecordSeconds)
	}
	i := &c.ing
	if !i.connected || i.stalled || i.lagging || i.problem != "" || i.lb == nil || !i.lb.complete {
		return ErrRecordingNoInput
	}
	if _, ok := i.lb.layout.PrimaryVideo(); !ok {
		return ErrRecordingNoInput
	}
	if err := os.MkdirAll(c.cfg.ClipDir, 0o700); err != nil {
		return errors.New("cannot create the clip folder")
	}
	tmp := filepath.Join(c.cfg.ClipDir, clipTempName)
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errors.New("cannot create the recording file")
	}
	r := &recording{
		want:     time.Duration(seconds) * time.Second,
		gen:      i.gen,
		state:    RecWaiting,
		ch:       make(chan recMsg, recQueueLen),
		cancel:   make(chan struct{}),
		metadata: i.metadata,
	}
	for _, k := range i.lb.layout.Keys() {
		typ := uint8(8)
		if k.Kind == media.KindVideo {
			typ = 9
		}
		r.headers = append(r.headers, recMsg{typ: typ, body: i.lb.layout.Tracks[k].Header})
	}
	c.rec = r
	c.recLast.Error = ""
	go c.runRecorder(r, f, tmp)
	c.event(now, "fallback recording armed (%d s, starts at the next keyframe)", seconds)
	return nil
}

// feedRecording is called for every coded input frame while a recording is
// armed. It never blocks.
func (c *Channel) feedRecording(p *Packet, now time.Time) {
	r := c.rec
	if r == nil || r.state == RecSaving {
		return
	}
	if p.Gen != r.gen {
		c.abortRecording("OBS timestamps restarted during the recording", now)
		return
	}
	primary := false
	if p.IsVideoFrame() && c.ing.lb != nil {
		if pk, ok := c.ing.lb.layout.PrimaryVideo(); ok && pk == p.Info.TrackKey() {
			primary = true
		}
	}
	if !r.started {
		if !(primary && p.RA == media.ClosedRandomAccess) {
			return
		}
		r.started, r.startDTS, r.startedAt, r.state = true, p.DTS, now, RecRecording
		c.event(now, "fallback recording started")
	}
	if p.Info.Kind == media.KindAudio && p.DTS < r.startDTS {
		return
	}
	ts := p.DTS - r.startDTS
	if ts < 0 {
		return
	}
	select {
	case r.ch <- recMsg{typ: p.MsgType, ts: uint32(ts), body: p.Body}:
	default:
		c.abortRecording("the disk could not keep up with the recording", now)
		return
	}
	if !primary {
		return
	}
	r.progress = ts
	// Finish at the first closed-GOP keyframe at or after the requested length;
	// the loader trims the clip to end just before it.
	if p.RA == media.ClosedRandomAccess && ts >= r.want.Milliseconds()-50 {
		r.state = RecSaving
		select {
		case r.ch <- recMsg{end: true}:
		default:
			c.abortRecording("the disk could not keep up with the recording", now)
		}
	}
}

func (c *Channel) abortRecording(reason string, now time.Time) {
	r := c.rec
	if r == nil {
		return
	}
	close(r.cancel)
	c.rec = nil
	c.recLast.Error = reason
	c.event(now, "fallback recording discarded: %s (the previous fallback clip is unchanged)", reason)
}

// runRecorder writes the recording to disk and validates the result. It runs
// outside the channel loop.
func (c *Channel) runRecorder(r *recording, f *os.File, tmp string) {
	fail := func(err error) {
		f.Close()
		_ = os.Remove(tmp)
		select {
		case c.recResults <- recResult{rec: r, err: err}:
		case <-c.quit:
		}
	}
	w, err := media.NewFLVWriter(f)
	if err != nil {
		fail(errors.New("cannot write the recording"))
		return
	}
	if r.metadata != nil {
		if w.WriteTag(media.Tag{Type: 18, Body: r.metadata}) != nil {
			fail(errors.New("cannot write the recording"))
			return
		}
	}
	for _, h := range r.headers {
		if w.WriteTag(media.Tag{Type: h.typ, Body: h.body}) != nil {
			fail(errors.New("cannot write the recording"))
			return
		}
	}
	maxBytes := c.cfg.MaxClipBytes
	written := 0
	for {
		select {
		case m := <-r.ch:
			if m.end {
				if err := w.Flush(); err != nil {
					fail(errors.New("cannot write the recording"))
					return
				}
				goto validate
			}
			written += len(m.body)
			if written > maxBytes {
				fail(errors.New("the recording is larger than the allowed clip size"))
				return
			}
			if w.WriteTag(media.Tag{Type: m.typ, Timestamp: m.ts, Body: m.body}) != nil {
				fail(errors.New("cannot write the recording"))
				return
			}
		case <-r.cancel:
			f.Close()
			_ = os.Remove(tmp)
			return
		case <-c.quit:
			f.Close()
			_ = os.Remove(tmp)
			return
		}
	}
validate:
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		select {
		case c.recResults <- recResult{rec: r, err: errors.New("cannot write the recording")}:
		case <-c.quit:
		}
		return
	}
	in, err := os.Open(tmp)
	if err != nil {
		_ = os.Remove(tmp)
		select {
		case c.recResults <- recResult{rec: r, err: errors.New("cannot read the recording back")}:
		case <-c.quit:
		}
		return
	}
	clip, err := LoadClipFLV("fallback", in, ClipLimits{MaxBytes: maxBytes, MinDuration: int64(c.cfg.MinClipSeconds)*1000 - 100})
	in.Close()
	if err != nil {
		_ = os.Remove(tmp)
		err = fmt.Errorf("the recording is not usable as a fallback: %w", errors.Unwrap(err))
	}
	select {
	case c.recResults <- recResult{rec: r, clip: clip, tmp: tmp, err: err}:
	case <-c.quit:
		_ = os.Remove(tmp)
	}
}

// onRecordResult runs in the channel loop when the writer has finished.
func (c *Channel) onRecordResult(res recResult, now time.Time) {
	if c.rec != res.rec {
		// Cancelled or replaced meanwhile; the writer already cleaned up.
		if res.tmp != "" {
			_ = os.Remove(res.tmp)
		}
		return
	}
	c.rec = nil
	fail := func(msg string) {
		if res.tmp != "" {
			_ = os.Remove(res.tmp)
		}
		c.recLast.Error = msg
		c.event(now, "fallback recording failed: %s (the previous fallback clip is unchanged)", msg)
	}
	if res.err != nil {
		fail(res.err.Error())
		return
	}
	// An active output session has a fixed layout: a clip that does not match it
	// byte for byte would break the failover, so it is refused.
	if c.out.state != OutputIdle && c.out.layout != nil {
		if err := c.out.layout.CheckCompatible(res.clip.Layout); err != nil {
			fail("the recording does not match the running stream: " + err.Error())
			return
		}
	}
	final := filepath.Join(c.cfg.ClipDir, clipFileName)
	if err := os.Rename(res.tmp, final); err != nil {
		fail("cannot save the recording")
		return
	}
	res.clip.Source = "recorded"
	writeClipSource(c.cfg.ClipDir, "recorded")
	c.clip = res.clip
	c.endClipPreview()
	removePreviewFile(c.cfg.ClipDir, "recorded")
	if cb := c.cfg.ClipReady; cb != nil && c.cfg.ClipDir != "" {
		go cb(c.cfg.ClipDir, "recorded")
	}
	t := now
	c.recLast.SavedAt = &t
	c.event(now, "fallback clip recorded and installed (%.1f s)", float64(res.clip.Duration)/1000)
}

// recordingStatus builds the visible recorder state (loop-owned data).
func (c *Channel) recordingStatus(now time.Time) RecordingStatus {
	st := c.recLast
	st.State = RecIdle
	if c.rec != nil {
		st.State = c.rec.state
		st.WantSeconds = int(c.rec.want / time.Second)
		st.ElapsedMs = c.rec.progress
	}
	return st
}

func (c *Channel) fallbackStatus() FallbackStatus {
	st := FallbackStatus{SavedImage: c.savedUpload(GenImage), SavedVideo: c.savedUpload(GenVideo),
		ReadyBlack: c.preparedReady(GenBlack), ReadyImage: c.preparedReady(GenImage), ReadyVideo: c.preparedReady(GenVideo)}
	if c.clip != nil {
		st.Loaded, st.DurationMs, st.Bytes, st.Source = true, c.clip.Duration, c.clip.Bytes, c.clip.Source
	}
	return st
}

// LoadClipFile loads and validates a clip file from disk.
func LoadClipFile(path, source string, lim ClipLimits) (*Clip, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	clip, err := LoadClipFLV("fallback", f, lim)
	if err != nil {
		return nil, err
	}
	clip.Source = source
	return clip, nil
}
