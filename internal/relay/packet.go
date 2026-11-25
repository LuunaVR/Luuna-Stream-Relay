package relay

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Packet is a parsed media message on a source timeline.
type Packet struct {
	MsgType uint8 // 8 audio, 9 video, 18 data
	Info    media.Info
	DTS     int64 // ms on the source timeline (unwrapped)
	Body    []byte
	RA      media.RandomAccess
	Arrival time.Time
	Gen     uint64 // source generation (ingest connection/epoch)
	Seq     uint64 // arrival order within the channel
}

// PTS returns the presentation timestamp in ms.
func (p *Packet) PTS() int64 { return p.DTS + int64(p.Info.CTS) }

// IsVideoFrame reports whether p is a coded video frame.
func (p *Packet) IsVideoFrame() bool {
	return p.Info.Kind == media.KindVideo && p.Info.Type == media.TypeCodedFrames
}

// unwrapper converts 32-bit wire timestamps to a 64-bit timeline.
type unwrapper struct {
	init bool
	last uint32
	val  int64
}

func (u *unwrapper) unwrap(ts uint32) int64 {
	if !u.init {
		u.init = true
		u.last = ts
		u.val = int64(ts)
		return u.val
	}
	u.val += int64(int32(ts - u.last))
	u.last = ts
	return u.val
}

// TrackConfig is the decoder configuration of one track.
type TrackConfig struct {
	Key        media.TrackKey
	Codec      string
	Config     []byte // decoder configuration record payload (hvcC/avcC/ASC)
	Header     []byte // original sequence-start message body
	LengthSize int    // NAL length size for video
}

// Layout is the set of tracks and their exact decoder configurations. An
// outgoing session's layout is fixed when it starts: Twitch Enhanced
// Broadcasting (Amazon IVS multitrack) disconnects sessions whose track count,
// codec or configuration changes.
type Layout struct {
	Tracks map[media.TrackKey]*TrackConfig
}

func newLayout() *Layout { return &Layout{Tracks: map[media.TrackKey]*TrackConfig{}} }

// Keys returns track keys in a stable order: video before audio, by ID.
func (l *Layout) Keys() []media.TrackKey {
	keys := make([]media.TrackKey, 0, len(l.Tracks))
	for k := range l.Tracks {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b media.TrackKey) int {
		if a.Kind != b.Kind {
			return int(a.Kind) - int(b.Kind)
		}
		return int(a.ID) - int(b.ID)
	})
	return keys
}

// VideoKeys returns the video track keys in ID order.
func (l *Layout) VideoKeys() []media.TrackKey {
	var out []media.TrackKey
	for _, k := range l.Keys() {
		if k.Kind == media.KindVideo {
			out = append(out, k)
		}
	}
	return out
}

// PrimaryVideo returns the lowest-ID video track.
func (l *Layout) PrimaryVideo() (media.TrackKey, bool) {
	v := l.VideoKeys()
	if len(v) == 0 {
		return media.TrackKey{}, false
	}
	return v[0], true
}

// ErrIncompatible reports that a source cannot be spliced into a session.
var ErrIncompatible = errors.New("incompatible media configuration")

// CheckCompatible requires the same tracks, codecs and byte-identical decoder
// configuration records. Byte identity is deliberately strict: it is the
// only configuration proven not to require a new sequence header mid-session.
func (l *Layout) CheckCompatible(o *Layout) error {
	if o == nil {
		return fmt.Errorf("%w: no layout", ErrIncompatible)
	}
	if len(l.Tracks) != len(o.Tracks) {
		return fmt.Errorf("%w: track count %d != %d", ErrIncompatible, len(o.Tracks), len(l.Tracks))
	}
	for k, t := range l.Tracks {
		ot, ok := o.Tracks[k]
		if !ok {
			return fmt.Errorf("%w: missing track %s", ErrIncompatible, k)
		}
		if ot.Codec != t.Codec {
			return fmt.Errorf("%w: track %s codec %s != %s", ErrIncompatible, k, ot.Codec, t.Codec)
		}
		if !bytes.Equal(ot.Config, t.Config) {
			return fmt.Errorf("%w: track %s decoder configuration differs", ErrIncompatible, k)
		}
	}
	return nil
}

// layoutBuilder accumulates sequence headers from a source.
type layoutBuilder struct {
	layout   *Layout
	complete bool // first coded frame seen; track set frozen
}

func newLayoutBuilder() *layoutBuilder { return &layoutBuilder{layout: newLayout()} }

// observe updates the builder. It returns an error if the stream changes an
// existing track's configuration or adds tracks after media started.
func (b *layoutBuilder) observe(p *Packet) error {
	k := p.Info.TrackKey()
	switch p.Info.Type {
	case media.TypeSequenceStart:
		if existing, ok := b.layout.Tracks[k]; ok {
			if existing.Codec == p.Info.Codec && bytes.Equal(existing.Config, p.Info.Payload) {
				return nil
			}
			return fmt.Errorf("%w: track %s configuration changed mid-stream", ErrIncompatible, k)
		}
		if b.complete {
			return fmt.Errorf("%w: track %s added after media started", ErrIncompatible, k)
		}
		tc := &TrackConfig{
			Key:    k,
			Codec:  p.Info.Codec,
			Config: slices.Clone(p.Info.Payload),
			Header: slices.Clone(p.Body),
		}
		if k.Kind == media.KindVideo {
			ls, err := media.NALLengthSize(p.Info.Codec, p.Info.Payload)
			if err != nil {
				return err
			}
			tc.LengthSize = ls
		}
		b.layout.Tracks[k] = tc
	case media.TypeCodedFrames:
		if _, ok := b.layout.Tracks[k]; !ok {
			return fmt.Errorf("%w: coded frames on track %s before its sequence header", ErrIncompatible, k)
		}
		if !b.complete {
			b.complete = true
		}
	}
	return nil
}
