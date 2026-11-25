package relay

import (
	"testing"
	"time"
)

// A channel that has not recorded anything yet answers with an empty history,
// not a crash.
func TestAnEmptyRingHasNoSamples(t *testing.T) {
	var r rateRing
	if got := r.since(time.Time{}); len(got) != 0 {
		t.Fatalf("samples in an empty ring: %v", got)
	}
	h := NewChannel("fresh", Config{})
	defer h.Close()
	got, err := h.History(60, 720)
	if err != nil || got.InBps == nil || got.OutBps == nil || got.To.IsZero() {
		t.Fatalf("history of a fresh channel: %+v %v", got, err)
	}
}

func TestTheRingKeepsTheNewestSecondsInOrder(t *testing.T) {
	var r rateRing
	base := time.Unix(1_000_000, 0)
	for i := 0; i < rateHistorySeconds+50; i++ {
		r.add(base.Add(time.Duration(i)*time.Second), float64(i), float64(i)*2)
	}
	all := r.since(time.Time{})
	if len(all) != rateHistorySeconds {
		t.Fatalf("kept %d samples, want %d (six hours)", len(all), rateHistorySeconds)
	}
	if all[0].in != 50 || all[len(all)-1].in != float32(rateHistorySeconds+49) {
		t.Fatalf("oldest %v newest %v: the oldest 50 should have been dropped", all[0].in, all[len(all)-1].in)
	}
	for i := 1; i < len(all); i++ {
		if !all[i].at.After(all[i-1].at) {
			t.Fatal("samples are not in time order")
		}
	}
	recent := r.since(base.Add(time.Duration(rateHistorySeconds+49-9) * time.Second))
	if len(recent) != 10 {
		t.Fatalf("the last ten seconds: %d samples", len(recent))
	}
}

func TestBucketsAreCutFromTheNewestBackAndAverage(t *testing.T) {
	base := time.Unix(1_000_000, 0)
	var samples []rateSample
	for i := 1; i <= 10; i++ { // 1..10 bits per second
		samples = append(samples, rateSample{at: base.Add(time.Duration(i) * time.Second), in: float32(i), out: float32(i * 10)})
	}
	one := bucketRates(samples, 1)
	if len(one.InBps) != 10 || one.InBps[0] != 1 || one.InBps[9] != 10 || one.IntervalSeconds != 1 {
		t.Fatalf("one-second steps: %+v", one)
	}
	if !one.To.Equal(base.Add(10 * time.Second)) {
		t.Fatalf("to = %v", one.To)
	}
	// Steps of four from the newest back: [7..10] [3..6] [1..2].
	four := bucketRates(samples, 4)
	if len(four.InBps) != 3 || four.InBps[2] != 8.5 || four.InBps[1] != 4.5 || four.InBps[0] != 1.5 || four.OutBps[2] != 85 {
		t.Fatalf("steps of four: %+v", four)
	}
	if empty := bucketRates(nil, 3); len(empty.InBps) != 0 || len(empty.OutBps) != 0 {
		t.Fatalf("empty: %+v", empty)
	}
}

// The running channel records a sample every second, so a stream's history can be
// drawn from it.
func TestAChannelRecordsItsBitrateEverySecond(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(3500 * time.Millisecond)
	got, err := h.ch.History(60, 720)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.InBps) < 2 || len(got.InBps) > 6 || len(got.InBps) != len(got.OutBps) || got.IntervalSeconds != 1 {
		t.Fatalf("history after 3.5 s: %d points every %d s", len(got.InBps), got.IntervalSeconds)
	}
	var top float64
	for _, v := range got.InBps {
		top = max(top, v)
	}
	if top <= 0 {
		t.Fatalf("no input bitrate was recorded: %+v", got.InBps)
	}
	if time.Since(got.To) > 3*time.Second {
		t.Fatalf("the history ends %v ago", time.Since(got.To))
	}
	// A longer look is averaged into fewer, wider steps.
	if long, _ := h.ch.History(3600*5, 3); long.IntervalSeconds < 6000 || len(long.InBps) > 3 {
		t.Fatalf("five hours into three points: step %d s, %d points", long.IntervalSeconds, len(long.InBps))
	}
}
