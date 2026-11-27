package relay

import (
	"time"
)

// The bitrate history: one sample a second of what came in from OBS and what went
// out to the destination, kept for the last six hours so the dashboard can draw a
// stream's whole length even after the page was opened in the middle of it.
const rateHistorySeconds = 6 * 3600

type rateSample struct {
	at      time.Time
	in, out float32 // bits per second
}

type rateRing struct {
	buf  []rateSample
	next int
	n    int
}

func (r *rateRing) add(at time.Time, in, out float64) {
	if r.buf == nil {
		r.buf = make([]rateSample, rateHistorySeconds)
	}
	r.buf[r.next] = rateSample{at: at, in: float32(in), out: float32(out)}
	r.next = (r.next + 1) % len(r.buf)
	if r.n < len(r.buf) {
		r.n++
	}
}

// since returns the samples taken at or after from, oldest first.
func (r *rateRing) since(from time.Time) []rateSample {
	if r.n == 0 {
		return nil // nothing recorded yet
	}
	var out []rateSample
	start := (r.next - r.n + len(r.buf)) % len(r.buf)
	for i := 0; i < r.n; i++ {
		s := r.buf[(start+i)%len(r.buf)]
		if !s.at.Before(from) {
			out = append(out, s)
		}
	}
	return out
}

// History is the bitrate over a stretch of time, oldest first, in equal steps of
// IntervalSeconds that end at To.
type History struct {
	IntervalSeconds int       `json:"intervalSeconds"`
	To              time.Time `json:"to"`
	InBps           []float64 `json:"inBps"`
	OutBps          []float64 `json:"outBps"`
}

// bucketRates averages samples (about one a second) into steps of step samples.
// Buckets are cut from the newest sample backwards, so the latest bucket is
// always full and the picture does not shift as time passes.
func bucketRates(samples []rateSample, step int) History {
	h := History{IntervalSeconds: step, InBps: []float64{}, OutBps: []float64{}}
	if len(samples) == 0 {
		return h
	}
	n := (len(samples) + step - 1) / step
	h.InBps, h.OutBps = make([]float64, n), make([]float64, n)
	for b, end := n-1, len(samples); b >= 0; b, end = b-1, end-step {
		from := max(0, end-step)
		var in, out float64
		for _, s := range samples[from:end] {
			in += float64(s.in)
			out += float64(s.out)
		}
		count := float64(end - from)
		h.InBps[b], h.OutBps[b] = in/count, out/count
	}
	h.To = samples[len(samples)-1].at
	return h
}

// smoothRates averages each second with the one before it (a trailing two-second
// window). A keyframe is several times the size of the other frames, so single seconds
// swing between light and heavy every two seconds even on a steady stream; two seconds
// is one GOP and reads as the steady rate the encoder is held to.
func smoothRates(samples []rateSample) []rateSample {
	out := make([]rateSample, len(samples))
	for i, s := range samples {
		out[i] = s
		if i > 0 {
			out[i].in = (s.in + samples[i-1].in) / 2
			out[i].out = (s.out + samples[i-1].out) / 2
		}
	}
	return out
}

// History returns the bitrate of the last seconds seconds (at most six hours),
// averaged into at most maxPoints equal steps.
func (c *Channel) History(seconds, maxPoints int) (History, error) {
	seconds = min(max(seconds, 1), rateHistorySeconds)
	maxPoints = max(maxPoints, 1)
	var h History
	err := c.do(func(now time.Time) {
		step := max(1, (seconds+maxPoints-1)/maxPoints)
		h = bucketRates(smoothRates(c.hist.since(now.Add(-time.Duration(seconds)*time.Second))), step)
		if h.To.IsZero() {
			h.To = now
		}
	})
	return h, err
}
