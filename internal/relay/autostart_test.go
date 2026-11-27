package relay

import (
	"strings"
	"testing"
	"time"
)

func newAutoHarness(t *testing.T) *harness {
	t.Helper()
	var h *harness
	h = newHarness(t, Config{AutoStart: func() error { return h.ch.Start(h.target()) }})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) idle() bool {
	st, err := h.ch.Status()
	return err == nil && st.Output == OutputIdle
}

// Pressing Start Streaming in OBS starts the broadcast too.
func TestTheBroadcastStartsWhenOBSStarts(t *testing.T) {
	t.Parallel()
	h := newAutoHarness(t)
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	h.waitFor("the broadcast to start by itself", 8*time.Second, func() bool { return !h.idle() })
	h.waitSource(SourceIngest, 5*time.Second)
	st, _ := h.ch.Status()
	if !strings.Contains(eventText(st), "started with OBS") {
		t.Fatalf("events:\n%s", eventText(st))
	}
	// A broadcast stopped on the dashboard while OBS keeps streaming is not started again.
	if err := h.ch.Stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	if !h.idle() {
		t.Fatal("the broadcast was started again after Stop, while the same OBS connection went on")
	}
}

// Start With OBS off: nothing starts until Start Stream is pressed.
func TestTheBroadcastDoesNotStartWithOBSWhenItIsOff(t *testing.T) {
	t.Parallel()
	h := newAutoHarness(t)
	off := false
	if err := h.ch.SetSettings(Settings{StartWithOBS: &off}); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.ch.Settings(); st.StartWithOBS == nil || *st.StartWithOBS {
		t.Fatalf("the setting was not kept: %+v", st.StartWithOBS)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(3 * time.Second)
	if !h.idle() {
		t.Fatal("the broadcast started with Start With OBS off")
	}
	// Start Stream by hand still works.
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 5*time.Second)
}

// A channel with no automatic start (a relay with no such wiring) never starts by itself.
func TestAChannelWithoutAutoStartStaysIdle(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(2 * time.Second)
	if !h.idle() {
		t.Fatal("the broadcast started with no automatic start configured")
	}
}
