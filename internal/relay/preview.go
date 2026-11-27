package relay

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// The preview: a copy of the video that is going out, for the dashboard. It costs
// nothing until somebody opens it: the channel keeps no copy and does no work for it
// unless a PreviewFeed is attached, and a feed that is not read is cut loose rather
// than slowing the stream down.
var (
	// ErrPreviewBusy means a preview of this channel is already open.
	ErrPreviewBusy = errors.New("a preview of this channel is already open")
)

// previewQueue is how many frames may wait for the reader before the feed skips
// ahead to the next keyframe (about two seconds at 60 fps).
const previewQueue = 256

// previewAudioQueue is how many AAC frames (about 21 ms each) may wait for the reader. It is
// large enough for the time FFmpeg takes to open the sound after the picture.
const previewAudioQueue = 1024

// PreviewStream describes the video of the feed: what a decoder needs to start.
type PreviewStream struct {
	Codec      string // FourCC: hvc1 or avc1
	Config     []byte // the decoder configuration record (hvcC or avcC)
	LengthSize int    // NAL length prefix size
	Fps        float64
	// AudioConfig is the AudioSpecificConfig of the sound that comes with the feed (the first
	// audio track: AAC-LC), or nil when the preview has no sound to play.
	AudioConfig []byte
}

// PreviewAudioFrame is one raw AAC frame with the timestamp (ms) of the same timeline as the
// picture.
type PreviewAudioFrame struct {
	DTS     int64
	Payload []byte // read-only
}

// previewAudio finds the sound a preview can carry: the lowest-numbered audio track, when it
// is AAC-LC (the mix the stream's viewers hear). Anything else gives no sound.
func previewAudio(l *Layout) (media.TrackKey, []byte, bool) {
	for _, k := range l.Keys() {
		if k.Kind != media.KindAudio {
			continue
		}
		tc := l.Tracks[k]
		if tc.Codec == media.FourCCAAC && len(tc.Config) >= 2 && tc.Config[0]>>3 == 2 {
			return k, tc.Config, true
		}
		return media.TrackKey{}, nil, false
	}
	return media.TrackKey{}, nil, false
}

// PreviewFrame is one access unit: length-prefixed NAL units, with the timestamps
// of the outgoing stream (milliseconds, continuous across fallback switches).
type PreviewFrame struct {
	Key     bool
	DTS     int64
	CTS     int32  // presentation time minus DTS
	Payload []byte // read-only
}

// PreviewFeed delivers the outgoing video until it is closed or the stream ends.
type PreviewFeed struct {
	Stream PreviewStream
	// Frames starts at a keyframe. If the reader falls behind, frames are skipped
	// and the feed resumes at the next keyframe, so a decoder never sees a gap in
	// the middle of a picture group.
	Frames <-chan PreviewFrame
	// Audio carries the sound (nil when the preview has none). It starts with the first
	// frame at or after the first picture, so both begin together.
	Audio <-chan PreviewAudioFrame

	// FromInput says the feed is what OBS sends (no stream is running); FromClip says
	// it is the fallback itself (no stream and no OBS); otherwise it is what goes out.
	// The feed ends when that changes, and the viewer opens a new one.
	FromInput bool
	FromClip  bool
	// Chosen says the viewer asked for the fallback (OpenFallbackPreview): it keeps playing
	// whatever OBS and the stream do, and ends only when the fallback clip is replaced.
	Chosen bool

	c       *Channel
	gen     uint64 // for a feed of the input: the connection it follows
	ch      chan PreviewFrame
	ach     chan PreviewAudioFrame
	audio   media.TrackKey // the track the sound is taken from
	started bool           // the first picture has been queued
	startAt int64          // its timestamp
	done    chan struct{}
	once    sync.Once
	needKey bool // only touched on the channel loop
	skipped atomic.Uint64
}

// Done is closed when the feed ends (closed, or the outgoing stream stopped).
func (f *PreviewFeed) Done() <-chan struct{} { return f.done }

// Skipped is how many frames were dropped because the reader was too slow.
func (f *PreviewFeed) Skipped() uint64 { return f.skipped.Load() }

