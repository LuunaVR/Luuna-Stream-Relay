package relay

import (
	"strings"
	"testing"
	"time"
)

// disconnectClean is what the ingest does when OBS says it is stopping (Stop Streaming).
func (f *feeder) disconnectClean() {
	close(f.stop)
	<-f.done
	f.h.CloseClean()
}

// Pressing Stop Streaming in OBS ends the broadcast too, once the video already in the
// buffer has gone out; the fallback is not started.
func TestStoppingOBSOnPurposeEndsTheBroadcastAfterTheBufferIsOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(800 * time.Millisecond) // a buffer's worth is waiting to go out
	f.disconnectClean()

	// Right after the stop the broadcast is still live: the buffered video is going out.
	if st, _ := h.ch.Status(); st.Output == OutputIdle {
		t.Fatalf("the broadcast ended at once, the buffered video was cut off")
	}
	h.waitFor("the broadcast to end by itself", 4*time.Second, func() bool {
		st, err := h.ch.Status()
		return err == nil && st.Output == OutputIdle
	})
	st, _ := h.ch.Status()
	ev := eventText(st)
	if !strings.Contains(ev, "OBS stopped the stream") || !strings.Contains(ev, "outgoing session ended: OBS stopped the stream") {
		t.Fatalf("events: %s", ev)
	}
	if st.Source == SourceFallback {
		t.Fatalf("the fallback was started after a deliberate stop")
	}
}

// A lost connection or a crash is not a deliberate stop: the fallback keeps the stream up.
func TestALostConnectionStillUsesTheFallback(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	h.onFallbackAfterInputLoss(f)
	if st, _ := h.ch.Status(); st.Output == OutputIdle {
		t.Fatalf("a lost connection ended the broadcast")
	}
}
