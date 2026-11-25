package relay

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/synth"
)

// sentLog remembers the exact body of every frame pushed into the relay so
// sink output can be verified byte-for-byte.
type sentLog struct {
	mu     sync.Mutex
	bodies map[synth.Tag][]byte
}

func newSentLog() *sentLog { return &sentLog{bodies: map[synth.Tag][]byte{}} }

func (l *sentLog) add(m synth.Msg) {
	info, err := media.Parse(m.Type, m.Body)
	if err != nil || info.Type != media.TypeCodedFrames || info.Kind != media.KindVideo {
		return
	}
	if tag, ok := synth.FindTag(info.Payload); ok {
		l.mu.Lock()
		l.bodies[tag] = m.Body
		l.mu.Unlock()
	}
}

func (l *sentLog) get(tag synth.Tag) ([]byte, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.bodies[tag]
	return b, ok
}

// feeder emulates an OBS connection pushing a real-time stream.
type feeder struct {
	h      *IngestHandle
	stop   chan struct{}
	done   chan struct{}
	paused atomic.Bool
}

func startFeeder(t *testing.T, ch *Channel, o synth.Options, log *sentLog) *feeder {
	t.Helper()
	h, err := ch.AttachIngest(nil)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	g, err := synth.New(o, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := &feeder{h: h, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(f.done)
		for _, m := range g.Headers() {
			if h.Push(m.Type, m.TS, m.Body) != nil {
				return
			}
		}
		start := time.Now()
		for {
			due := start.Add(time.Duration(g.FrameTime()) * time.Millisecond)
			select {
			case <-f.stop:
				return
			case <-time.After(time.Until(due)):
			}
			msgs := g.Next()
			if f.paused.Load() {
				continue // frames produced during an outage are lost
			}
			for _, m := range msgs {
				log.add(m)
				if h.Push(m.Type, m.TS, m.Body) != nil {
					return
				}
			}
		}
	}()
	return f
}

// disconnect simulates the OBS connection ending (crash, stop, network loss).
func (f *feeder) disconnect() {
	close(f.stop)
	<-f.done
	f.h.Close()
}

func testOptions(source, config byte) synth.Options {
	o := synth.Defaults()
	o.SourceID = source
	o.ConfigID = config
	o.GOP = 30 // 0.5 s keyframe interval keeps tests fast
	o.FrameBytes = 3000
	return o
}

func makeClip(t *testing.T, o synth.Options, frames int) *Clip {
	t.Helper()
	g, err := synth.New(o, 0)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := media.NewFLVWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range g.Headers() {
		if err := w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body}); err != nil {
			t.Fatal(err)
		}
	}
	// One extra frame: the next IDR, which marks the end of the last whole
	// GOP (clips are trimmed to whole GOPs when loaded).
	for i := 0; i < frames+1; i++ {
		for _, m := range g.Next() {
			if err := w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	clip, err := LoadClipFLV("test", &buf, DefaultClipLimits)
	if err != nil {
		t.Fatal(err)
	}
	return clip
}

type harness struct {
	t    *testing.T
	sink *fakesink.Sink
	ch   *Channel
	log  *sentLog
}

func newHarness(t *testing.T, cfg Config) *harness {
	t.Helper()
	sink, err := fakesink.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Delay == 0 {
		cfg.Delay = 400 * time.Millisecond
		cfg.StallTimeout = 250 * time.Millisecond
		cfg.ReturnStable = 600 * time.Millisecond
	}
	cfg.RequireFallback = true
	ch := NewChannel("test", cfg)
	h := &harness{t: t, sink: sink, ch: ch, log: newSentLog()}
	t.Cleanup(func() {
		ch.Close()
		sink.Close()
	})
	return h
}

func (h *harness) target() publish.Target {
	return publish.Target{ServerURL: h.sink.URL(), Key: "synthetic-test-key", Mode: publish.ModeLocal}
}

func (h *harness) waitFor(what string, timeout time.Duration, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, _ := h.ch.Status()
	h.t.Fatalf("timeout waiting for %s; status=%+v", what, st)
}

func (h *harness) waitSource(src SourceKind, timeout time.Duration) {
	h.t.Helper()
	h.waitFor("source "+string(src), timeout, func() bool {
		st, err := h.ch.Status()
		return err == nil && st.Source == src && st.Output == OutputLive
	})
}

// videoFrames returns the sink's primary-track video frames as (tag, ts).
type frameRec struct {
	tag synth.Tag
	ts  int64
	pts int64
}

func videoFrames(t *testing.T, s *fakesink.Session, log *sentLog, checkBytes bool) []frameRec {
	t.Helper()
	recs, _, _ := s.Snapshot()
	var out []frameRec
	var base int64
	var last uint32
	first := true
	for _, r := range recs {
		if r.Info.Kind != media.KindVideo || r.Info.Type != media.TypeCodedFrames || r.Info.Track != 0 {
			continue
		}
		if first {
			base, last, first = int64(r.TS), r.TS, false
		} else {
			base += int64(int32(r.TS - last))
			last = r.TS
		}
		tag, ok := synth.FindTag(r.Info.Payload)
		if !ok {
			t.Fatalf("frame without tag at ts %d", r.TS)
		}
		if checkBytes && tag.Source < 9 {
			want, ok := log.get(tag)
			if !ok {
				t.Fatalf("sink received frame %+v that was never sent", tag)
			}
			if !bytes.Equal(want, r.Body) {
				t.Fatalf("frame %+v was modified in transit", tag)
			}
		}
		out = append(out, frameRec{tag: tag, ts: base, pts: base + int64(r.Info.CTS)})
	}
	return out
}

func assertNoViolations(t *testing.T, s *fakesink.Session) {
	t.Helper()
	_, v, _ := s.Snapshot()
	if len(v) > 0 {
		t.Fatalf("sink violations: %v", v)
	}
}

// assertContinuous checks presentation continuity: across the whole
// session, consecutive output frames (by PTS) are at most maxGap apart.
func assertContinuous(t *testing.T, frames []frameRec, maxGap int64) {
	t.Helper()
	// Ignore the live tail: a snapshot taken mid-stream can end after a
	// reordered P-frame whose B-frames have not been received yet.
	if len(frames) > 8 {
		cutoff := frames[len(frames)-4].pts
		for _, f := range frames[len(frames)-4:] {
			cutoff = min(cutoff, f.pts)
		}
		var kept []frameRec
		for _, f := range frames {
			if f.pts < cutoff {
				kept = append(kept, f)
			}
		}
		frames = kept
	}
	sorted := append([]frameRec(nil), frames...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].pts < sorted[j-1].pts; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	pts := make([]int64, len(sorted))
	for i, f := range sorted {
		pts[i] = f.pts
	}
	where := func(i int) string {
		return fmt.Sprintf("between %+v and %+v", sorted[i-1].tag, sorted[i].tag)
	}
	if len(pts) < 30 {
		t.Fatalf("too few frames to judge continuity: %d", len(pts))
	}
	var worst int64
	for i := 1; i < len(pts); i++ {
		d := pts[i] - pts[i-1]
		if d <= 0 || d > maxGap {
			t.Fatalf("presentation gap %d ms at output pts %d %s", d, pts[i], where(i))
		}
		if d > worst {
			worst = d
		}
	}
	sources := map[byte]int{}
	for _, f := range frames {
		sources[f.tag.Source]++
	}
	t.Logf("frames=%d span=%dms worst-gap=%dms per-source=%v", len(pts), pts[len(pts)-1]-pts[0], worst, sources)
}

func TestInputDoesNotStartBroadcast(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(800 * time.Millisecond)
	if n := len(h.sink.Sessions()); n != 0 {
		t.Fatalf("input connection must not start an outgoing session; sessions=%d", n)
	}
}

func TestPassthroughFailoverAndReturn(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f1 := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	// Idempotent start.
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(700 * time.Millisecond)

	// OBS crashes: the outgoing session must continue on fallback.
	f1.disconnect()
	h.waitSource(SourceFallback, 3*time.Second)
	time.Sleep(700 * time.Millisecond) // longer than one clip loop

	// OBS restarts: new connection, timestamps restart at zero.
	f2 := startFeeder(t, h.ch, testOptions(2, 1), h.log)
	defer f2.disconnect()
	h.waitSource(SourceIngest, 5*time.Second)
	time.Sleep(600 * time.Millisecond)

	sessions := h.sink.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("expected exactly one outgoing session, got %d", len(sessions))
	}
	s := sessions[0]
	if _, _, ended := s.Snapshot(); ended {
		t.Fatal("outgoing session ended during input outage")
	}
	assertNoViolations(t, s)
	assertAudioContinuous(t, s)
	frames := videoFrames(t, s, h.log, true)
	var order []byte
	for _, fr := range frames {
		if len(order) == 0 || order[len(order)-1] != fr.tag.Source {
			order = append(order, fr.tag.Source)
		}
	}
	if !bytes.Equal(order, []byte{1, 9, 2}) {
		t.Fatalf("unexpected source order %v (want input, fallback, new input)", order)
	}
	// A 60 fps timeline must have no presentation gap beyond one frame (+ms rounding).
	assertContinuous(t, frames, 20)
}

