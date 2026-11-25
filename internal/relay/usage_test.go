package relay

import (
	"strings"
	"sync"
	"testing"
	"time"
)

type recordingSink struct {
	mu   sync.Mutex
	recs []SessionRecord
}

func (r *recordingSink) SessionEnded(rec SessionRecord) {
	r.mu.Lock()
	r.recs = append(r.recs, rec)
	r.mu.Unlock()
}

func (r *recordingSink) all() []SessionRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SessionRecord(nil), r.recs...)
}

// Every ended session is reported with what happened during it: how long it was
// live, the data that went in and out, and the time on the fallback.
func TestFinishedSessionsAreReportedWithTheirOwnNumbers(t *testing.T) {
	t.Parallel()
	sink := &recordingSink{}
	h := newHarness(t, Config{Usage: sink})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f1 := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(600 * time.Millisecond)
	if st, _ := h.ch.Status(); st.Session == nil || st.Session.LiveSince == nil || st.Session.InBytes == 0 {
		t.Fatalf("the running session is not described: %+v", st.Session)
	}
	f1.disconnect()
	h.waitSource(SourceFallback, 3*time.Second)
	time.Sleep(900 * time.Millisecond) // on the fallback
	if err := h.ch.Stop(); err != nil {
		t.Fatal(err)
	}
	if st, _ := h.ch.Status(); st.Session != nil {
		t.Fatalf("a stopped channel still reports a session: %+v", st.Session)
	}

	recs := sink.all()
	if len(recs) != 1 {
		t.Fatalf("%d records, want 1", len(recs))
	}
	r := recs[0]
	if r.Channel != "test" || r.Mode != "local" || r.Reason != "stopped by user" {
		t.Fatalf("record = %+v", r)
	}
	if r.LiveSeconds() < 1.5 || r.LiveSeconds() > 10 {
		t.Fatalf("live for %.2f s, want about 2 to 3", r.LiveSeconds())
	}
	if r.FallbackSeconds < 0.6 || r.FallbackSeconds > r.LiveSeconds()+0.5 || r.FallbackActivations != 1 {
		t.Fatalf("fallback %.2f s in %d activation(s)", r.FallbackSeconds, r.FallbackActivations)
	}
	if r.InBytes == 0 || r.OutBytes == 0 || !r.Ended.After(r.Started) || r.LiveAt.Before(r.Started) {
		t.Fatalf("record = %+v", r)
	}
	firstIn := r.InBytes

	// A second session counts only its own data, not a running total.
	f2 := startFeeder(t, h.ch, testOptions(2, 1), h.log)
	defer f2.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 5*time.Second)
	time.Sleep(400 * time.Millisecond)
	if err := h.ch.Stop(); err != nil {
		t.Fatal(err)
	}
	recs = sink.all()
	if len(recs) != 2 {
		t.Fatalf("%d records, want 2", len(recs))
	}
	if recs[1].InBytes >= firstIn || recs[1].FallbackSeconds != 0 || recs[1].FallbackActivations != 0 {
		t.Fatalf("the second session carries the first one's numbers: %+v (first %d in)", recs[1], firstIn)
	}
}

func TestASessionThatEndsByTheOutageLimitSaysSo(t *testing.T) {
	t.Parallel()
	sink := &recordingSink{}
	h := newHarness(t, Config{Usage: sink, MaxFallback: 1500 * time.Millisecond})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	h.onFallbackAfterInputLoss(f)
	h.waitFor("the record", 6*time.Second, func() bool { return len(sink.all()) == 1 })
	if r := sink.all()[0]; !strings.Contains(r.Reason, "outage limit") {
		t.Fatalf("reason = %q", r.Reason)
	}
}