// Close detaches the feed. The channel does no more work for it.
func (f *PreviewFeed) Close() {
	f.once.Do(func() {
		close(f.done)
		_ = f.c.do(func(time.Time) {
			if f.c.preview == f {
				f.c.preview = nil
			}
		})
	})
}

// end is called on the channel loop when the stream stops.
func (f *PreviewFeed) end() {
	f.once.Do(func() { close(f.done) })
}

// OpenPreview attaches a feed: to the outgoing video while a stream is running,
// otherwise to what OBS is sending, and with no OBS to the fallback itself (nothing
// goes to the destination for that). A preview that is already open is replaced, so
// closing the window and opening it again never finds the channel busy.
func (c *Channel) OpenPreview() (*PreviewFeed, error) { return c.openPreview(false) }

// OpenFallbackPreview attaches a feed to the fallback clip itself, whatever else is going
// on: so a streamer can look at the fallback they uploaded or recorded while OBS is sending
// or a stream is running (nothing goes to the destination for it). It replaces a preview
// that is already open. ErrNoInput when there is no fallback clip yet.
func (c *Channel) OpenFallbackPreview() (*PreviewFeed, error) { return c.openPreview(true) }

func (c *Channel) openPreview(fallback bool) (*PreviewFeed, error) {
	var f *PreviewFeed
	var opErr error
	err := c.do(func(now time.Time) {
		var layout *Layout
		fromInput, fromClip := false, false
		switch {
		case fallback:
			if c.clip == nil || c.clip.Layout == nil || len(c.clip.Packets) == 0 {
				opErr = ErrNoInput
				return
			}
			layout, fromClip = c.clip.Layout, true
		case c.out.state != OutputIdle && c.out.layout != nil:
			layout = c.out.layout
		case c.ing.connected && c.ing.problem == "" && c.ing.lb != nil && c.ing.lb.complete:
			layout, fromInput = c.ing.lb.layout, true
		case c.clip != nil && c.clip.Layout != nil && len(c.clip.Packets) > 0:
			layout, fromClip = c.clip.Layout, true
		default:
			opErr = ErrNoInput
			return
		}
		if c.preview != nil {
			c.preview.end()
			c.preview = nil
		}
		pk, ok := layout.PrimaryVideo()
		if !ok {
			opErr = ErrNoInput
			return
		}
		tc := layout.Tracks[pk]
		st := PreviewStream{Codec: tc.Codec, Config: tc.Config, LengthSize: tc.LengthSize}
		if fd := c.ingestFrameDuration(); fd > 0 {
			st.Fps = 1000 / fd
		}
		if fromClip && c.clip.FrameDuration > 0 {
			st.Fps = 1000 / c.clip.FrameDuration
		}
		ch := make(chan PreviewFrame, previewQueue)
		var ach chan PreviewAudioFrame
		ak, asc, hasAudio := previewAudio(layout)
		if hasAudio {
			st.AudioConfig = asc
			ach = make(chan PreviewAudioFrame, previewAudioQueue)
		}
		f = &PreviewFeed{Stream: st, audio: ak, ach: ach, Frames: ch, Audio: ach, FromInput: fromInput, FromClip: fromClip, Chosen: fallback, c: c, ch: ch, done: make(chan struct{}), needKey: true, gen: c.ing.gen}
		c.preview = f
		if fromClip {
			go f.playClip(c.clip, pk)
		}
	})
	if err != nil {
		return nil, err
	}
	return f, opErr
}

// previewOfferInput hands a packet OBS just sent to a preview of the input. Called on
// the channel loop. A new timestamp generation (OBS restarted its clock) ends the feed.
func (c *Channel) previewOfferInput(p *Packet) {
	f := c.preview
	if f == nil || !f.fromInputFeed() || p.Info.Type != media.TypeCodedFrames || (p.Info.Kind != media.KindVideo && p.Info.Kind != media.KindAudio) {
		return
	}
	if c.out.state != OutputIdle || p.Gen != f.gen {
		c.closePreview() // the stream started, or the input's timeline restarted
		return
	}
	if p.Info.Kind == media.KindAudio {
		f.offerAudio(p.Info.TrackKey(), p.DTS, p.Info.Payload)
		return
	}
	if pk, ok := c.ing.lb.layout.PrimaryVideo(); !ok || pk != p.Info.TrackKey() {
		return
	}
	f.offer(PreviewFrame{Key: p.RA == media.ClosedRandomAccess, DTS: p.DTS, CTS: p.Info.CTS, Payload: p.Info.Payload})
}

