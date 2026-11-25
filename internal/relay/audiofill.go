package relay

import (
	"math"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Audio continuity at source switches.
//
// AAC audio is made of fixed-size frames (1024 samples, 21.33 ms at 48 kHz).
// Video is spliced at keyframes, so at a switch the audio of the old source
// and the audio of the new source meet at an arbitrary phase: the output gets
// either a hole of up to two frames or an overlap, and a decoder renders a hole
// as a dropout.
//
// At each switch the relay keeps the audio of every track on one continuous
// frame grid:
//
//   - a hole of one frame or more is filled with whole silent AAC frames
//     (identical bytes for any AAC-LC stream of that channel count, no
//     encoder involved);
//   - the new source's audio is shifted by at most half a frame (10.7 ms at
//     48 kHz) so that it lands exactly on the grid. The shift belongs to the
//     current segment only and is recomputed from the video-aligned mapping at
//     the next switch, so it never accumulates;
//   - a frame that overlaps the previous frame by more than half a frame is
//     dropped.
//
// Each track is handled independently, so live and VOD audio stay separate.
// Frames are never modified, only moved in time.

// maxFillFrames bounds the silence inserted at one switch (about 2 s).
const maxFillFrames = 100

// audioJitterMs is the tolerated deviation from the nominal frame spacing.
// Source timestamps are whole milliseconds, so consecutive 21.33 ms frames are
// 21 or 22 ms apart (OBS output was measured to stay within 20-22 ms); a
// larger step is treated as a hole.
const audioJitterMs = 1.5

var (
	// Silent AAC-LC frames (one empty channel element per channel). Verified
	// to decode to exactly 1024 zero samples per channel with FFmpeg.
	silentAACStereo = []byte{0x21, 0x00, 0x49, 0x90, 0x02, 0x19, 0x00, 0x23, 0x80}
	silentAACMono   = []byte{0x00, 0xc8, 0x00, 0x80, 0x23, 0x80}

	aacSampleRates = [...]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
)

// audioTrack is the per-track alignment state.
type audioTrack struct {
	fd        float64 // frame duration in ms
	silent    []byte  // payload of one silent frame
	adj       int64   // shift of the current segment's audio, ms
	announced bool    // an event was logged for this segment
}

// newAudioTrack returns nil when the track cannot be aligned safely (not
// AAC-LC mono/stereo); such tracks keep the plain timestamp mapping.
func newAudioTrack(tc *TrackConfig) *audioTrack {
	if tc == nil || tc.Codec != media.FourCCAAC || len(tc.Config) < 2 {
		return nil
	}
	objType := tc.Config[0] >> 3
	freqIdx := int((tc.Config[0]&0x07)<<1 | tc.Config[1]>>7)
	chans := (tc.Config[1] >> 3) & 0x0F
	if objType != 2 || freqIdx >= len(aacSampleRates) {
		return nil
	}
	st := &audioTrack{fd: 1024 * 1000 / float64(aacSampleRates[freqIdx])}
	switch chans {
	case 1:
		st.silent = silentAACMono
	case 2:
		st.silent = silentAACStereo
	default:
		return nil
	}
	return st
}

func (c *Channel) audioTrack(k media.TrackKey) *audioTrack {
	if c.out.audio == nil {
		c.out.audio = map[media.TrackKey]*audioTrack{}
	}
	if st, ok := c.out.audio[k]; ok {
		return st
	}
	st := newAudioTrack(c.out.layout.Tracks[k])
	c.out.audio[k] = st
	return st
}

// resetAudioAlignment starts a new segment: audio is mapped on the plain
// video-aligned timeline again until the first frame shows a gap.
func (c *Channel) resetAudioAlignment() {
	for _, st := range c.out.audio {
		if st != nil {
			st.adj = 0
			st.announced = false
		}
	}
}

// audioPlacement is the result of aligning one source audio frame.
type audioPlacement struct {
	ts       int64   // final output timestamp
	fills    []int64 // silent frames to insert before it
	drop     bool    // the frame overlaps too much and is skipped
	resynced bool    // a hole or overlap was handled
	gapMs    float64 // size of the hole (negative: overlap) before the fix
}

// alignAudio maps a source audio frame (raw: its video-aligned output
// timestamp) onto the output audio grid.
func (c *Channel) alignAudio(k media.TrackKey, raw int64) audioPlacement {
	st := c.audioTrack(k)
	last, ok := c.out.lastDTS[k]
	if st == nil || !ok {
		return audioPlacement{ts: raw}
	}
	ts := raw + st.adj
	if math.Abs(float64(ts-last)-st.fd) <= audioJitterMs {
		return audioPlacement{ts: ts}
	}
	// A hole or an overlap: re-derive the placement from the video-aligned
	// mapping, so shifts never accumulate across switches.
	gap := float64(raw - last)
	n := int(math.Round(gap / st.fd))
	pl := audioPlacement{resynced: true, gapMs: gap - st.fd}
	if n < 1 {
		pl.ts, pl.drop = raw, true // overlaps the previous frame by more than half a frame
		return pl
	}
	if n-1 > maxFillFrames {
		st.adj = 0 // too long to bridge with silence: keep the plain mapping
		pl.ts, pl.resynced = raw, false
		return pl
	}
	for j := 1; j < n; j++ {
		pl.fills = append(pl.fills, int64(math.Round(float64(last)+float64(j)*st.fd)))
	}
	pl.ts = int64(math.Round(float64(last) + float64(n)*st.fd))
	st.adj = pl.ts - raw
	return pl
}

// emitSilence queues one silent frame for track k at ts.
func (c *Channel) emitSilence(k media.TrackKey, ts int64) bool {
	st := c.audioTrack(k)
	body, err := media.BuildAudio(k.ID, media.FourCCAAC, media.TypeCodedFrames, st.silent)
	if err != nil || !c.out.pub.enqueue(outMsg{typ: 8, ts: uint32(ts), body: body}) {
		return false
	}
	c.out.lastDTS[k] = ts
	c.stats.OutBytes += uint64(len(body))
	c.stats.AudioSilentFrames++
	return true
}