func TestStallFailoverAndReturn(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(500 * time.Millisecond)
	f.paused.Store(true) // connection stays open but no media arrives
	h.waitSource(SourceFallback, 3*time.Second)
	f.paused.Store(false)
	h.waitSource(SourceIngest, 5*time.Second)
	time.Sleep(400 * time.Millisecond)

	s := h.sink.Sessions()[0]
	assertNoViolations(t, s)
	assertAudioContinuous(t, s)
	assertContinuous(t, videoFrames(t, s, h.log, true), 20)
}

func TestShortJitterIsAbsorbed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(400 * time.Millisecond)
	f.paused.Store(true)
	time.Sleep(120 * time.Millisecond) // well below StallTimeout
	f.paused.Store(false)
	time.Sleep(600 * time.Millisecond)

	st, _ := h.ch.Status()
	if st.Stats.FallbackActivations != 0 {
		t.Fatalf("short jitter must not trigger fallback; activations=%d", st.Stats.FallbackActivations)
	}
	assertNoViolations(t, h.sink.Sessions()[0])
}

func TestIncompatibleInputStaysOnFallback(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f1 := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	f1.disconnect()
	h.waitSource(SourceFallback, 3*time.Second)

	// OBS comes back with different encoder settings (different hvcC).
	f2 := startFeeder(t, h.ch, testOptions(3, 2), h.log)
	defer f2.disconnect()
	time.Sleep(1500 * time.Millisecond)
	st, _ := h.ch.Status()
	if st.Source != SourceFallback {
		t.Fatalf("incompatible input must not be spliced in; source=%s", st.Source)
	}
	s := h.sink.Sessions()[0]
	assertNoViolations(t, s)
	for _, fr := range videoFrames(t, s, h.log, false) {
		if fr.tag.Source == 3 {
			t.Fatal("frames from incompatible input reached the output")
		}
	}
}

func TestStopThenReconnectDoesNotRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f1 := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	if err := h.ch.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := h.ch.Stop(); err != nil { // idempotent
		t.Fatal(err)
	}
	h.waitFor("sink session end", 3*time.Second, func() bool {
		_, _, ended := h.sink.Sessions()[0].Snapshot()
		return ended
	})
	f1.disconnect()
	f2 := startFeeder(t, h.ch, testOptions(2, 1), h.log)
	defer f2.disconnect()
	time.Sleep(800 * time.Millisecond)
	if n := len(h.sink.Sessions()); n != 1 {
		t.Fatalf("reconnecting after an explicit stop must not start a broadcast; sessions=%d", n)
	}
	st, _ := h.ch.Status()
	if st.Output != OutputIdle || !st.InputConnected {
		t.Fatalf("unexpected status after stop: %+v", st)
	}
}

func TestStartPreconditions(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.Start(h.target()); !errors.Is(err, ErrNoInput) {
		t.Fatalf("expected ErrNoInput, got %v", err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(200 * time.Millisecond)
	if err := h.ch.Start(h.target()); !errors.Is(err, ErrNoFallback) {
		t.Fatalf("expected ErrNoFallback, got %v", err)
	}
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 2), 60)); err != nil {
		t.Fatal(err)
	}
	if err := h.ch.Start(h.target()); !errors.Is(err, ErrNoFallback) {
		t.Fatalf("incompatible fallback must be rejected, got %v", err)
	}
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	public := publish.Target{ServerURL: "rtmps://ingest.example.invalid/app", Key: "x", Mode: publish.ModePublic}
	if err := h.ch.Start(public); !errors.Is(err, publish.ErrDenied) {
		t.Fatalf("public publishing must be locked, got %v", err)
	}
	if n := len(h.sink.Sessions()); n != 0 {
		t.Fatalf("no session expected, got %d", n)
	}
}

