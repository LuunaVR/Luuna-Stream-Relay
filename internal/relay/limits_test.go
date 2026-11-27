package relay

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTheInputLimitCanNeverBeRaisedAbove20Mbps(t *testing.T) {
	for _, in := range []float64{0, -1, 25e6, 1e9} {
		if got := (Config{MaxInputBps: in}).withDefaults().MaxInputBps; got != MaxInputBitsPerSecond {
			t.Errorf("MaxInputBps %v became %v, want the 20 Mbps limit", in, got)
		}
	}
	if got := (Config{MaxInputBps: 5e6}).withDefaults().MaxInputBps; got != 5e6 {
		t.Errorf("a lower limit was changed to %v", got)
	}
}

func TestMbpsText(t *testing.T) {
	for in, want := range map[float64]string{20e6: "20", 9.5e6: "9.5", 8e5: "0.8", 22.04e6: "22"} {
		if got := mbps(in); got != want {
			t.Errorf("mbps(%v) = %q, want %q", in, got, want)
		}
	}
}

// An input above the limit is disconnected after a few seconds, and the dashboard
// is told why; one under it is left alone.
func TestAnInputAboveTheLimitIsDisconnected(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{MaxInputBps: 400_000, InputLimitWindow: 2}) // the test feed is about 1.4 Mbps
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	h.waitFor("the input to be disconnected", 8*time.Second, func() bool {
		st, err := h.ch.Status()
		return err == nil && st.InputNotice != ""
	})
	st, _ := h.ch.Status()
	if !strings.Contains(st.InputNotice, "limit is 0.4 Mbps") || !strings.Contains(st.InputNotice, "disconnected") {
		t.Fatalf("the notice: %q", st.InputNotice)
	}
	if !strings.Contains(eventText(st), "above the 0.4 Mbps limit") {
		t.Fatalf("events:\n%s", eventText(st))
	}
	select {
	case <-f.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the sender was not disconnected")
	}
	f.disconnect() // what the ingest server does when the connection is gone
	// A new, well-behaved connection clears the notice.
	h.ch.cfg.MaxInputBps = 50e6
	g := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer g.disconnect()
	h.waitFor("the notice to clear on a new connection", 3*time.Second, func() bool {
		st, err := h.ch.Status()
		return err == nil && st.InputNotice == "" && st.InputConnected
	})
}

func TestAnInputUnderTheLimitIsLeftAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{InputLimitWindow: 2})
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(3500 * time.Millisecond)
	st, _ := h.ch.Status()
	if st.InputNotice != "" || !st.InputConnected {
		t.Fatalf("an input under 20 Mbps was disturbed: %+v", st.InputNotice)
	}
}

func TestBufferSettingRange(t *testing.T) {
	zero, max, over, neg := 0, MaxBufferMs, MaxBufferMs+1, -1
	for _, c := range []struct {
		ms *int
		ok bool
	}{{nil, true}, {&zero, true}, {&max, true}, {&over, false}, {&neg, false}} {
		err := Settings{BufferMs: c.ms}.Validate()
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrBadSettings)) {
			t.Errorf("buffer %v: %v", c.ms, err)
		}
	}
}

func TestAutomaticStallTimeoutFollowsTheBufferButNotBelowASecond(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{0: time.Second, 500 * time.Millisecond: time.Second, 2 * time.Second: 1500 * time.Millisecond, 10 * time.Second: 7500 * time.Millisecond} {
		if got := autoStallTimeout(in); got != want {
			t.Errorf("autoStallTimeout(%v) = %v, want %v", in, got, want)
		}
	}
	zero := 0
	c := &Channel{cfg: Config{Delay: 2 * time.Second}.withDefaults(), stallAuto: true}
	if c.stallTimeout() != 1500*time.Millisecond || c.delay() != 2*time.Second || c.idrWait() != 4*time.Second {
		t.Fatalf("defaults: stall %v delay %v idr wait %v", c.stallTimeout(), c.delay(), c.idrWait())
	}
	c.settings.BufferMs = &zero
	if c.stallTimeout() != time.Second || c.delay() != 0 || c.idrWait() != 4*time.Second {
		t.Fatalf("no buffer: stall %v delay %v idr wait %v", c.stallTimeout(), c.delay(), c.idrWait())
	}
	// A buffer set in the configuration keeps its own timing; only a streamer's choice gets the floor.
	cfgOnly := &Channel{cfg: Config{Delay: 400 * time.Millisecond}.withDefaults()}
	if cfgOnly.idrWait() != 800*time.Millisecond {
		t.Fatalf("a configured 400 ms buffer waits %v for a keyframe, want 800 ms", cfgOnly.idrWait())
	}
	// A configured stall timeout is not touched by the buffer.
	c = &Channel{cfg: Config{Delay: 2 * time.Second, StallTimeout: 300 * time.Millisecond}.withDefaults()}
	c.settings.BufferMs = &zero
	if c.stallTimeout() != 300*time.Millisecond {
		t.Fatalf("a configured stall timeout became %v", c.stallTimeout())
	}
}

