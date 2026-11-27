package relay

import (
	"slices"
	"time"
)

// diagEvery is how often the live input is described in the log.
const diagEvery = 5 * time.Second

// diag writes one line to the log about how the buffer between the input and the output stands.
// It is there to see afterwards why a stream ended or switched when it did. It holds no secrets
// and nothing from the media itself.
func (c *Channel) diag(now time.Time, what string, kv ...any) {
	if c.cfg.Log == nil {
		return
	}
	s := &c.seg
	pending := 0
	var first, last time.Time
	for _, p := range c.buf {
		if p.Gen != s.gen {
			continue
		}
		pending++
		if first.IsZero() {
			first = p.Arrival
		}
		last = p.Arrival
	}
	args := []any{"what", what, "output", string(c.out.state), "source", string(s.kind),
		"delay_ms", c.delay().Milliseconds(), "pending", pending,
		"oldest_waited_ms", ageMs(now, first), "newest_waited_ms", ageMs(now, last),
		"segment_s", ageMs(now, s.started) / 1000, "drift_ms", int64(s.driftMs), "frame_ms", c.out.frameDur,
		"connected", c.ing.connected, "stopped_on_purpose", c.ing.endedClean,
		"stalled", c.ing.stalled, "lagging", c.ing.lagging, "lossy", c.ing.lossy}
	if n := len(s.margins); n > 0 {
		m := slices.Clone(s.margins)
		slices.Sort(m)
		args = append(args, "margin_median_ms", int64(m[n/2]))
	}
	c.cfg.Log.Info("relay diagnostic", append(args, kv...)...)
}

// ageMs is how long ago t was, in milliseconds (0 when there is no such time).
func ageMs(now, t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return now.Sub(t).Milliseconds()
}
