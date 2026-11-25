package relay

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func eventText(st Status) string {
	var b strings.Builder
	for _, e := range st.Events {
		b.WriteString(e.Message)
		b.WriteByte('\n')
	}
	return b.String()
}

func (h *harness) onFallbackAfterInputLoss(f *feeder) {
	h.t.Helper()
	f.disconnect()
	h.waitSource(SourceFallback, 3*time.Second)
}

// With no input, the broadcast must end at the outage limit: a stream whose
// owner has walked away does not run forever.
func TestOutageLimitEndsTheBroadcast(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{MaxFallback: 1500 * time.Millisecond})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	if st, _ := h.ch.Status(); st.Outage != nil {
		t.Fatalf("an outage was reported while the input is live: %+v", st.Outage)
	}
	h.onFallbackAfterInputLoss(f)
	st, _ := h.ch.Status()
	if st.Outage == nil || st.Outage.LimitSeconds != 1 {
		t.Fatalf("outage status while on the fallback: %+v", st.Outage)
	}
	h.waitFor("the broadcast to end at the limit", 5*time.Second, func() bool {
		st, err := h.ch.Status()
		return err == nil && st.Output == OutputIdle
	})
	st, _ = h.ch.Status()
	if !strings.Contains(eventText(st), "outage limit was reached") {
		t.Fatalf("the reason was not recorded; events:\n%s", eventText(st))
	}
	if st.Outage != nil {
		t.Fatalf("an ended broadcast still reports an outage: %+v", st.Outage)
	}
}

// Adding time starts the countdown again from the full limit, as often as the
// streamer likes.
func TestAddTimeStartsTheCountdownAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{MaxFallback: 2 * time.Second})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ch.AddOutageTime(); !errors.Is(err, ErrNotInOutage) {
		t.Fatalf("adding time with no broadcast: %v", err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	if _, err := h.ch.AddOutageTime(); !errors.Is(err, ErrNotInOutage) {
		t.Fatalf("adding time while the input is live: %v", err)
	}
	h.onFallbackAfterInputLoss(f)

	// Three times, 1.2 s apart (each is more than half the limit): without
	// adding time the broadcast would have ended after 2 s.
	for i := 0; i < 3; i++ {
		time.Sleep(1200 * time.Millisecond)
		st, err := h.ch.AddOutageTime()
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if st.LimitSeconds != 2 || st.ElapsedSeconds != 0 || st.RemainingSeconds < 1 {
			t.Fatalf("round %d: the countdown did not start again: %+v", i, st)
		}
	}
	if st, _ := h.ch.Status(); st.Output != OutputLive {
		t.Fatalf("the broadcast ended although time was added; events:\n%s", eventText(st))
	}
	// Stop adding: it ends one limit after the last time.
	h.waitFor("the broadcast to end", 5*time.Second, func() bool {
		st, err := h.ch.Status()
		return err == nil && st.Output == OutputIdle
	})
}

// The input coming back ends the outage; the next one starts a fresh countdown.
func TestAddedTimeDoesNotCarryIntoTheNextOutage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{MaxFallback: 3 * time.Second})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f1 := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	h.onFallbackAfterInputLoss(f1)
	time.Sleep(1100 * time.Millisecond)
	if _, err := h.ch.AddOutageTime(); err != nil {
		t.Fatal(err)
	}
	f2 := startFeeder(t, h.ch, testOptions(2, 1), h.log)
	h.waitSource(SourceIngest, 5*time.Second)
	h.onFallbackAfterInputLoss(f2)
	st, _ := h.ch.Status()
	if st.Outage == nil || st.Outage.LimitSeconds != 3 || st.Outage.ElapsedSeconds > 1 {
		t.Fatalf("the second outage should start fresh: %+v", st.Outage)
	}
}

func TestSettingsAreValidatedSavedAndApplied(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	h := newHarness(t, Config{ClipDir: dir})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []int{-5, 1, 4, 31, 35, 60} {
		if err := h.ch.SetSettings(Settings{OutageLimitMinutes: bad}); !errors.Is(err, ErrBadSettings) {
			t.Errorf("%d minutes was accepted: %v", bad, err)
		}
	}
	for _, good := range []int{0, 5, 7, 10, 13, 20, 29, 30} {
		if err := (Settings{OutageLimitMinutes: good}).Validate(); err != nil {
			t.Errorf("%d minutes was refused: %v", good, err)
		}
	}
	if err := h.ch.SetSettings(Settings{OutageLimitMinutes: 15}); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	h.onFallbackAfterInputLoss(f)
	if st, _ := h.ch.Status(); st.Outage == nil || st.Outage.LimitSeconds != 900 {
		t.Fatalf("the saved 15 minutes did not apply: %+v", st.Outage)
	}

	// A new channel on the same folder (a restart) loads the saved settings.
	again := NewChannel("test", Config{ClipDir: dir})
	defer again.Close()
	got, err := again.Settings()
	if err != nil || got.OutageLimitMinutes != 15 {
		t.Fatalf("after a restart: %+v, %v", got, err)
	}
}

func TestOutageDefaults(t *testing.T) {
	t.Parallel()
	c := Config{}.withDefaults()
	if c.MaxFallback != 10*time.Minute {
		t.Fatalf("the default outage limit is %v, want 10 minutes", c.MaxFallback)
	}
}
