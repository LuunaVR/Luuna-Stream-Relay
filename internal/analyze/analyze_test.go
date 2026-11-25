package analyze

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/synth"
)

func TestHEVCParameterSets(t *testing.T) {
	ps, err := HEVCParameterSets(synth.HEVCConfig(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 3 || media.HEVCNalType(ps[0]) != media.HEVCNalVPS || media.HEVCNalType(ps[2]) != media.HEVCNalPPS {
		t.Fatalf("unexpected parameter sets %v", ps)
	}
	if _, err := HEVCParameterSets(synth.HEVCConfig(1, 0)[:30]); err == nil {
		t.Fatal("expected truncation error")
	}
}

func TestADTSHeader(t *testing.T) {
	h, err := ADTSHeader(synth.AACConfig, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Sync word, MPEG-4, no CRC; AAC-LC, 48 kHz (index 3), 2 channels, length 107.
	want := []byte{0xFF, 0xF1, 0x4C, 0x80, 0x0D, 0x7F, 0xFC}
	if !bytes.Equal(h, want) {
		t.Fatalf("got % x want % x", h, want)
	}
}

func TestInspectAndExtract(t *testing.T) {
	o := synth.Defaults()
	o.GOP = 30
	g, _ := synth.New(o, 0)
	var buf bytes.Buffer
	w, _ := media.NewFLVWriter(&buf)
	for _, m := range g.Headers() {
		_ = w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body})
	}
	for i := 0; i < 61; i++ {
		for _, m := range g.Next() {
			_ = w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body})
		}
	}
	_ = w.Flush()
	raw := buf.Bytes()

	rep, err := Inspect(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Tracks) != 3 || rep.Tracks[0].Frames != 61 || rep.Tracks[0].IDRs != 3 || rep.Tracks[0].NonMonotonic != 0 {
		t.Fatalf("unexpected report:\n%s", rep)
	}

	dir := t.TempDir()
	_, names, err := Extract(bytes.NewReader(raw), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 3 {
		t.Fatalf("expected 3 files, got %v", names)
	}
	video, _ := os.ReadFile(filepath.Join(dir, "video-0.hevc"))
	if !bytes.HasPrefix(video, []byte{0, 0, 0, 1, media.HEVCNalVPS << 1}) {
		t.Fatal("Annex B stream must start with a start code and VPS")
	}
	times, _ := os.ReadFile(filepath.Join(dir, "video-0.hevc.times"))
	if n := len(strings.Fields(string(times))); n != 61 {
		t.Fatalf("expected 61 timestamps, got %d", n)
	}
}