func TestBusyInputRejected(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(200 * time.Millisecond)
	if _, err := h.ch.AttachIngest(nil); !errors.Is(err, ErrIngestBusy) {
		t.Fatalf("expected ErrIngestBusy, got %v", err)
	}
}

func TestBFramesPassthrough(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	o := testOptions(1, 1)
	o.BFrames = true
	o.GOP = 31
	co := testOptions(9, 1)
	co.BFrames = true
	co.GOP = 31
	if err := h.ch.SetClip(makeClip(t, co, 62)); err != nil {
		t.Fatal(err)
	}
	f1 := startFeeder(t, h.ch, o, h.log)
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(500 * time.Millisecond)
	f1.disconnect()
	h.waitSource(SourceFallback, 3*time.Second)
	time.Sleep(500 * time.Millisecond)
	o2 := o
	o2.SourceID = 2
	f2 := startFeeder(t, h.ch, o2, h.log)
	defer f2.disconnect()
	h.waitSource(SourceIngest, 5*time.Second)
	time.Sleep(400 * time.Millisecond)

	s := h.sink.Sessions()[0]
	assertNoViolations(t, s)
	assertContinuous(t, videoFrames(t, s, h.log, true), 20)
}

func TestOutgoingReconnect(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	h.sink.DropConnections() // destination failure
	h.waitFor("second outgoing session", 5*time.Second, func() bool { return len(h.sink.Sessions()) == 2 })
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(300 * time.Millisecond)
	s := h.sink.Sessions()[1]
	assertNoViolations(t, s)
	if len(videoFrames(t, s, h.log, true)) == 0 {
		t.Fatal("no media after outgoing reconnect")
	}
}

// TestReturnWithProductionTimings is a regression test for a livelock found
// in the first end-to-end smoke run: with a keyframe interval equal to the
// delay budget (2 s / 2 s, OBS Enhanced Broadcasting defaults), the relay
// kept waiting for ever-newer keyframes and never returned from fallback.
func TestReturnWithProductionTimings(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: uses production timings")
	}
	t.Parallel()
	h := newHarness(t, Config{Delay: 2 * time.Second, StallTimeout: 1500 * time.Millisecond, ReturnStable: 3 * time.Second})
	co := testOptions(9, 1)
	co.GOP = 120
	if err := h.ch.SetClip(makeClip(t, co, 240)); err != nil {
		t.Fatal(err)
	}
	o := testOptions(1, 1)
	o.GOP = 120
	f1 := startFeeder(t, h.ch, o, h.log)
	time.Sleep(500 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 6*time.Second)
	time.Sleep(2 * time.Second)
	f1.disconnect()
	h.waitSource(SourceFallback, 6*time.Second)
	o.SourceID = 2
	f2 := startFeeder(t, h.ch, o, h.log)
	defer f2.disconnect()
	// ReturnStable (3 s) + at most one keyframe interval (2 s) + Delay (2 s).
	h.waitSource(SourceIngest, 8*time.Second)
	time.Sleep(time.Second)
	s := h.sink.Sessions()[0]
	assertNoViolations(t, s)
	assertContinuous(t, videoFrames(t, s, h.log, true), 20)
}

