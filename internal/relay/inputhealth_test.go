package relay

import (
	"testing"
	"time"
)

// feed returns a channel whose arrival history is the primary video at 60 fps
// until `until` seconds, with the lag (arrival minus media time) given by lag(t).
func feed(lag func(t float64) float64, until float64) (*Channel, time.Time) {
	base := time.Unix(1_000_000, 0)
	c := &Channel{cfg: Config{ReturnStable: 3 * time.Second}}
	for t := 0.0; t <= until; t += 1.0 / 60 {
		at := base.Add(time.Duration(t * float64(time.Second)))
		c.addSample(at, int64((t-lag(t))*1000))
	}
	return c, base.Add(time.Duration(until * float64(time.Second)))
}

func TestInputKeepingUpJudgesTheLagTrend(t *testing.T) {
	cases := []struct {
		name  string
		lag   func(t float64) float64
		until float64
		want  bool
	}{
		{"steady lag", func(float64) float64 { return 0.6 }, 6, true},
		{"a large but constant lag is not growing", func(float64) float64 { return 7 }, 6, true},
		{"falling further behind", func(t float64) float64 { return 0.5 * t }, 6, false},
		{"a gentle catch-up", func(t float64) float64 { return 3 - 0.2*t }, 6, true},
		{"in the middle of a backlog burst", func(t float64) float64 {
			switch {
			case t < 3:
				return 7
			case t < 3.5:
				return 7 - 14*(t-3) // seven seconds of old video in half a second
			default:
				return 0
			}
		}, 4.5, false},
		{"after the burst has settled", func(t float64) float64 {
			switch {
			case t < 3:
				return 7
			case t < 3.5:
				return 7 - 14*(t-3)
			default:
				return 0
			}
		}, 7, true},
	}
	for _, tc := range cases {
		c, now := feed(tc.lag, tc.until)
		if got := c.inputKeepingUp(now); got != tc.want {
			t.Errorf("%s: inputKeepingUp = %v, want %v", tc.name, got, tc.want)
		}
	}
}
