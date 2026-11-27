package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setHold sets a hold directly, for a test that needs one shorter than the setting allows.
func (h *harness) setHold(t *testing.T, seconds int) {
	t.Helper()
	if err := h.ch.do(func(time.Time) { h.ch.settings.MinFallbackSeconds = seconds }); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) sourceIs(src SourceKind) bool {
	st, err := h.ch.Status()
	return err == nil && st.Output == OutputLive && st.Source == src
}

// onFallbackThenOBSBack drops OBS for a moment (a stall), waits for the fallback, then lets the
// frames flow again, as a connection that dropped and came back.
func (h *harness) onFallbackThenOBSBack(t *testing.T, f *feeder) time.Time {
	t.Helper()
	f.paused.Store(true)
	h.waitSource(SourceFallback, 3*time.Second)
	at := time.Now()
	f.paused.Store(false)
	return at
}

// The minimum fallback time keeps the stream on the fallback after OBS is back, until it has passed.
func TestTheMinimumFallbackTimeHoldsTheFallbackAfterOBSIsBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	h.setHold(t, 5)
	at := h.onFallbackThenOBSBack(t, f)

	time.Sleep(2500 * time.Millisecond) // OBS has been fine for a while, the hold has not passed
	if !h.sourceIs(SourceFallback) {
		t.Fatal("the stream went back to OBS before the minimum fallback time")
	}
	st, _ := h.ch.Status()
	if st.FallbackHold == nil || !st.FallbackHold.InputReady || st.FallbackHold.HoldSeconds != 5 || st.FallbackHold.RemainingSeconds < 1 || st.FallbackHold.RemainingSeconds > 5 {
		t.Fatalf("the hold is not reported: %+v", st.FallbackHold)
	}
	h.waitSource(SourceIngest, 8*time.Second)
	if since := time.Since(at); since < 4500*time.Millisecond {
		t.Fatalf("it went back after %s, before the 5 s were up", since)
	}
	if st, _ := h.ch.Status(); st.FallbackHold != nil {
		t.Fatalf("a hold is still reported after it ended: %+v", st.FallbackHold)
	}
}

// Changing the setting while the stream runs applies at once, to a hold already under way.
func TestChangingTheMinimumFallbackTimeReleasesAHoldAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	if err := h.ch.SetSettings(Settings{MinFallbackSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
	h.onFallbackThenOBSBack(t, f)
	time.Sleep(2 * time.Second)
	if !h.sourceIs(SourceFallback) {
		t.Fatal("the hour-long hold did not hold")
	}
	if err := h.ch.SetSettings(Settings{MinFallbackSeconds: 0}); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 4*time.Second)
	st, _ := h.ch.Status()
	if !strings.Contains(eventText(st), "minimum fallback time") {
		t.Fatalf("the change is not in the events:\n%s", eventText(st))
	}
}

// While OBS is fine and the stream is only being held on the fallback, the countdown that ends an
// abandoned stream does not run.
func TestAHoldIsNotAnOutage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{MaxFallback: 1500 * time.Millisecond})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	if err := h.ch.SetSettings(Settings{MinFallbackSeconds: 300}); err != nil {
		t.Fatal(err)
	}
	h.onFallbackThenOBSBack(t, f)
	time.Sleep(4 * time.Second) // more than twice the outage limit, with OBS healthy the whole time
	if h.idle() {
		t.Fatal("the broadcast ended while OBS was fine and the fallback was only being held")
	}
	if !h.sourceIs(SourceFallback) {
		t.Fatal("it left the fallback during the hold")
	}
}

func TestTheMinimumFallbackTimeIsChecked(t *testing.T) {
	t.Parallel()
	for _, bad := range []int{-1, 1, 5, 30, 60, 299, 3601, 86400} {
		if err := (Settings{MinFallbackSeconds: bad}).Validate(); err == nil {
			t.Errorf("%d was accepted", bad)
		}
	}
	for _, ok := range []int{0, 300, 600, 1800, 3600} {
		if err := (Settings{MinFallbackSeconds: ok}).Validate(); err != nil {
			t.Errorf("%d was refused: %v", ok, err)
		}
	}
}

