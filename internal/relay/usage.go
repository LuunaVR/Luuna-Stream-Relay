package relay

import (
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

// SessionRecord describes one outgoing stream session. The relay reports it to
// Config.Usage when the session ends, so an admin can see who used how much and
// for how long.
type SessionRecord struct {
	Channel string
	Mode    publish.Mode
	Started time.Time // when Start was accepted
	LiveAt  time.Time // when the connection to the destination first came up; zero if it never did
	Ended   time.Time
	Reason  string // why it ended ("stopped by user", "the outage limit was reached ...", ...)
	// What happened during the session (not totals since the relay started).
	InBytes             uint64
	OutBytes            uint64
	FallbackSeconds     float64 // time spent on the fallback (or with no media) while live
	FallbackActivations uint64
}

// LiveSeconds is how long the session was connected to its destination.
func (r SessionRecord) LiveSeconds() float64 {
	if r.LiveAt.IsZero() || r.Ended.Before(r.LiveAt) {
		return 0
	}
	return r.Ended.Sub(r.LiveAt).Seconds()
}

// UsageSink receives finished sessions. It is called on the channel's own loop,
// so it must return quickly.
type UsageSink interface {
	SessionEnded(SessionRecord)
}

// SessionStatus is the running session, for the dashboard and the admin view.
type SessionStatus struct {
	StartedAt           time.Time  `json:"startedAt"`
	LiveSince           *time.Time `json:"liveSince"`
	InBytes             uint64     `json:"inBytes"`
	OutBytes            uint64     `json:"outBytes"`
	FallbackSeconds     float64    `json:"fallbackSeconds"`
	FallbackActivations uint64     `json:"fallbackActivations"`
}

// sessionStats are the baselines of the running session.
type sessionStats struct {
	started  time.Time
	inBase   uint64
	outBase  uint64
	actBase  uint64
	fallback time.Duration // fallback time of earlier spans of this session
}

func (c *Channel) beginSession(now time.Time) {
	c.sess = sessionStats{started: now, inBase: c.stats.InBytes, outBase: c.stats.OutBytes, actBase: c.stats.FallbackActivations}
}

// closeFallbackSpan adds the fallback span that is ending to the session total.
// Call it just before fallbackSince is reset.
func (c *Channel) closeFallbackSpan(now time.Time) {
	if c.out.state != OutputIdle && !c.fallbackSince.IsZero() {
		c.sess.fallback += now.Sub(c.fallbackSince)
	}
}

func (c *Channel) fallbackTotal(now time.Time) time.Duration {
	d := c.sess.fallback
	if c.out.state != OutputIdle && !c.fallbackSince.IsZero() {
		d += now.Sub(c.fallbackSince)
	}
	return d
}

// endSession reports the session that is ending (call it before the output state
// is reset).
func (c *Channel) endSession(now time.Time, reason string) {
	if c.cfg.Usage == nil {
		return
	}
	c.cfg.Usage.SessionEnded(SessionRecord{
		Channel: c.id, Mode: c.out.target.Mode,
		Started: c.sess.started, LiveAt: c.out.liveSince, Ended: now, Reason: reason,
		InBytes: c.stats.InBytes - c.sess.inBase, OutBytes: c.stats.OutBytes - c.sess.outBase,
		FallbackSeconds:     c.fallbackTotal(now).Seconds(),
		FallbackActivations: c.stats.FallbackActivations - c.sess.actBase,
	})
}

func (c *Channel) sessionStatus(now time.Time) *SessionStatus {
	if c.out.state == OutputIdle {
		return nil
	}
	ss := &SessionStatus{
		StartedAt: c.sess.started, InBytes: c.stats.InBytes - c.sess.inBase, OutBytes: c.stats.OutBytes - c.sess.outBase,
		FallbackSeconds: c.fallbackTotal(now).Seconds(), FallbackActivations: c.stats.FallbackActivations - c.sess.actBase,
	}
	if !c.out.liveSince.IsZero() {
		t := c.out.liveSince
		ss.LiveSince = &t
	}
	return ss
}
