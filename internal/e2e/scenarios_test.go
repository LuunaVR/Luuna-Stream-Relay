package e2e

import (
	"runtime"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

func onlySession(t *testing.T, r *rig) *fakesink.Session {
	t.Helper()
	s := r.sink.Sessions()
	if len(s) != 1 {
		t.Fatalf("expected one continuous outgoing session, got %d", len(s))
	}
	return s[0]
}

func noViolations(t *testing.T, s *fakesink.Session) {
	t.Helper()
	if _, v, _ := s.Snapshot(); len(v) > 0 {
		t.Fatalf("fake Twitch reported violations: %v", v)
	}
}

// inputLatencies returns the end-to-end latency of every synthetic-OBS frame
// that reached the sink after `since`.
func inputLatencies(r *rig, s *fakesink.Session, source byte, since time.Time) []time.Duration {
	var out []time.Duration
	for _, f := range r.frames(s) {
		if f.source == source && f.at.After(since) {
			out = append(out, f.latency)
		}
	}
	return out
}

// A little delay variation must be absorbed by the buffer: no switch to the
// fallback, no change in what Twitch sees.
func TestSmallJitterDoesNotTriggerFallback(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.inLink.Set(40*time.Millisecond, 120*time.Millisecond, 0)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	begin := time.Now()
	time.Sleep(12 * time.Second)

	st, _ := r.ch.Status()
	if st.Stats.FallbackActivations != 0 {
		t.Fatalf("jitter triggered the fallback %d time(s)", st.Stats.FallbackActivations)
	}
	s := onlySession(t, r)
	noViolations(t, s)
	lat := inputLatencies(r, s, 1, begin)
	p95 := percentile(lat, 0.95)
	t.Logf("frames=%d latency p50=%v p95=%v max=%v", len(lat), percentile(lat, 0.5), p95, percentile(lat, 1))
	if p95 > testConfig.Delay+400*time.Millisecond {
		t.Fatalf("latency p95 %v exceeds the delay budget %v by too much", p95, testConfig.Delay)
	}
}

// Three freezes shorter than the stall threshold are ordinary congestion.
func TestShortFreezesDoNotTriggerFallback(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	for i := 0; i < 3; i++ {
		time.Sleep(2 * time.Second)
		r.inLink.Freeze(true)
		time.Sleep(200 * time.Millisecond)
		r.inLink.Freeze(false)
	}
	time.Sleep(2 * time.Second)
	st, _ := r.ch.Status()
	if st.Stats.FallbackActivations != 0 {
		t.Fatalf("a 200 ms freeze triggered the fallback")
	}
	noViolations(t, onlySession(t, r))
}

// recoverAndCheck runs after the input trouble has ended: the relay must be
// back on the live input, with bounded delay and no stale video.
func recoverAndCheck(t *testing.T, r *rig, s *fakesink.Session, troubleEnd time.Time) {
	t.Helper()
	st := r.waitFor("return to the live input", 20*time.Second, func(s relay.Status) bool { return s.Source == relay.SourceIngest })
	returned := time.Now()
	time.Sleep(6 * time.Second) // steady state after recovery
	st, _ = r.ch.Status()
	if st.Stats.FallbackActivations < 1 {
		t.Fatal("the relay never switched to the fallback during the trouble")
	}
	if eventsContain(st, "source: input") < 2 {
		t.Fatalf("the relay did not return to the input; events=%v", st.Events)
	}
	noViolations(t, s)
	// After recovery, delay must be back to the budget (stale backlog discarded).
	settled := inputLatencies(r, s, 1, returned.Add(2*time.Second))
	if len(settled) == 0 {
		t.Fatal("no live frames after recovery")
	}
	worst := percentile(settled, 1)
	t.Logf("after recovery: frames=%d latency p50=%v max=%v", len(settled), percentile(settled, 0.5), worst)
	if worst > testConfig.Delay+900*time.Millisecond {
		t.Fatalf("latency after recovery is %v (budget %v): stale video is being replayed or delay was not recovered", worst, testConfig.Delay)
	}
	// No stale frame may ever be shown as live: nothing older than the stall
	// plus the budget, measured over the whole session.
	all := inputLatencies(r, s, 1, time.Time{})
	if m := percentile(all, 1); m > 2*time.Second {
		t.Fatalf("a live frame was delivered %v after it was produced (stale)", m)
	}
}

// The link freezes for a few seconds, then releases everything at once: the
// backlog of old video must be discarded, not replayed.
func TestFreezeThenBurstRecovers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	time.Sleep(5 * time.Second)
	r.inLink.Freeze(true)
	time.Sleep(4 * time.Second)
	r.inLink.Freeze(false)
	recoverAndCheck(t, r, onlySession(t, r), time.Now())
}