// TestPrivateTestSessionAlwaysCarriesTestFlag proves, at the receiving ingest
// server, that a private-test session publishes with bandwidthtest=true
// whatever key it was started with, and that existing query items survive.
func TestPrivateTestSessionAlwaysCarriesTestFlag(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"synthetic-key", "synthetic-key?clientConfigId=abc", "synthetic-key?bandwidthtest=false&clientConfigId=abc"} {
		h := newHarness(t, Config{Policy: publish.Policy{AllowPrivateTest: true}})
		if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
			t.Fatal(err)
		}
		f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
		time.Sleep(300 * time.Millisecond)
		err := h.ch.Start(publish.Target{ServerURL: h.sink.URL(), Key: key, Mode: publish.ModePrivateTest})
		if err != nil {
			t.Fatal(err)
		}
		h.waitSource(SourceIngest, 3*time.Second)
		sessions := h.sink.Sessions()
		if len(sessions) != 1 {
			t.Fatalf("expected 1 session, got %d", len(sessions))
		}
		_, raw, _ := strings.Cut(sessions[0].Key, "?")
		q, err := url.ParseQuery(raw)
		if err != nil || q.Get("bandwidthtest") != "true" || len(q["bandwidthtest"]) != 1 {
			t.Fatalf("key %q: sink saw query %q, want bandwidthtest=true exactly once", key, raw)
		}
		if strings.Contains(key, "clientConfigId") && q.Get("clientConfigId") != "abc" {
			t.Fatal("clientConfigId must be preserved")
		}
		f.disconnect()
	}
}

// Public mode must be refused by a channel whose policy only allows private
// tests, and nothing may reach the sink.
func TestPublicModeRefusedWithPrivateTestPolicy(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{Policy: publish.Policy{AllowPrivateTest: true}})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	err := h.ch.Start(publish.Target{ServerURL: h.sink.URL(), Key: "synthetic-key", Mode: publish.ModePublic})
	if !errors.Is(err, publish.ErrDenied) {
		t.Fatalf("public start must be denied, got %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(h.sink.Sessions()); n != 0 {
		t.Fatalf("a denied start must not connect anywhere; sessions=%d", n)
	}
}

// If the destination drops the connection mid-session, the relay reconnects.
// The reconnection must carry the private-test flag exactly like the first
// connection, or a dropped connection could silently become a normal one.
func TestPrivateTestReconnectKeepsTestFlag(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{Policy: publish.Policy{AllowPrivateTest: true}})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(publish.Target{ServerURL: h.sink.URL(), Key: "synthetic-key?clientConfigId=abc", Mode: publish.ModePrivateTest}); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	h.sink.DropConnections()
	h.waitFor("reconnected session", 6*time.Second, func() bool { return len(h.sink.Sessions()) == 2 })
	for i, s := range h.sink.Sessions() {
		_, raw, _ := strings.Cut(s.Key, "?")
		q, err := url.ParseQuery(raw)
		if err != nil || q.Get("bandwidthtest") != "true" || len(q["bandwidthtest"]) != 1 || q.Get("clientConfigId") != "abc" {
			t.Fatalf("connection %d: publish name query %q lacks the test flag or clientConfigId", i+1, raw)
		}
	}
}

// assertAudioContinuous checks every audio track of a sink session for gaps
// and overlaps: consecutive AAC frames (1024 samples at 48 kHz = 21.33 ms) must
// be spaced 19-24 ms apart in the output timestamps. A larger step is a hole
// in the audio (an audible dropout); a smaller one is an overlap.
func assertAudioContinuous(t *testing.T, s *fakesink.Session) {
	t.Helper()
	recs, _, _ := s.Snapshot()
	last := map[media.TrackKey]uint32{}
	count := map[media.TrackKey]int{}
	for _, r := range recs {
		if r.Info.Kind != media.KindAudio || r.Info.Type != media.TypeCodedFrames {
			continue
		}
		k := r.Info.TrackKey()
		if l, ok := last[k]; ok {
			if d := int64(r.TS) - int64(l); d < 19 || d > 24 {
				t.Fatalf("audio track %s: timestamp step of %d ms at %d ms (a gap or overlap)", k, d, r.TS)
			}
		}
		last[k] = r.TS
		count[k]++
	}
	if len(count) != 2 {
		t.Fatalf("expected two audio tracks (live and VOD), saw %d", len(count))
	}
}
