package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// A synthetic OBS that sheds video frames the way real OBS does on a bad
// connection: the video keeps arriving, but with frames missing. How much loss is
// too much is the streamer's setting (default 60%, 100 = "outages only").

func lossConfig() relay.Config {
	cfg := testConfig
	cfg.LossWindow = 2 * time.Second // production uses 5 s and 10 s; same logic, quicker tests
	cfg.LossMinDwell = 3 * time.Second
	return cfg
}

func onFallback(s relay.Status) bool { return s.Source == relay.SourceFallback }
func onInput(s relay.Status) bool    { return s.Source == relay.SourceIngest }

func eventsText(st relay.Status) string {
	var b strings.Builder
	for _, e := range st.Events {
		b.WriteString(e.Message)
		b.WriteString("\n")
	}
	return b.String()
}

// Choppy video below the limit stays live: nothing is invented and nothing is
// given up.
func TestModerateFrameLossStaysOnTheLiveInput(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, lossConfig(), 3000)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	time.Sleep(4 * time.Second) // a clean start: the relay learns the frame rate
	p.drop.Store(30)
	time.Sleep(10 * time.Second)

	st, _ := r.ch.Status()
	if st.Source != relay.SourceIngest || st.Stats.FallbackActivations != 0 {
		t.Fatalf("30%% frame loss left the live input (source %s, %d fallbacks); events:\n%s", st.Source, st.Stats.FallbackActivations, eventsText(st))
	}
	if st.InputMissingPercent == nil || *st.InputMissingPercent < 20 || *st.InputMissingPercent > 40 {
		t.Fatalf("measured missing frames: %v, want about 30%%", st.InputMissingPercent)
	}
	noViolations(t, onlySession(t, r))
}

func TestHeavyFrameLossSwitchesToTheFallbackAndBack(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, lossConfig(), 3000)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	time.Sleep(4 * time.Second)
	p.drop.Store(80)
	st := r.waitFor("the fallback", 15*time.Second, onFallback)
	if !st.InputLossy {
		t.Fatalf("on the fallback but not because of frame loss: %+v", st)
	}
	p.drop.Store(0)
	r.waitFor("the live input again", 25*time.Second, onInput)
	st, _ = r.ch.Status()
	if st.Stats.FallbackActivations != 1 {
		t.Fatalf("%d switches to the fallback, want 1; events:\n%s", st.Stats.FallbackActivations, eventsText(st))
	}
	if !strings.Contains(eventsText(st), "missing frames") || !strings.Contains(eventsText(st), "arriving again") {
		t.Fatalf("the switch was not explained in the events:\n%s", eventsText(st))
	}
}

// Loss that keeps bouncing between 65% and 75% (above the 60% limit) must keep the
// fallback up: one switch, not a flip every few seconds.
func TestLossBouncingAboveTheLimitSwitchesOnlyOnce(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, lossConfig(), 3000)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	time.Sleep(4 * time.Second)
	for i := 0; i < 16; i++ {
		p.drop.Store([]int32{65, 75}[i%2])
		time.Sleep(time.Second)
	}
	st, _ := r.ch.Status()
	if st.Source != relay.SourceFallback {
		t.Fatalf("the stream went back to the input while loss stayed above the limit; events:\n%s", eventsText(st))
	}
	if st.Stats.FallbackActivations != 1 {
		t.Fatalf("%d switches to the fallback, want exactly 1; events:\n%s", st.Stats.FallbackActivations, eventsText(st))
	}
}

// With "outages only" the stream stays on a choppy input, and a real outage
// still switches.
func TestOutagesOnlyIgnoresFrameLossButNotAStall(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, lossConfig(), 3000)
	if err := r.ch.SetSettings(relay.Settings{FrameLossPercent: 100}); err != nil {
		t.Fatal(err)
	}
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	time.Sleep(4 * time.Second)
	p.drop.Store(85)
	time.Sleep(8 * time.Second)
	if st, _ := r.ch.Status(); st.Source != relay.SourceIngest || st.Stats.FallbackActivations != 0 {
		t.Fatalf("85%% frame loss switched with outages only chosen (source %s); events:\n%s", st.Source, eventsText(st))
	}
	p.drop.Store(0)
	r.inLink.Freeze(true) // a real outage
	r.waitFor("the fallback during a real outage", 10*time.Second, onFallback)
	r.inLink.Freeze(false)
	r.waitFor("the live input again", 25*time.Second, onInput)
}