func TestTheBufferIsASettingThatCannotChangeMidStream(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	st, _ := h.ch.Settings()
	if st.BufferMs == nil || *st.BufferMs != 400 {
		t.Fatalf("the effective default buffer: %v", st.BufferMs)
	}
	zero := 0
	st.BufferMs = &zero
	if err := h.ch.SetSettings(st); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.ch.Settings(); got.BufferMs == nil || *got.BufferMs != 0 {
		t.Fatalf("the buffer after setting 0: %v", got.BufferMs)
	}
	if s, _ := h.ch.Status(); s.DelayBudgetMs != 0 {
		t.Fatalf("the status still shows a %d ms buffer", s.DelayBudgetMs)
	}
	// Running with no buffer: video passes and the latency is tiny.
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 5*time.Second)
	time.Sleep(1500 * time.Millisecond)
	if s, _ := h.ch.Status(); s.LatencyMs == nil || *s.LatencyMs > 150 {
		t.Fatalf("latency with no buffer: %v", s.LatencyMs)
	}
	// While it runs the buffer is locked (the same value is fine).
	want := 1500
	st.BufferMs = &want
	if err := h.ch.SetSettings(st); !errors.Is(err, ErrBufferLocked) {
		t.Fatalf("changing the buffer mid-stream: %v", err)
	}
	st.BufferMs = &zero
	if err := h.ch.SetSettings(st); err != nil {
		t.Fatalf("saving the same buffer mid-stream: %v", err)
	}
}

func TestAnOutputBurstIsNotedInTheEvents(t *testing.T) {
	c := &Channel{cfg: Config{}.withDefaults()}
	c.out.state = OutputLive
	now := time.Unix(2_000_000, 0)
	for i := 0; i < 12; i++ {
		c.hist.add(now.Add(time.Duration(i)*time.Second), 9.4e6, 9.4e6)
	}
	at := now.Add(12 * time.Second)
	c.rateOut, c.rateIn = 14.2e6, 9.4e6
	c.hist.add(at, c.rateIn, c.rateOut)
	c.checkOutputBurst(at)
	if len(c.events) != 1 || !strings.Contains(c.events[0].Message, "output burst: 14.2 Mbps in one second after about 9.4 Mbps") {
		t.Fatalf("events: %+v", c.events)
	}
	// Not again within five seconds, and ordinary variation is not a burst.
	c.checkOutputBurst(at.Add(time.Second))
	c.rateOut = 9.9e6
	c.checkOutputBurst(at.Add(8 * time.Second))
	if len(c.events) != 1 {
		t.Fatalf("a second note: %+v", c.events)
	}
}

func TestABurstThatCameInWithTheInputIsSaidOnceAsOBSs(t *testing.T) {
	c := &Channel{cfg: Config{}.withDefaults()}
	c.out.state = OutputLive
	now := time.Unix(2_000_000, 0)
	for i := 0; i < 12; i++ {
		c.hist.add(now.Add(time.Duration(i)*time.Second), 7e6, 7e6)
	}
	at := now.Add(12 * time.Second)
	c.rateOut, c.rateIn = 11.6e6, 11.2e6 // the input was just as heavy
	c.hist.add(at, c.rateIn, c.rateOut)
	c.checkOutputBurst(at)
	if len(c.events) != 1 || !strings.Contains(c.events[0].Message, "OBS itself sends unevenly") || strings.Contains(c.events[0].Message, "output burst") {
		t.Fatalf("events: %+v", c.events)
	}
	// Later ones in the same session say nothing more.
	at2 := at.Add(7 * time.Second)
	c.hist.add(at2, c.rateIn, c.rateOut)
	c.checkOutputBurst(at2)
	if len(c.events) != 1 {
		t.Fatalf("it was said again: %+v", c.events)
	}
}

