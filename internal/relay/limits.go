package relay

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxInputBitsPerSecond is the most any input may send: 20 Mbps, the absolute
	// limit. An input above it (averaged over inputLimitWindow) is disconnected.
	MaxInputBitsPerSecond = 20_000_000

	// MaxBufferMs is the largest buffer a streamer can choose.
	MaxBufferMs = 10_000

	// defaultInputLimitWindow is how many seconds of input bitrate are averaged, so a
	// keyframe burst does not count but a sustained overload does.
	defaultInputLimitWindow = 5
)

// autoStallTimeout is the stall timeout that follows the buffer: three quarters of
// it, but never below a second, so a small (or no) buffer does not turn every
// short hiccup into a switch to the fallback.
func autoStallTimeout(delay time.Duration) time.Duration {
	return max(delay*3/4, time.Second)
}

// delay is the buffer in use: the streamer's setting, or the configured default.
func (c *Channel) delay() time.Duration {
	if b := c.settings.BufferMs; b != nil {
		return time.Duration(*b) * time.Millisecond
	}
	return c.cfg.Delay
}

// stallTimeout is how long without video counts as a stall.
func (c *Channel) stallTimeout() time.Duration {
	if c.stallAuto {
		return autoStallTimeout(c.delay())
	}
	return c.cfg.StallTimeout
}

// idrWait is how long a new input may take to show a keyframe the relay can start
// from before the fallback plays instead: twice the buffer. A buffer the streamer
// chose never makes it shorter than 4 seconds, so a keyframe interval's worth of
// waiting is still there with no buffer at all.
func (c *Channel) idrWait() time.Duration {
	w := 2 * c.delay()
	if c.settings.BufferMs != nil {
		w = max(w, 4*time.Second)
	}
	return w
}

// checkInputLimit runs once a second. An input that has averaged more than the
// limit over the last few seconds is disconnected, and the dashboard says why.
func (c *Channel) checkInputLimit(now time.Time) {
	if !c.ing.connected || c.ing.handle == nil || c.ing.problem != "" {
		return
	}
	window := c.cfg.InputLimitWindow
	c.inRates = append(c.inRates, c.rateIn)
	if len(c.inRates) > window {
		c.inRates = c.inRates[len(c.inRates)-window:]
	}
	if len(c.inRates) < window {
		return
	}
	var sum float64
	for _, r := range c.inRates {
		sum += r
	}
	avg := sum / float64(window)
	if avg <= c.cfg.MaxInputBps {
		return
	}
	c.inputNotice = fmt.Sprintf("OBS was disconnected: it sent %s Mbps and the limit is %s Mbps", mbps(avg), mbps(c.cfg.MaxInputBps))
	c.ing.problem = c.inputNotice
	c.event(now, "input disconnected: %s Mbps is above the %s Mbps limit", mbps(avg), mbps(c.cfg.MaxInputBps))
	c.ing.handle.evict()
}

// mbps writes a bitrate in megabits per second: "20", "9.5".
func mbps(bps float64) string {
	return strings.TrimSuffix(strconv.FormatFloat(bps/1e6, 'f', 1, 64), ".0")
}

// checkOutputBurst notes in the events when a second of output carried a lot more than
// the seconds before it, with what the channel was doing, so that a burst (the stream
// to Twitch should be steady) can be traced afterwards.
func (c *Channel) checkOutputBurst(now time.Time) {
	if c.out.state != OutputLive {
		c.inputBurstSaid = false
		return
	}
	if c.rateOut < 5e6 {
		return
	}
	prev := c.hist.since(now.Add(-11 * time.Second))
	if len(prev) < 8 {
		return
	}
	vals := make([]float64, 0, len(prev))
	for _, s := range prev[:len(prev)-1] { // the seconds before this one
		vals = append(vals, float64(s.out))
	}
	slices.Sort(vals)
	median := vals[len(vals)/2]
	if median < 3e6 || c.rateOut < 1.3*median || now.Sub(c.lastBurstNote) < 5*time.Second {
		return
	}
	c.lastBurstNote = now
	var queued int64
	if c.out.pub != nil {
		queued = c.out.pub.queuedLen.Load()
	}
	// Frames go out as they come in, so a second that was as heavy on the way in is OBS's own
	// doing, not the relay's: say that once for the session instead of at every burst.
	// The buffer holds frames for a moment, so a second that is heavy on the way out was heavy on
	// the way in a moment earlier: compare with the heaviest second of the last few, not only this one.
	heaviestIn := c.rateIn
	for _, s := range c.hist.since(now.Add(-6 * time.Second)) {
		heaviestIn = max(heaviestIn, float64(s.in))
	}
	if queued == 0 && heaviestIn >= 0.85*c.rateOut {
		if !c.inputBurstSaid {
			c.inputBurstSaid = true
			c.event(now, "OBS itself sends unevenly from one second to the next (%s Mbps in one second after about %s Mbps, probably its keyframes, which are several times the size of other frames); the relay passes the frames on as they arrive, so the stream to Twitch does the same", mbps(c.rateIn), mbps(median))
		}
		return
	}
	c.event(now, "output burst: %s Mbps in one second after about %s Mbps (source %s, input %s Mbps, %d queued, %d dropped)",
		mbps(c.rateOut), mbps(median), c.seg.kind, mbps(c.rateIn), queued, c.stats.Dropped)
}
