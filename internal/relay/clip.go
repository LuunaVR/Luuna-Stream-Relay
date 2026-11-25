package relay

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Clip is a validated, pre-encoded fallback clip held in memory. Packets are
// coded frames only, rebased so the first video IDR has DTS 0.
type Clip struct {
	Name     string
	Layout   *Layout
	Metadata []byte
	Packets  []*Packet
	// Duration is the loop period in ms (frame-accurate).
	Duration int64
	// FrameDuration is the primary video frame duration in ms.
	FrameDuration float64
	Bytes         int
	// Source says where the clip came from: "recorded" (from OBS by the relay)
	// or "file" (configured path).
	Source string
}

// ClipLimits bound clip loading.
type ClipLimits struct {
	MaxBytes    int   // total payload bytes
	MinDuration int64 // ms
}

// DefaultClipLimits suit 1440p60 HEVC clips up to a few minutes.
var DefaultClipLimits = ClipLimits{MaxBytes: 512 << 20, MinDuration: 1000}

// LoadClipFLV loads and validates an FLV clip containing E-RTMP tags as
// produced by the relay's capture or by offline preparation tools.
//
// Requirements: sequence headers for every track before media; every video
// track starts with an IDR at the same DTS (closed GOP); monotonic DTS per
// track; at least MinDuration long.
func LoadClipFLV(name string, r io.Reader, lim ClipLimits) (*Clip, error) {
	fr, err := media.NewFLVReader(r)
	if err != nil {
		return nil, err
	}
	lb := newLayoutBuilder()
	clip := &Clip{Name: name}
	var raw []*Packet
	lastDTS := map[media.TrackKey]int64{}
	var unwrap unwrapper
	for {
		tag, err := fr.ReadTag()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("clip %s: %w", name, err)
		}
		clip.Bytes += len(tag.Body)
		if clip.Bytes > lim.MaxBytes {
			return nil, fmt.Errorf("clip %s: exceeds size limit", name)
		}
		dts := unwrap.unwrap(tag.Timestamp)
		if tag.Type == 18 {
			if clip.Metadata == nil {
				clip.Metadata = tag.Body
			}
			continue
		}
		info, err := media.Parse(tag.Type, tag.Body)
		if err != nil {
			return nil, fmt.Errorf("clip %s: %w", name, err)
		}
		p := &Packet{MsgType: tag.Type, Info: info, DTS: dts, Body: tag.Body}
		if err := lb.observe(p); err != nil {
			return nil, fmt.Errorf("clip %s: %w", name, err)
		}
		if info.Type != media.TypeCodedFrames {
			continue
		}
		k := info.TrackKey()
		if last, ok := lastDTS[k]; ok && (dts < last || (k.Kind == media.KindVideo && dts == last)) {
			return nil, fmt.Errorf("clip %s: non-monotonic timestamps on track %s", name, k)
		}
		lastDTS[k] = dts
		if k.Kind == media.KindVideo {
			tc := lb.layout.Tracks[k]
			p.RA, err = media.ClassifyAccessUnit(info.Codec, info.Payload, tc.LengthSize)
			if err != nil {
				return nil, fmt.Errorf("clip %s: %w", name, err)
			}
		}
		raw = append(raw, p)
	}
	clip.Layout = lb.layout
	videoKeys := clip.Layout.VideoKeys()
	if len(videoKeys) == 0 {
		return nil, fmt.Errorf("clip %s: no video track", name)
	}

	// Every video track must start with an IDR, all at the same DTS.
	var start int64 = math.MinInt64
	frames := map[media.TrackKey][]int64{}
	for _, p := range raw {
		if !p.IsVideoFrame() {
			continue
		}
		k := p.Info.TrackKey()
		if len(frames[k]) == 0 {
			if p.RA != media.ClosedRandomAccess {
				return nil, fmt.Errorf("clip %s: video track %s does not start with an IDR", name, k)
			}
			if start == math.MinInt64 {
				start = p.DTS
			} else if p.DTS != start {
				return nil, fmt.Errorf("clip %s: video tracks do not start at an aligned IDR", name)
			}
		}
		frames[k] = append(frames[k], p.DTS)
	}
	primary := videoKeys[0]

	// Trim to whole GOPs: the clip ends just before its last IDR, so every
	// loop restarts at an IDR exactly one GOP after the previous one and no
	// B-frame group is cut (which would leave presentation holes). The loop
	// period then equals the encoder's own timing.
	lastIDR := int64(math.MinInt64)
	for _, p := range raw {
		if p.IsVideoFrame() && p.Info.TrackKey() == primary && p.RA == media.ClosedRandomAccess && p.DTS > start {
			lastIDR = p.DTS
		}
	}
	if lastIDR != math.MinInt64 {
		kept := raw[:0]
		for _, p := range raw {
			if p.Info.Kind == media.KindVideo && p.DTS >= lastIDR {
				continue
			}
			kept = append(kept, p)
		}
		raw = kept
		for k, d := range frames {
			i := 0
			for i < len(d) && d[i] < lastIDR {
				i++
			}
			frames[k] = d[:i]
		}
	}

	pf := frames[primary]
	for _, k := range videoKeys {
		if len(frames[k]) != len(pf) {
			return nil, fmt.Errorf("clip %s: video tracks have different frame counts", name)
		}
	}
	if len(pf) < 2 {
		return nil, fmt.Errorf("clip %s: too few video frames", name)
	}
	n := float64(len(pf))
	span := float64(pf[len(pf)-1] - pf[0])
	clip.FrameDuration = span / (n - 1)
	clip.Duration = int64(math.Round(span * n / (n - 1)))
	if lastIDR != math.MinInt64 {
		clip.Duration = lastIDR - start
		clip.FrameDuration = float64(clip.Duration) / n
	}
	if clip.Duration < lim.MinDuration {
		return nil, fmt.Errorf("clip %s: duration %d ms below minimum %d ms", name, clip.Duration, lim.MinDuration)
	}

	for _, p := range raw {
		p.DTS -= start
		// Drop audio before the first IDR or beyond the loop period so loops
		// neither overlap nor double up.
		if p.DTS < 0 || p.DTS >= clip.Duration {
			continue
		}
		clip.Packets = append(clip.Packets, p)
	}
	slices.SortStableFunc(clip.Packets, func(a, b *Packet) int {
		switch {
		case a.DTS < b.DTS:
			return -1
		case a.DTS > b.DTS:
			return 1
		}
		return 0
	})
	return clip, nil
}

// clipPlayer yields clip packets on an endless, continuous timeline.
type clipPlayer struct {
	clip *Clip
	idx  int
	loop int64
}

// next returns the current packet and its DTS on the clip's continuous
// timeline (loop-adjusted).
func (cp *clipPlayer) next() (*Packet, int64) {
	p := cp.clip.Packets[cp.idx]
	return p, p.DTS + cp.loop*cp.clip.Duration
}

func (cp *clipPlayer) advance() {
	cp.idx++
	if cp.idx >= len(cp.clip.Packets) {
		cp.idx = 0
		cp.loop++
	}
}
