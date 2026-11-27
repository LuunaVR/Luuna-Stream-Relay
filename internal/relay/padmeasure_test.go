package relay

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fastPadHarness is a generator harness that measures the padding within a second, since the
// tests stream for seconds and not minutes.
func fastPadHarness(t *testing.T, f *fakeGen) (*harness, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clips")
	f.t, f.opts, f.learnAt = t, testOptions(1, 1), 20
	h := newHarness(t, Config{ClipDir: dir, MinClipSeconds: 1, Generator: f, AutoBlackDelay: time.Millisecond,
		PadMeasureDelay: 150 * time.Millisecond, PadMeasureWindow: 700 * time.Millisecond})
	return h, dir
}

func TestPaddingsWithinTheToleranceShareAPreparedClip(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b int
		want bool
	}{
		{9300, 9300, true}, {9300, 9600, true}, {9600, 9300, true}, {9300, 9601, false}, {9300, 9000, true},
		{10035, 11298, false}, {9300, 6000, false}, {0, 0, true}, {0, 300, true}, {0, 400, false},
	} {
		if got := padsAgree(c.a, c.b); got != c.want {
			t.Errorf("padsAgree(%d, %d) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// The padding is the average input bitrate over a window that starts a few seconds after OBS
// connects, rounded to 100 kbps, and it is saved.
func TestThePaddingIsTheAverageMeasuredAfterTheInputHasStarted(t *testing.T) {
	t.Parallel()
	f := &fakeGen{}
	h, dir := fastPadHarness(t, f)
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	var kbps int
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(dir, rateFileName))
		if err == nil {
			kbps, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			if kbps > 0 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the padding was never measured")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if kbps%padRound != 0 || kbps > maxPadKbps {
		t.Fatalf("measured %d kbps, want a multiple of %d within the cap", kbps, padRound)
	}
	if !strings.Contains(eventText(statusOf(t, h)), "padding for fallback clips set to") {
		t.Fatalf("no event for the measurement: %s", eventText(statusOf(t, h)))
	}
	// The clip made with the stand-in padding may be made again for the measured one: let it finish
	// before the directory is removed.
	waitGen(h, "the preparation to finish", func(s Status) bool { return s.Generation.State == GenIdle && s.Fallback.Loaded })
}

func statusOf(t *testing.T, h *harness) Status {
	t.Helper()
	st, err := h.ch.Status()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A new measurement within the tolerance of the target in use changes nothing; a bigger change
// becomes the new target.
func TestAMeasurementWithinTheToleranceKeepsTheTarget(t *testing.T) {
	t.Parallel()
	f := &fakeGen{}
	h, dir := genHarness(t, f)
	var got []int
	for _, kbps := range []int{9300, 9500, 9100, 9700, 9701} {
		kbps := kbps
		if err := h.ch.do(func(now time.Time) {
			h.ch.applyMeasuredPad(kbps, now)
			got = append(got, h.ch.refKbps)
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 9300 is taken; 9500 and 9100 are within 300 of it; 9700 is 400 away, so it becomes the target;
	// 9701 is within 300 of that.
	want := []int{9300, 9300, 9300, 9700, 9700}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("targets %v, want %v", got, want)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, rateFileName)); err != nil || strings.TrimSpace(string(b)) != "9700" {
		t.Fatalf("saved %q: %v", b, err)
	}
}