func TestTheChartAveragesTwoSecondsSoAKeyframeDoesNotMakeItSwing(t *testing.T) {
	at := time.Unix(2_000_000, 0)
	var in []rateSample
	for i, v := range []float32{7e6, 11e6, 7e6, 11e6, 7e6, 11e6} {
		in = append(in, rateSample{at: at.Add(time.Duration(i) * time.Second), in: v, out: v})
	}
	out := smoothRates(in)
	for i := 1; i < len(out); i++ {
		if out[i].in != 9e6 || out[i].out != 9e6 {
			t.Fatalf("sample %d: %v", i, out[i])
		}
	}
	if out[0].in != 7e6 {
		t.Fatalf("the first sample has nothing before it: %v", out[0])
	}
}

func TestABurstThatCameInWithTheInputTwoSecondsEarlierIsOBSsToo(t *testing.T) {
	c := &Channel{cfg: Config{}.withDefaults()}
	c.out.state = OutputLive
	now := time.Unix(2_000_000, 0)
	for i := 0; i < 12; i++ {
		c.hist.add(now.Add(time.Duration(i)*time.Second), 9e6, 9e6)
	}
	// OBS sent a heavy second two seconds ago (the relay's buffer delays it); this second it comes out.
	c.hist.add(now.Add(12*time.Second), 12.5e6, 9e6)
	c.hist.add(now.Add(13*time.Second), 9e6, 9e6)
	at := now.Add(14 * time.Second)
	c.rateIn, c.rateOut = 9e6, 12.4e6
	c.hist.add(at, c.rateIn, c.rateOut)
	c.checkOutputBurst(at)
	if len(c.events) != 1 || !strings.Contains(c.events[0].Message, "OBS itself sends unevenly") {
		t.Fatalf("events: %+v", c.events)
	}
}

// 60 fps arrives with whole millisecond timestamps (gaps of 16 and 17, two thirds of them 17); the
// frame rate read from them is 60, not the 59.4 an average of the middle of the sorted gaps gave.
func TestTheFrameRateIsReadExactlyFromWholeMillisecondTimestamps(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fps  float64
		want float64
	}{{60, 60}, {30, 30}, {24, 24}, {59.94, 59.94}, {144, 144}} {
		ch := &Channel{}
		for i := 0; i < 121; i++ {
			ch.ing.videoDTS = append(ch.ing.videoDTS, int64(float64(i)*1000/c.fps+0.5))
		}
		got := 1000 / ch.ingestFrameDuration()
		if got < c.want*0.998 || got > c.want*1.002 {
			t.Errorf("%v fps read as %.2f", c.fps, got)
		}
	}
	// A stall or a dropped picture does not move it.
	ch := &Channel{}
	for i := 0; i < 121; i++ {
		ts := int64(float64(i)*1000/60 + 0.5)
		if i > 40 {
			ts += 250 // a stall of a quarter of a second
		}
		ch.ing.videoDTS = append(ch.ing.videoDTS, ts)
	}
	if got := 1000 / ch.ingestFrameDuration(); got < 59.8 || got > 60.2 {
		t.Errorf("with a stall: %.2f", got)
	}
}

// The bitrate for the dock is renewed several times a second, not once a second.
func TestTheLiveBitrateMovesWithinAFractionOfASecond(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	if r := h.ch.LiveRates(); r.In != 0 || r.Out != 0 {
		t.Fatalf("rates before any input: %+v", r)
	}
	deadline := time.Now().Add(900 * time.Millisecond)
	var seen []float64
	for time.Now().Before(deadline) {
		if r := h.ch.LiveRates(); r.In > 0 && (len(seen) == 0 || seen[len(seen)-1] != r.In) {
			seen = append(seen, r.In)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(seen) < 3 {
		t.Fatalf("the rate changed %d times in 0.9 s: %v", len(seen), seen)
	}
}
