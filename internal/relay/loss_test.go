package relay

import (
	"strings"
	"testing"
	"time"
)

// A simulated input: frames at 60 fps with some of them dropped on the way, on a
// clock the test moves, so the whole story runs instantly.
type lossRig struct {
	t     *testing.T
	c     *Channel
	now   time.Time
	frame int64   // frame slot, 60 per second
	acc   float64 // spreads the kept frames evenly
	last  time.Time
}

func newLossRig(t *testing.T, limit int) *lossRig {
	t.Helper()
	c := &Channel{cfg: Config{}.withDefaults()}
	c.settings.FrameLossPercent = limit
	now := time.Unix(1_000_000, 0)
	c.ing.connected = true
	c.ing.lossFrom = now
	return &lossRig{t: t, c: c, now: now, last: now}
}

// play runs the input for the given seconds with the given share of frames lost.
func (r *lossRig) play(seconds, lossPercent float64) {
	keep := 1 - lossPercent/100
	step := time.Second / 60
	for end := r.now.Add(time.Duration(seconds * float64(time.Second))); r.now.Before(end); r.now = r.now.Add(step) {
		r.frame++
		r.acc += keep
		if r.acc >= 1 {
			r.acc--
			r.c.addSample(r.now, r.frame*1000/60)
		}
		if r.now.Sub(r.last) >= 100*time.Millisecond { // the relay's tick
			r.last = r.now
			r.c.updateLoss(r.now)
		}
	}
}

func (r *lossRig) switches() (toFallback, back int) {
	for _, e := range r.c.events {
		switch {
		case strings.Contains(e.Message, "missing frames"):
			toFallback++
		case strings.Contains(e.Message, "arriving again"):
			back++
		}
	}
	return
}

func TestModerateFrameLossStaysLive(t *testing.T) {
	t.Parallel()
	r := newLossRig(t, 0) // the default limit: 60%
	r.play(8, 0)
	if r.c.ing.nomFrameMs < 15 || r.c.ing.nomFrameMs > 17.5 {
		t.Fatalf("the normal frame gap was learned as %.1f ms, want about 16.7", r.c.ing.nomFrameMs)
	}
	r.play(300, 30) // five minutes of 30% loss
	if r.c.ing.lossy {
		t.Fatal("30% loss switched to the fallback although the limit is 60%")
	}
	if m, ok := r.c.missingPercent(r.now); !ok || m < 25 || m > 35 {
		t.Fatalf("measured %.0f%% missing (known=%v), want about 30%%", m, ok)
	}
}

func TestHeavyLossSwitchesAndLightLossBringsItBack(t *testing.T) {
	t.Parallel()
	r := newLossRig(t, 0)
	r.play(8, 0)
	r.play(10, 75)
	if !r.c.ing.lossy {
		t.Fatal("75% loss did not switch to the fallback")
	}
	// Better, but not good: between half the limit (30%) and the limit stays put.
	r.play(40, 45)
	if !r.c.ing.lossy {
		t.Fatal("45% loss switched back: coming back needs the loss to fall to half the limit")
	}
	r.play(15, 10)
	if r.c.ing.lossy {
		t.Fatal("10% loss did not bring the stream back")
	}
	if to, back := r.switches(); to != 1 || back != 1 {
		t.Fatalf("switches: %d to the fallback, %d back; want exactly 1 and 1", to, back)
	}
}

// Loss bouncing between 65% and 75% (all above the 60% limit) must keep the
// fallback up, not flip the stream every few seconds.
func TestLossBouncingAboveTheLimitDoesNotFlip(t *testing.T) {
	t.Parallel()
	r := newLossRig(t, 0)
	r.play(8, 0)
	for i := 0; i < 60; i++ { // a minute of 65%, 75%, 65%, ...
		r.play(1, []float64{65, 75}[i%2])
	}
	if !r.c.ing.lossy {
		t.Fatal("the fallback was dropped while loss stayed above the limit")
	}
	if to, back := r.switches(); to != 1 || back != 0 {
		t.Fatalf("switches: %d to the fallback, %d back; want exactly 1 and 0", to, back)
	}
}

// Loss hovering around the limit itself (55% to 65%) switches once and then
// stays, because coming back needs far less loss than going there.
func TestLossHoveringAtTheLimitDoesNotFlip(t *testing.T) {
	t.Parallel()
	r := newLossRig(t, 0)
	r.play(8, 0)
	for i := 0; i < 90; i++ {
		r.play(1, []float64{55, 65}[i%2])
	}
	if to, back := r.switches(); to > 1 || back != 0 {
		t.Fatalf("switches: %d to the fallback, %d back; want at most one switch and none back", to, back)
	}
}

func TestOutagesOnlyNeverSwitchesOnLoss(t *testing.T) {
	t.Parallel()
	r := newLossRig(t, 100)
	r.play(8, 0)
	r.play(60, 95)
	if r.c.ing.lossy {
		t.Fatal(`"outages only" switched because of lost frames`)
	}
	if !r.c.outagesOnly() {
		t.Fatal("the limit 100 is not treated as outages only")
	}
}

func TestChangingTheLimitWhileOnTheFallbackApplies(t *testing.T) {
	t.Parallel()
	r := newLossRig(t, 0)
	r.play(8, 0)
	r.play(10, 75)
	if !r.c.ing.lossy {
		t.Fatal("setup: not on the fallback")
	}
	r.c.settings.FrameLossPercent = 100 // the streamer chooses "outages only"
	r.play(1, 75)
	if r.c.ing.lossy {
		t.Fatal("still on the fallback after choosing outages only")
	}
}

// The gap of a real stall is an outage, not frame loss: after the input resumes
// the measurement starts over instead of counting the gap against it.
func TestAStallIsNotCountedAsFrameLoss(t *testing.T) {
	t.Parallel()
	r := newLossRig(t, 0)
	r.play(8, 0)
	r.now = r.now.Add(6 * time.Second) // nothing arrives for six seconds
	r.c.ing.lossFrom = r.now           // what the relay does when the input resumes
	if _, ok := r.c.missingPercent(r.now.Add(time.Second)); ok {
		t.Fatal("a verdict was given on a window that is mostly the stall")
	}
	r.play(10, 0)
	if r.c.ing.lossy {
		t.Fatal("the stall was counted as frame loss")
	}
}

func TestFrameLossSettingIsValidated(t *testing.T) {
	t.Parallel()
	for _, bad := range []int{-1, 1, 9, 101, 1000} {
		if err := (Settings{FrameLossPercent: bad}).Validate(); err == nil {
			t.Errorf("%d%% was accepted", bad)
		}
	}
	for _, good := range []int{0, 10, 45, 60, 99, 100} {
		if err := (Settings{FrameLossPercent: good}).Validate(); err != nil {
			t.Errorf("%d%% was refused: %v", good, err)
		}
	}
}
