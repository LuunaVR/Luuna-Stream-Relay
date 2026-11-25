package relay

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

// hvcC of a real OBS NVENC HEVC 2560x1440 stream (codec configuration only).
const realHVCC = "01016000000090000000000096f000fcfdf8f800000f03a00001001840010c01ffff016000000300900000030000030096954090a10001003e420101016000000300900000030000030096a001402005a16595529084645ff8c05a8080808200000300020000030078c00bbca2000089544000044aa208a2000100074401c0937c0cc9"

func TestDescribeTrack(t *testing.T) {
	hv, _ := hex.DecodeString(realHVCC)
	cases := []struct {
		name         string
		key          media.TrackKey
		tc           *TrackConfig
		role, detail string
		w, h         int
	}{
		{"real HEVC header", media.TrackKey{Kind: media.KindVideo, ID: 0}, &TrackConfig{Codec: media.FourCCHEVC, Config: hv}, "Video", "HEVC Main L5.0, 2560x1440", 2560, 1440},
		{"unreadable HEVC header", media.TrackKey{Kind: media.KindVideo, ID: 0}, &TrackConfig{Codec: media.FourCCHEVC, Config: []byte{1, 2}}, "Video", "HEVC (header not readable)", 0, 0},
		{"second video track", media.TrackKey{Kind: media.KindVideo, ID: 1}, &TrackConfig{Codec: media.FourCCAV1}, "Video 2", "av01", 0, 0},
		{"live audio", media.TrackKey{Kind: media.KindAudio, ID: 0}, &TrackConfig{Codec: media.FourCCAAC, Config: []byte{0x11, 0x90}}, "Live Audio", "AAC-LC 48.0 kHz stereo", 0, 0},
		{"VOD Audio", media.TrackKey{Kind: media.KindAudio, ID: 1}, &TrackConfig{Codec: media.FourCCAAC, Config: []byte{0x12, 0x10}}, "VOD Audio", "AAC-LC 44.1 kHz stereo", 0, 0},
	}
	for _, c := range cases {
		role, detail, w, h := describeTrack(c.key, c.tc)
		if role != c.role || detail != c.detail || w != c.w || h != c.h {
			t.Errorf("%s: got %q %q %dx%d, want %q %q %dx%d", c.name, role, detail, w, h, c.role, c.detail, c.w, c.h)
		}
	}
}

// The status reports values measured from the running stream, and null for
// anything not yet measurable.
func TestStatusReportsMeasuredValues(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	st, _ := h.ch.Status()
	if st.InputFPS != nil || st.LatencyMs != nil || len(st.Tracks) != 0 {
		t.Fatalf("nothing is connected yet, but status claims %+v", st)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(1500 * time.Millisecond)
	if err := h.ch.Start(publish.Target{ServerURL: h.sink.URL(), Key: "k", Mode: publish.ModeLocal}); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(2500 * time.Millisecond)

	st, _ = h.ch.Status()
	if st.InputFPS == nil || *st.InputFPS < 58 || *st.InputFPS > 62 {
		t.Fatalf("measured frame rate %v, want about 60", st.InputFPS)
	}
	if st.DelayBudgetMs <= 0 {
		t.Fatal("delay budget missing")
	}
	if st.LatencyMs == nil || *st.LatencyMs < 200 || *st.LatencyMs > 900 {
		t.Fatalf("measured latency %v ms, want near the %d ms budget", st.LatencyMs, st.DelayBudgetMs)
	}
	roles := map[string]bool{}
	for _, tr := range st.Tracks {
		roles[tr.Role] = true
		if tr.AgeMs == nil || *tr.AgeMs > 500 {
			t.Fatalf("track %s: age %v, frames are flowing", tr.Track, tr.AgeMs)
		}
	}
	for _, want := range []string{"Video", "Live Audio", "VOD Audio"} {
		if !roles[want] {
			t.Fatalf("missing track role %q in %+v", want, st.Tracks)
		}
	}
	f.disconnect()
	time.Sleep(300 * time.Millisecond)
	st, _ = h.ch.Status()
	for _, tr := range st.Tracks {
		if tr.AgeMs != nil {
			t.Fatalf("track %s reports an age while no input is connected", tr.Track)
		}
	}
}