// The link slows to a fraction of the stream's bitrate: video keeps trickling
// in but falls further behind. That must be treated as an outage too.
func TestSlowLinkSwitchesToFallbackAndRecovers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	time.Sleep(4 * time.Second)
	r.inLink.Set(0, 0, 60_000) // roughly 30% of the stream's bytes per second
	time.Sleep(10 * time.Second)
	r.inLink.Set(0, 0, 0)
	recoverAndCheck(t, r, onlySession(t, r), time.Now())
}

// destinationStall freezes the relay's connection to Twitch for `freeze`, at
// real-world volume (about 9 Mbps) and with the production backlog limit, so the
// stall is far larger than any operating-system socket buffer.
func destinationStall(t *testing.T, freeze time.Duration, wantSessions int) {
	t.Helper()
	cfg := testConfig
	cfg.MaxOutputQueueBytes = 6 << 20
	r := newRigWith(t, cfg, 20000)
	p := r.startProducer(1)
	defer p.halt()
	r.startOutput()
	time.Sleep(3 * time.Second)

	var before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r.outLink.Freeze(true)
	var maxBytes, maxMsgs int64
	for end := time.Now().Add(freeze); time.Now().Before(end); {
		time.Sleep(100 * time.Millisecond)
		if st, err := r.ch.Status(); err == nil {
			maxBytes = max(maxBytes, st.QueuedBytes)
			maxMsgs = max(maxMsgs, st.QueuedMessages)
		}
	}
	r.outLink.Freeze(false)
	released := time.Now()
	time.Sleep(9 * time.Second)

	var after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&after)
	st, _ := r.ch.Status()
	t.Logf("freeze %v: max queued %d KiB / %d messages; flushes=%d; heap before=%d KiB after=%d KiB",
		freeze, maxBytes>>10, maxMsgs, st.Stats.OutputFlushes, before.HeapAlloc>>10, after.HeapAlloc>>10)
	limit := int64(cfg.MaxOutputQueueBytes)
	if maxBytes > limit+200<<10 {
		t.Fatalf("output backlog reached %d KiB, limit %d KiB", maxBytes>>10, limit>>10)
	}
	if grew := int64(after.HeapAlloc) - int64(before.HeapAlloc); grew > 64<<20 {
		t.Fatalf("heap grew by %d MiB during a destination stall", grew>>20)
	}
	sessions := r.sink.Sessions()
	if len(sessions) != wantSessions {
		t.Fatalf("expected %d outgoing connection(s) to Twitch, got %d", wantSessions, len(sessions))
	}
	if wantSessions == 1 && st.Stats.OutputFlushes < 1 {
		t.Fatal("the stall never triggered the backlog flush")
	}
	for i, s := range sessions {
		noViolations(t, s)
		_ = i
	}
	last := sessions[len(sessions)-1]
	lat := inputLatencies(r, last, 1, released.Add(4*time.Second))
	if len(lat) == 0 {
		t.Fatal("no frames reached the destination after the stall")
	}
	worst := percentile(lat, 1)
	t.Logf("latency after the stall: p50=%v max=%v", percentile(lat, 0.5), worst)
	if worst > testConfig.Delay+1500*time.Millisecond {
		t.Fatalf("stream stayed %v behind live after a destination stall (budget %v)", worst, testConfig.Delay)
	}
}

// A destination stall shorter than the write timeout keeps one connection: the
// backlog stays bounded and the stale part is discarded, not replayed late.
func TestDestinationStallStaysBounded(t *testing.T) {
	t.Parallel()
	destinationStall(t, 8*time.Second, 1)
}

// A stall longer than the write timeout (10 s) drops the connection; the relay
// reconnects with the same configuration and resumes at the live edge.
func TestLongDestinationStallReconnects(t *testing.T) {
	t.Parallel()
	destinationStall(t, 14*time.Second, 2)
}
