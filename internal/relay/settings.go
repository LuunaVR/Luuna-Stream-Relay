package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Settings are the options a streamer changes from the dashboard. They are saved
// next to the channel's clips and survive restarts.
type Settings struct {
	// OutageLimitMinutes is how long one outage may last on the fallback before
	// the broadcast is ended: any whole number from 5 to 30. Zero means "the default"
	// (Config.MaxFallback, 10 minutes unless configured otherwise).
	OutageLimitMinutes int `json:"outageLimitMinutes"`
	// FrameLossPercent is how much of the stream's frames may be missing (for a
	// few seconds) before the stream switches to the fallback: 10 to 99, or 100
	// for "outages only" (only a real stall switches). Zero means the default
	// (Config.LossPercent, 60).
	FrameLossPercent int `json:"frameLossPercent"`
	// TestBroadcast makes Start send a private Twitch bandwidth test (nobody can
	// watch it and followers are not notified) instead of going live. nil means
	// the default, on: going live has to be chosen on purpose.
	TestBroadcast *bool `json:"testBroadcast"`
}

// TestBroadcastOn reports whether Test Broadcast is on (the default).
func (s Settings) TestBroadcastOn() bool { return s.TestBroadcast == nil || *s.TestBroadcast }

const (
	settingsFileName = "settings.json"

	// DefaultOutageLimit is the default of Config.MaxFallback; MaxOutageLimit is
	// the longest limit a streamer can choose.
	DefaultOutageLimit = 10 * time.Minute
	MaxOutageLimit     = 30 * time.Minute
)

var (
	// ErrBadSettings means a settings value is not one of the allowed choices.
	ErrBadSettings = errors.New("relay: invalid settings")
	// ErrNotInOutage means there is no outage to add time to: the broadcast is
	// not running on the fallback.
	ErrNotInOutage = errors.New("the stream is not on the fallback")
)

// Validate checks the settings against the allowed choices.
func (s Settings) Validate() error {
	m := s.OutageLimitMinutes
	if m != 0 && (m < 5 || m > int(MaxOutageLimit/time.Minute)) {
		return fmt.Errorf("%w: outageLimitMinutes must be a whole number from 5 to 30", ErrBadSettings)
	}
	if p := s.FrameLossPercent; p != 0 && (p < 10 || p > 100) {
		return fmt.Errorf("%w: frameLossPercent must be a whole number from 10 to 100", ErrBadSettings)
	}
	return nil
}

func loadSettings(dir string) (Settings, bool) {
	b, err := os.ReadFile(filepath.Join(dir, settingsFileName))
	if err != nil {
		return Settings{}, false
	}
	var s Settings
	if json.Unmarshal(b, &s) != nil || s.Validate() != nil {
		return Settings{}, false
	}
	return s, true
}

func saveSettings(dir string, s Settings) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, settingsFileName), b)
}

// OutageStatus describes the time left in the current outage (the broadcast is
// running on the fallback, or has no media, because the input is gone).
type OutageStatus struct {
	LimitSeconds     int `json:"limitSeconds"`     // the full countdown: the streamer's outage limit
	ElapsedSeconds   int `json:"elapsedSeconds"`   // time since the outage began or time was last added
	RemainingSeconds int `json:"remainingSeconds"` // until the broadcast is ended
}

// outageActive reports whether the live broadcast is currently without its input.
func (c *Channel) outageActive() bool {
	return c.out.state == OutputLive && c.seg.kind != SourceIngest && !c.fallbackSince.IsZero()
}

// outageLimit is the countdown: the streamer's setting, or the configured default.
func (c *Channel) outageLimit() time.Duration {
	if m := c.settings.OutageLimitMinutes; m > 0 {
		return time.Duration(m) * time.Minute
	}
	return c.cfg.MaxFallback
}

// outageStart is when the countdown last started: the beginning of the outage,
// or the last time the streamer added time.
func (c *Channel) outageStart() time.Time {
	if c.outageRefreshed.After(c.fallbackSince) {
		return c.outageRefreshed
	}
	return c.fallbackSince
}

func (c *Channel) outageStatus(now time.Time) *OutageStatus {
	if !c.outageActive() {
		return nil
	}
	limit, elapsed := c.outageLimit(), now.Sub(c.outageStart())
	return &OutageStatus{
		LimitSeconds:     int(limit.Seconds()),
		ElapsedSeconds:   int(elapsed.Seconds()),
		RemainingSeconds: max(0, int((limit - elapsed).Seconds())),
	}
}

// Settings returns the channel's current settings; the outage limit is always the
// effective one (the default is filled in).
func (c *Channel) Settings() (Settings, error) {
	var s Settings
	err := c.do(func(time.Time) {
		s = c.settings
		if s.OutageLimitMinutes == 0 {
			s.OutageLimitMinutes = int(c.cfg.MaxFallback / time.Minute) // the effective default
		}
		if s.FrameLossPercent == 0 {
			s.FrameLossPercent = c.cfg.LossPercent
		}
		on := s.TestBroadcastOn()
		s.TestBroadcast = &on
	})
	return s, err
}

// SetSettings validates, applies and saves new settings. A new outage limit also
// applies to an outage that is already running.
func (c *Channel) SetSettings(s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	var saveErr error
	err := c.do(func(now time.Time) {
		if c.cfg.ClipDir != "" {
			if saveErr = saveSettings(c.cfg.ClipDir, s); saveErr != nil {
				return
			}
		}
		c.settings = s
		c.event(now, "settings changed: outage limit %s, frame loss limit %d%%", c.outageLimitText(), c.lossPercent())
	})
	if err != nil {
		return err
	}
	return saveErr
}

// AddOutageTime starts the outage countdown again from the full limit, so a
// streamer who is away from the PC can keep the broadcast alive from a phone for
// as long as they choose to. It can be used any number of times. It does nothing
// else: it never starts or stops a stream.
func (c *Channel) AddOutageTime() (OutageStatus, error) {
	var st OutageStatus
	var opErr error
	err := c.do(func(now time.Time) {
		if !c.outageActive() {
			opErr = ErrNotInOutage
			return
		}
		c.outageRefreshed = now
		c.event(now, "time added: the broadcast now ends after %s on the fallback", c.outageLimitText())
		st = *c.outageStatus(now)
	})
	if err != nil {
		return st, err
	}
	return st, opErr
}

func (c *Channel) outageLimitText() string {
	return c.outageLimit().Round(time.Second).String()
}