// A saved value from before the limits goes back to the default without losing the other settings.
func TestAnOldOutOfRangeHoldDoesNotDiscardTheOtherSettings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsFileName), []byte(`{"outageLimitMinutes":20,"frameLossPercent":70,"minFallbackSeconds":30}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, ok := loadSettings(dir)
	if !ok || s.MinFallbackSeconds != 0 || s.OutageLimitMinutes != 20 || s.FrameLossPercent != 70 {
		t.Fatalf("%+v %v", s, ok)
	}
}

// A video clip of about seven seconds, as a recording would be.
func (h *harness) videoClip(t *testing.T, source string) {
	t.Helper()
	clip := makeClip(t, testOptions(9, 1), 420)
	clip.Source = source
	if err := h.ch.SetClip(clip); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) liveOnOBS(t *testing.T) *feeder {
	t.Helper()
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	return f
}

// Finish Fallback Video: OBS is back part-way through the video, and the stream stays on the
// fallback until the video has played to its end.
func TestFinishFallbackVideoPlaysTheVideoToItsEndBeforeGoingBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.videoClip(t, "recorded")
	f := h.liveOnOBS(t)
	defer f.disconnect()
	if err := h.ch.SetSettings(Settings{FinishFallbackVideo: true}); err != nil {
		t.Fatal(err)
	}
	at := h.onFallbackThenOBSBack(t, f)

	time.Sleep(3 * time.Second) // OBS has been fine for longer than the stability check, the video has not ended
	if !h.sourceIs(SourceFallback) {
		t.Fatal("the stream went back to OBS in the middle of the video")
	}
	st, _ := h.ch.Status()
	hold := st.FallbackHold
	if hold == nil || hold.Kind != HoldVideo || !hold.InputReady || hold.RemainingSeconds < 1 || hold.RemainingSeconds > 5 || hold.HoldSeconds < 6 {
		t.Fatalf("the wait for the video is not reported: %+v", hold)
	}
	h.waitSource(SourceIngest, 8*time.Second)
	if since := time.Since(at); since < 6*time.Second {
		t.Fatalf("it went back after %s, before the 7 s video ended", since)
	}
	if st, _ := h.ch.Status(); st.FallbackHold != nil {
		t.Fatalf("a hold is still reported after it ended: %+v", st.FallbackHold)
	}
}

// Off (the default), OBS takes over as soon as it is stable, as before.
func TestWithoutFinishFallbackVideoTheStreamGoesBackAtOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.videoClip(t, "recorded")
	f := h.liveOnOBS(t)
	defer f.disconnect()
	at := h.onFallbackThenOBSBack(t, f)
	h.waitSource(SourceIngest, 5*time.Second)
	if since := time.Since(at); since > 5*time.Second {
		t.Fatalf("it took %s", since)
	}
}

// A black screen or a picture has nothing to finish; turning the setting off applies at once.
func TestFinishFallbackVideoOnlyHoldsAVideoAndEndsWhenTurnedOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.videoClip(t, string(GenBlack))
	f := h.liveOnOBS(t)
	defer f.disconnect()
	if err := h.ch.SetSettings(Settings{FinishFallbackVideo: true}); err != nil {
		t.Fatal(err)
	}
	h.onFallbackThenOBSBack(t, f)
	h.waitSource(SourceIngest, 5*time.Second) // a black screen is not held

	h2 := newHarness(t, Config{})
	h2.videoClip(t, "video")
	f2 := h2.liveOnOBS(t)
	defer f2.disconnect()
	if err := h2.ch.SetSettings(Settings{FinishFallbackVideo: true}); err != nil {
		t.Fatal(err)
	}
	h2.onFallbackThenOBSBack(t, f2)
	time.Sleep(2 * time.Second)
	if !h2.sourceIs(SourceFallback) {
		t.Fatal("an uploaded video was not finished")
	}
	if err := h2.ch.SetSettings(Settings{}); err != nil {
		t.Fatal(err)
	}
	h2.waitSource(SourceIngest, 4*time.Second)
}

// Waiting for the video is not an outage: OBS is there, so the countdown that ends an abandoned
// stream does not run.
func TestWaitingForTheVideoIsNotAnOutage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{MaxFallback: 1500 * time.Millisecond})
	h.videoClip(t, "recorded")
	f := h.liveOnOBS(t)
	defer f.disconnect()
	if err := h.ch.SetSettings(Settings{FinishFallbackVideo: true}); err != nil {
		t.Fatal(err)
	}
	h.onFallbackThenOBSBack(t, f)
	time.Sleep(3500 * time.Millisecond)
	if h.idle() {
		t.Fatal("the broadcast ended while OBS was fine and the video was only being finished")
	}
}

// Finish Fallback Video: when the video has played to its end and the switch back to OBS has to wait
// for a keyframe, nothing of the video's next run is sent (viewers see its last picture, not it
// starting over).
func TestAFinishedFallbackVideoIsHeldNotPlayedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{Delay: 1500 * time.Millisecond})
	h.videoClip(t, "recorded")
	f := h.liveOnOBS(t)
	defer f.disconnect()
	if err := h.ch.SetSettings(Settings{FinishFallbackVideo: true}); err != nil {
		t.Fatal(err)
	}
	h.onFallbackThenOBSBack(t, f)
	deadline := time.Now().Add(15 * time.Second)
	sawHold := false
	for time.Now().Before(deadline) {
		var loop, finishLoop, idx int64
		var fallback, finishing bool
		if err := h.ch.do(func(time.Time) {
			s := &h.ch.seg
			if s.kind == SourceFallback && s.player != nil {
				fallback, finishing, loop, finishLoop, idx = true, s.finishing, s.player.loop, s.finishLoop, int64(s.player.idx)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if !fallback {
			break // back on OBS
		}
		if finishing && loop > finishLoop {
			sawHold = true
			if idx != 0 {
				t.Fatalf("the video played %d packets of its next run while waiting for the switch back", idx)
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !h.sourceIs(SourceIngest) {
		t.Fatal("it never went back to OBS")
	}
	if !sawHold {
		t.Log("the switch back came with no wait for a keyframe, so there was nothing to hold")
	}
}
