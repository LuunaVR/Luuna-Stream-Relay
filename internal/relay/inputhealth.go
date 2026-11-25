package relay

import (
	"slices"
	"time"
)

// Input health: "is the input keeping up with real time?"
//
// A stall (no video for StallTimeout) is caught by arrival age alone. A slow
// connection is different: video keeps trickling in, so nothing looks stalled,
// but each frame arrives later than the one before relative to its place in
// the stream, and the output falls further and further behind. Two checks
// cover it:
//
//   - while on the live input, a frame released later than its schedule by more
//     than StallTimeout means the input has fallen behind: switch to fallback;
//   - to return, the input must have been keeping up with real time over the
//     last ReturnStable: the lag (arrival time minus media time) must not be
//     growing, and must not be collapsing either. A backlog released in a burst
//     makes the lag collapse while old video is still arriving; returning in
//     the middle of it would put seconds of stale video behind the splice
//     point, so the relay waits until the burst is over and the lag has settled.

// arrivalSample records when a primary-video frame arrived and its media time.
type arrivalSample struct {
	at  time.Time
	dts int64 // ms, source timeline
}

// sampleRetention bounds the history kept for the health estimate.
const sampleRetention = 12 * time.Second

// lagSlopeLimit is the largest tolerated growth of lag per second of arrival
// time (0.1 = the input delivers at least 90% of real time).
const lagSlopeLimit = 0.1

// lagCatchUpLimit is the largest tolerated shrinking of lag per second of
// arrival time. A gentle catch-up (input a little faster than real time) is
// fine; a backlog burst shrinks the lag by seconds per second.
const lagCatchUpLimit = 0.5

func (c *Channel) addSample(now time.Time, dts int64) {
	c.ing.samples = append(c.ing.samples, arrivalSample{at: now, dts: dts})
	for len(c.ing.samples) > 0 && now.Sub(c.ing.samples[0].at) > sampleRetention {
		c.ing.samples = c.ing.samples[1:]
	}
	c.noteFrameRate()
}

// inputKeepingUp reports whether, over the last ReturnStable, media arrived at
// least as fast as real time (within lagSlopeLimit). It compares the mean lag of
// the first and last thirds of the window, which averages out arrival jitter.
func (c *Channel) inputKeepingUp(now time.Time) bool {
	w := max(c.cfg.ReturnStable, 500*time.Millisecond)
	var win []arrivalSample
	for _, s := range c.ing.samples {
		if now.Sub(s.at) <= w {
			win = append(win, s)
		}
	}
	if len(win) < 12 {
		return false
	}
	third := len(win) / 3
	meanLag := func(ss []arrivalSample) (lag, at float64) {
		for _, s := range ss {
			a := float64(s.at.UnixNano()) / 1e9
			lag += a - float64(s.dts)/1000
			at += a
		}
		n := float64(len(ss))
		return lag / n, at / n
	}
	l1, a1 := meanLag(win[:third])
	l2, a2 := meanLag(win[len(win)-third:])
	if a2-a1 < w.Seconds()*0.3 {
		return false // too short to judge
	}
	slope := (l2 - l1) / (a2 - a1)
	return slope <= lagSlopeLimit && slope >= -lagCatchUpLimit
}

// ------------------------------------------------------------ missing frames --
//
// A stream that keeps arriving but is missing frames (OBS shedding them on a bad
// connection) is not an outage, so the streamer chooses how much loss is too
// much. Missing means: of the frames the stream normally carries per second, the
// share that did not arrive over the last LossWindow. Nothing here invents
// frames; it only decides when to give up on the input and play the fallback.
//
//   - It switches to the fallback when the missing share reaches the limit.
//   - It switches back only when the share has fallen to half the limit and the
//     fallback has played for LossMinDwell, so loss bouncing around the limit
//     (65% then 75% then 62% with a 60% limit) does not flip the stream back and
//     forth every few seconds.
//   - The limit 100 means "outages only": only a real stall switches.

func (c *Channel) lossPercent() int {
	if p := c.settings.FrameLossPercent; p > 0 {
		return p
	}
	return c.cfg.LossPercent
}

func (c *Channel) outagesOnly() bool { return c.lossPercent() >= 100 }

// noteFrameRate learns the stream's normal gap between frames: the mean of the
// shorter half of the gaps, which frames dropped on the way (they leave longer
// gaps) cannot raise. It only ever gets shorter.
func (c *Channel) noteFrameRate() {
	i := &c.ing
	i.sampleCount++
	if len(i.samples) < 61 || i.sampleCount%30 != 0 {
		return
	}
	gaps := make([]float64, 0, len(i.samples)-1)
	for k := 1; k < len(i.samples); k++ {
		if d := float64(i.samples[k].dts - i.samples[k-1].dts); d > 0 {
			gaps = append(gaps, d)
		}
	}
	if len(gaps) < 30 {
		return
	}
	slices.Sort(gaps)
	half := gaps[:(len(gaps)+1)/2]
	sum := 0.0
	for _, v := range half {
		sum += v
	}
	if est := sum / float64(len(half)); est >= 4 && (i.nomFrameMs == 0 || est < i.nomFrameMs) {
		i.nomFrameMs = est
	}
}

// missingPercent is the share of the stream's normal frames that did not arrive
// over the last LossWindow. It reports false until a full window of data is
// available (after connecting, and after the input came back from a stall).
func (c *Channel) missingPercent(now time.Time) (float64, bool) {
	i := &c.ing
	if i.nomFrameMs == 0 {
		return 0, false
	}
	w := c.cfg.LossWindow
	start := now.Add(-w)
	if i.lossFrom.After(start) {
		start = i.lossFrom
	}
	span := now.Sub(start)
	if span < w*8/10 {
		return 0, false
	}
	n := 0
	for _, s := range i.samples {
		if s.at.After(start) {
			n++
		}
	}
	missing := (1 - float64(n)/span.Seconds()/(1000/i.nomFrameMs)) * 100
	return min(100, max(0, missing)), true
}

// updateLoss applies the limit with hysteresis; called every tick.
func (c *Channel) updateLoss(now time.Time) {
	i := &c.ing
	if !i.connected || i.stalled || i.problem != "" {
		i.missingKnown = false
		return
	}
	m, ok := c.missingPercent(now)
	i.missing, i.missingKnown = m, ok
	if !ok {
		return
	}
	limit := float64(c.lossPercent())
	if limit >= 100 { // outages only (also covers the setting changing while lossy)
		if i.lossy {
			i.lossy = false
			i.stableSince = now.Add(-c.cfg.ReturnStable)
			c.event(now, "only outages switch to the fallback now")
		}
		return
	}
	exit := max(5, limit/2)
	switch {
	case !i.lossy && m >= limit:
		i.lossy, i.lossySince, i.stableSince = true, now, now
		c.event(now, "input is missing frames: %.0f%% over the last %.0f s", m, c.cfg.LossWindow.Seconds())
	case i.lossy && m <= exit && now.Sub(i.lossySince) >= c.cfg.LossMinDwell:
		i.lossy = false
		i.stableSince = now.Add(-c.cfg.ReturnStable)
		c.event(now, "frames are arriving again: %.0f%% missing", m)
	}
}
