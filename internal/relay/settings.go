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
	// BufferMs is the relay's buffer: how long frames wait before they go out, which
	// is what hides a short stall or a jittery connection from viewers. nil means the
	// default (Config.Delay, 2 s). 0 is allowed (the lowest latency, a stall is then
	// visible for a moment before the fallback takes over); at most MaxBufferMs.
	BufferMs *int `json:"bufferMs"`
	// StartWithOBS makes the broadcast start by itself when OBS starts streaming to the relay
	// (the same as pressing Start Stream on the dashboard, in the mode in force). nil means the
	// default, on. Pressing Start Stream is still possible, and a broadcast stopped on the
	// dashboard while OBS keeps streaming is not started again until OBS connects again.
	StartWithOBS *bool `json:"startWithObs"`
	// MinFallbackSeconds is the least time the stream stays on the fallback after switching to
	// it, whatever the cause, before it may switch back to OBS: for a connection that keeps
	// dropping and coming back. 0 means the default (no extra hold: it switches back once OBS
	// has been stable, about 10 s after a frame-loss switch); otherwise MinMinFallback to
	// MaxMinFallback (5 to 60 minutes). It can be changed while the stream runs and applies at
	// once, to a hold already under way too.
	MinFallbackSeconds int `json:"minFallbackSeconds"`
	// FinishFallbackVideo makes a recorded or uploaded video fallback play to its end before
	// the stream goes back to OBS: when OBS is fine again part-way through, the video that is
	// playing is finished first (a black screen or a picture is not held, it has nothing to
	// finish). Off by default. It can be changed while the stream runs and applies at once.
	FinishFallbackVideo bool `json:"finishFallbackVideo"`
}

// StartWithOBSOn reports whether Start With OBS is on (the default).
func (s Settings) StartWithOBSOn() bool { return s.StartWithOBS == nil || *s.StartWithOBS }

// TestBroadcastOn reports whether Test Broadcast is on (the default).
func (s Settings) TestBroadcastOn() bool { return s.TestBroadcast == nil || *s.TestBroadcast }

const (
	settingsFileName = "settings.json"

	// DefaultOutageLimit is the default of Config.MaxFallback; MaxOutageLimit is
	// the longest limit a streamer can choose.
	DefaultOutageLimit = 10 * time.Minute
	MaxOutageLimit     = 30 * time.Minute

	// MinMinFallback and MaxMinFallback bound the minimum fallback time a streamer can choose
	// (besides 0, the default): a shorter one is what the default rules already do.
	MinMinFallback = 5 * time.Minute
	MaxMinFallback = time.Hour
)

var (
	// ErrBadSettings means a settings value is not one of the allowed choices.
	ErrBadSettings = errors.New("relay: invalid settings")
	// ErrBufferLocked means the buffer cannot change while a stream is running: the
	// frames already queued were paced for the old one.
	ErrBufferLocked = errors.New("stop the stream before changing the buffer")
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
	if m := s.MinFallbackSeconds; m != 0 && (m < int(MinMinFallback/time.Second) || m > int(MaxMinFallback/time.Second)) {
		return fmt.Errorf("%w: minFallbackSeconds must be 0 (the default) or from %d to %d (5 to 60 minutes)", ErrBadSettings, int(MinMinFallback/time.Second), int(MaxMinFallback/time.Second))
	}
	if b := s.BufferMs; b != nil && (*b < 0 || *b > MaxBufferMs) {
		return fmt.Errorf("%w: bufferMs must be a whole number from 0 to %d", ErrBadSettings, MaxBufferMs)
	}
	return nil
}

