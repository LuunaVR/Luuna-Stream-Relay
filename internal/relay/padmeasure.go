package relay

import "time"

// Generated fallback clips are padded to the bitrate the stream really has, so that the switch to
// the fallback does not show Twitch a sudden drop. That bitrate is measured once per connection of
// OBS: a few seconds after the input starts (and only while it is healthy) its average over a
// window is taken. A one-second reading would not do: a constant-bitrate encoder swings from
// second to second, mostly around its keyframes.

const (
	defaultPadMeasureDelay  = 3 * time.Second  // wait after the input starts before measuring
	defaultPadMeasureWindow = 10 * time.Second // length of the average

	padRound     = 100 // the measured rate is rounded to this many kbps
	padTolerance = 300 // a kept clip padded within this many kbps of the target still fits
)

// padsAgree says whether two paddings are close enough to share a prepared clip.
func padsAgree(a, b int) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= padTolerance
}

// padMeasure is the measurement of one connection of OBS.
type padMeasure struct {
	handle *IngestHandle // the connection being measured
	seen   time.Time     // when it was first seen healthy
	from   time.Time     // start of the window (zero until it starts)
	bytes0 uint64        // input bytes at the start of the window
	done   bool
}

// measurePad runs on every tick. It restarts whenever the input is not healthy, so a stream that
// is already struggling never sets the padding.
func (c *Channel) measurePad(now time.Time) {
	if c.cfg.PadKbps != 0 || c.cfg.Generator == nil {
		return // the padding is fixed or there is nothing to pad
	}
	pm := &c.pm
	if !c.ing.connected || c.ing.handle == nil {
		*pm = padMeasure{}
		return
	}
	if pm.handle != c.ing.handle {
		*pm = padMeasure{handle: c.ing.handle}
	}
	if pm.done {
		return
	}
	if c.ing.stalled || c.ing.lagging || c.ing.lossy || c.ing.problem != "" || c.seg.kind == SourceFallback || c.manual {
		pm.seen, pm.from = time.Time{}, time.Time{}
		return
	}
	if pm.seen.IsZero() {
		pm.seen = now
	}
	if pm.from.IsZero() {
		if now.Sub(pm.seen) >= c.cfg.PadMeasureDelay {
			pm.from, pm.bytes0 = now, c.stats.InBytes
		}
		return
	}
	el := now.Sub(pm.from)
	if el < c.cfg.PadMeasureWindow {
		return
	}
	pm.done = true
	kbps := int(float64(c.stats.InBytes-pm.bytes0) * 8 / el.Seconds() / 1000)
	kbps = (kbps + padRound/2) / padRound * padRound
	if kbps <= 0 {
		return
	}
	kbps = min(kbps, maxPadKbps)
	c.applyMeasuredPad(kbps, now)
}

// applyMeasuredPad takes a measured bitrate as the padding target. A measurement within the
// tolerance of the target already in use changes nothing, so the clips already prepared stay.
func (c *Channel) applyMeasuredPad(kbps int, now time.Time) {
	old := c.refKbps
	if c.cfg.Log != nil {
		c.cfg.Log.Info("padding measured", "kbps", kbps, "target_kbps", old, "kept", old != 0 && padsAgree(old, kbps))
	}
	if old != 0 && padsAgree(old, kbps) {
		return
	}
	c.savePadKbps(kbps)
	c.event(now, "padding for fallback clips set to %d kbps (measured from the input)", kbps)
	// A generated clip in use is made again for the new padding (a kept one that fits is loaded).
	if c.clip != nil && c.gen == nil && c.ref != nil &&
		(c.clip.Source == string(GenBlack) || c.clip.Source == string(GenImage) || c.clip.Source == string(GenVideo)) {
		c.regenerateForPadding(now)
	}
}

// regenerateForPadding makes the generated clip in use again for the new padding.
func (c *Channel) regenerateForPadding(now time.Time) {
	kind := GenKind(c.clip.Source)
	if err := c.startGeneration(kind, nil, true, true, now); err != nil {
		c.event(now, "could not prepare the fallback again for the new padding: %s", err.Error())
		return
	}
	c.event(now, "preparing the fallback again for the new padding")
}