func (f *PreviewFeed) fromInputFeed() bool { return f.FromInput }

// endInputPreview ends a preview that is not of the outgoing video (the stream
// started, or OBS connected or left): the viewer's page opens a new one.
func (c *Channel) endInputPreview() {
	if c.preview != nil && !c.preview.Chosen && (c.preview.FromInput || c.preview.FromClip) {
		c.closePreview()
	}
}

// endClipPreview ends a preview of the fallback clip when the clip is replaced or deleted
// (the viewer's page opens a new one, of the new clip).
func (c *Channel) endClipPreview() {
	if c.preview != nil && c.preview.FromClip {
		c.closePreview()
	}
}

// playClip feeds the fallback clip, in a loop at its own pace, until the feed ends.
// The clip never changes once loaded, so this needs nothing from the channel loop.
func (f *PreviewFeed) playClip(clip *Clip, primary media.TrackKey) {
	cp := &clipPlayer{clip: clip}
	start := time.Now()
	for {
		p, dts := cp.next()
		if wait := time.Until(start.Add(time.Duration(dts) * time.Millisecond)); wait > 0 {
			select {
			case <-time.After(wait):
			case <-f.done:
				return
			}
		}
		select {
		case <-f.done:
			return
		default:
		}
		if p.IsVideoFrame() && p.Info.TrackKey() == primary && p.Info.Type == media.TypeCodedFrames {
			f.offer(PreviewFrame{Key: p.RA == media.ClosedRandomAccess, DTS: dts, CTS: p.Info.CTS, Payload: p.Info.Payload})
		} else if p.Info.Kind == media.KindAudio && p.Info.Type == media.TypeCodedFrames {
			f.offerAudio(p.Info.TrackKey(), dts, p.Info.Payload)
		}
		cp.advance()
	}
}

// offer queues a frame for the reader, starting at a keyframe; a reader that is
// behind loses the queue and resumes at the next keyframe.
func (f *PreviewFeed) offer(fr PreviewFrame) {
	if f.needKey && !fr.Key {
		return
	}
	select {
	case f.ch <- fr:
		f.needKey = false
		if !f.started {
			f.started, f.startAt = true, fr.DTS
		}
	default:
		for n := len(f.ch); n > 0; n-- {
			select {
			case <-f.ch:
				f.skipped.Add(1)
			default:
			}
		}
		f.skipped.Add(1)
		f.needKey = true
	}
}

// offerAudio queues one AAC frame of the feed's sound track, once the first picture has been
// queued and not before it (so the sound and the picture start together). A frame that does
// not fit is dropped: the sound never holds anything up.
func (f *PreviewFeed) offerAudio(k media.TrackKey, dts int64, payload []byte) {
	if f.ach == nil || k != f.audio || !f.started || dts < f.startAt-10 || len(payload) == 0 {
		return
	}
	select {
	case f.ach <- PreviewAudioFrame{DTS: dts, Payload: payload}:
	default:
	}
}

// previewOffer hands a packet that was just queued for the destination to the
// preview, if one is open. Called on the channel loop.
func (c *Channel) previewOffer(k media.TrackKey, p *Packet, outDTS int64) {
	f := c.preview
	if f == nil || f.FromInput || f.FromClip || p.Info.Type != media.TypeCodedFrames {
		return
	}
	if p.Info.Kind == media.KindAudio {
		f.offerAudio(k, outDTS, p.Info.Payload)
		return
	}
	if p.Info.Kind != media.KindVideo {
		return
	}
	if pk, ok := c.out.layout.PrimaryVideo(); !ok || pk != k {
		return
	}
	select {
	case <-f.done:
		c.preview = nil
		return
	default:
	}
	f.offer(PreviewFrame{Key: p.RA == media.ClosedRandomAccess, DTS: outDTS, CTS: p.Info.CTS, Payload: p.Info.Payload})
}

// closePreview ends the feed when the stream stops.
func (c *Channel) closePreview() {
	if c.preview != nil {
		c.preview.end()
		c.preview = nil
	}
}