func loadSettings(dir string) (Settings, bool) {
	b, err := os.ReadFile(filepath.Join(dir, settingsFileName))
	if err != nil {
		return Settings{}, false
	}
	var s Settings
	if json.Unmarshal(b, &s) != nil {
		return Settings{}, false
	}
	if m := s.MinFallbackSeconds; m != 0 && (m < int(MinMinFallback/time.Second) || m > int(MaxMinFallback/time.Second)) {
		s.MinFallbackSeconds = 0 // a value from before the limits: back to the default, keep the rest
	}
	if s.Validate() != nil {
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

// minFallback is the minimum time on the fallback the streamer chose (zero: none).
func (c *Channel) minFallback() time.Duration {
	return time.Duration(c.settings.MinFallbackSeconds) * time.Second
}

// holdingFallback reports whether the stream is on the fallback and the streamer's minimum
// fallback time has not passed yet, so it must not switch back to OBS.
func (c *Channel) holdingFallback(now time.Time) bool {
	hold := c.minFallback()
	return hold > 0 && c.out.state == OutputLive && c.seg.kind == SourceFallback && !c.fallbackSince.IsZero() &&
		now.Before(c.fallbackSince.Add(hold))
}

// Why the stream is held on the fallback (FallbackHold.Kind).
const (
	HoldTime  = "time"  // the minimum fallback time has not passed
	HoldVideo = "video" // the fallback video is being played to its end
)

// FallbackHold describes what is holding the stream on the fallback: the streamer's minimum
// fallback time, or the fallback video being played to its end.
type FallbackHold struct {
	Kind             string `json:"kind"`             // HoldTime or HoldVideo
	HoldSeconds      int    `json:"holdSeconds"`      // the minimum fallback time, or the length of the video
	RemainingSeconds int    `json:"remainingSeconds"` // until the stream may switch back
	InputReady       bool   `json:"inputReady"`       // OBS looks fine again and only the hold is keeping the fallback
}

func (c *Channel) fallbackHoldStatus(now time.Time) *FallbackHold {
	if c.holdingFallback(now) {
		left := c.fallbackSince.Add(c.minFallback()).Sub(now)
		return &FallbackHold{Kind: HoldTime, HoldSeconds: c.settings.MinFallbackSeconds, RemainingSeconds: int(left.Seconds() + 0.999), InputReady: c.ingestUsable()}
	}
	if c.finishHolding() {
		cp := c.seg.player
		_, dts := cp.next()
		left := time.Duration((cp.loop+1)*cp.clip.Duration-dts) * time.Millisecond
		return &FallbackHold{Kind: HoldVideo, HoldSeconds: int(cp.clip.Duration / 1000), RemainingSeconds: int(left.Seconds() + 0.999), InputReady: true}
	}
	return nil
}

// finishableClip reports whether a clip is a video the streamer may want played to its end: a
// recording, an uploaded video or a configured file. A black screen or a picture has nothing
// to finish.
func finishableClip(clip *Clip) bool {
	return clip != nil && clip.Duration > 0 && clip.Source != string(GenBlack) && clip.Source != string(GenImage)
}

// finishHolding reports whether the stream is on the fallback video, OBS is ready to take over
// again, and Finish Fallback Video is keeping the stream there until the video that is playing
// has ended.
func (c *Channel) finishHolding() bool {
	s := &c.seg
	return c.settings.FinishFallbackVideo && c.out.state == OutputLive && s.kind == SourceFallback && s.player != nil &&
		s.finishing && s.player.loop <= s.finishLoop && c.ingestUsable() && finishableClip(s.player.clip)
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
		so := s.StartWithOBSOn()
		s.StartWithOBS = &so
		ms := int(c.delay() / time.Millisecond) // the effective buffer
		s.BufferMs = &ms
	})
	return s, err
}

// SetSettings validates, applies and saves new settings. A new outage limit also
// applies to an outage that is already running.
func (c *Channel) SetSettings(s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	var saveErr, lockErr error
	err := c.do(func(now time.Time) {
		// The default buffer is kept as "not set", so a changed default still applies.
		if s.BufferMs != nil && time.Duration(*s.BufferMs)*time.Millisecond == c.cfg.Delay {
			s.BufferMs = nil
		}
		next := c.cfg.Delay
		if s.BufferMs != nil {
			next = time.Duration(*s.BufferMs) * time.Millisecond
		}
		if next != c.delay() && c.out.state != OutputIdle {
			lockErr = ErrBufferLocked
			return
		}
		if c.cfg.ClipDir != "" {
			if saveErr = saveSettings(c.cfg.ClipDir, s); saveErr != nil {
				return
			}
		}
		c.settings = s
		c.event(now, "settings changed: outage limit %s, frame loss limit %d%%, buffer %s, minimum fallback time %s", c.outageLimitText(), c.lossPercent(), c.delay(), c.minFallback())
	})
	if err != nil {
		return err
	}
	if lockErr != nil {
		return lockErr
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
