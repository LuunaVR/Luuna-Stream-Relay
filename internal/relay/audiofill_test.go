package relay

import (
	"math"
	"math/rand"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

var testAudioKey = media.TrackKey{Kind: media.KindAudio, ID: 1}

func channelWithAudio(asc []byte) *Channel {
	c := &Channel{}
	c.out.layout = &Layout{Tracks: map[media.TrackKey]*TrackConfig{
		testAudioKey: {Key: testAudioKey, Codec: media.FourCCAAC, Config: asc},
	}}
	c.out.lastDTS = map[media.TrackKey]int64{}
	return c
}

func TestAlignAudioCases(t *testing.T) {
	const last = 1000
	cases := []struct {
		name      string
		raw       int64
		wantFills int
		wantDrop  bool
		wantTS    int64 // 0 = do not check
		maxShift  int64
	}{
		{"normal 21 ms step", 1021, 0, false, 1021, 0},
		{"normal 22 ms step", 1022, 0, false, 1022, 0},
		{"hole of 12.7 ms (the measured case)", 1034, 1, false, 1043, 11},
		{"hole of 28.7 ms (the measured case)", 1050, 1, false, 1043, 11},
		{"hole of 3 frames", 1100, 4, false, 1107, 11},
		{"short step of 15 ms is moved onto the grid", 1015, 0, false, 1021, 11},
		{"overlap of more than half a frame is dropped", 1008, 0, true, 0, 0},
		{"gap too long to bridge is left alone", 1000 + 150*21, 0, false, 1000 + 150*21, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := channelWithAudio([]byte{0x11, 0x90}) // AAC-LC 48 kHz stereo
			c.out.lastDTS[testAudioKey] = last
			pl := c.alignAudio(testAudioKey, tc.raw)
			if pl.drop != tc.wantDrop || len(pl.fills) != tc.wantFills {
				t.Fatalf("drop=%v fills=%v, want drop=%v fills=%d", pl.drop, pl.fills, tc.wantDrop, tc.wantFills)
			}
			if tc.wantTS != 0 && pl.ts != tc.wantTS {
				t.Fatalf("ts=%d want %d", pl.ts, tc.wantTS)
			}
			if shift := c.audioTrack(testAudioKey).adj; shift > tc.maxShift || shift < -tc.maxShift {
				t.Fatalf("audio shifted by %d ms, limit %d", shift, tc.maxShift)
			}
		})
	}
}

// After a hole is handled, the following frames of the same segment keep the
// same shift and need no further correction.
func TestAlignAudioShiftHoldsWithinSegment(t *testing.T) {
	c := channelWithAudio([]byte{0x11, 0x90})
	c.out.lastDTS[testAudioKey] = 1000
	pl := c.alignAudio(testAudioKey, 1034)
	c.out.lastDTS[testAudioKey] = pl.ts
	raw := int64(1034)
	for i := 0; i < 50; i++ {
		raw += []int64{21, 21, 22}[i%3]
		next := c.alignAudio(testAudioKey, raw)
		if next.resynced || len(next.fills) != 0 || next.drop {
			t.Fatalf("frame %d: unexpected correction %+v", i, next)
		}
		c.out.lastDTS[testAudioKey] = next.ts
	}
}

// The shift is recomputed from the video-aligned mapping at every switch, so
// repeated switches never accumulate drift.
func TestAlignAudioDoesNotAccumulateAcrossSwitches(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	c := channelWithAudio([]byte{0x11, 0x90})
	fd := 1024 * 1000.0 / 48000
	last := int64(10000)
	c.out.lastDTS[testAudioKey] = last
	for sw := 0; sw < 500; sw++ {
		c.resetAudioAlignment()
		raw := last + int64(rng.Float64()*3*fd) + 5 // an arbitrary phase at the switch
		pl := c.alignAudio(testAudioKey, raw)
		if pl.drop {
			continue
		}
		if shift := c.audioTrack(testAudioKey).adj; math.Abs(float64(shift)) > fd/2+1 {
			t.Fatalf("switch %d: shift %d ms exceeds half a frame", sw, shift)
		}
		prev := last
		for _, f := range append(append([]int64{}, pl.fills...), pl.ts) {
			if d := float64(f - prev); math.Abs(d-fd) > audioJitterMs {
				t.Fatalf("switch %d: step of %d ms between frames (nominal %.2f)", sw, f-prev, fd)
			}
			prev = f
		}
		last = pl.ts
		c.out.lastDTS[testAudioKey] = last
	}
}

// Audio that is not AAC-LC mono/stereo keeps the plain timestamp mapping: no
// silence is invented for formats the relay cannot fill safely.
func TestAlignAudioLeavesUnsupportedFormatsAlone(t *testing.T) {
	for name, asc := range map[string][]byte{
		"5.1 channels": {0x11, 0xB0},
		"HE-AAC":       {0x2B, 0x92},
		"short config": {0x11},
	} {
		c := channelWithAudio(asc)
		c.out.lastDTS[testAudioKey] = 1000
		pl := c.alignAudio(testAudioKey, 1100)
		if pl.ts != 1100 || pl.drop || len(pl.fills) != 0 || pl.resynced {
			t.Fatalf("%s: unexpected change %+v", name, pl)
		}
	}
}

func TestSilentFramesAreValidForTheirChannelCount(t *testing.T) {
	for name, asc := range map[string][]byte{"stereo": {0x11, 0x90}, "mono": {0x11, 0x88}} {
		st := newAudioTrack(&TrackConfig{Codec: media.FourCCAAC, Config: asc})
		if st == nil || len(st.silent) == 0 {
			t.Fatalf("%s: no silent frame", name)
		}
		if math.Abs(st.fd-1024*1000.0/48000) > 1e-9 {
			t.Fatalf("%s: frame duration %f", name, st.fd)
		}
	}
	if st := newAudioTrack(&TrackConfig{Codec: media.FourCCHEVC, Config: []byte{0x11, 0x90}}); st != nil {
		t.Fatal("non-AAC tracks must not be aligned")
	}
}
