// Package e2e runs the real relay (ingest server, channel engine, outgoing
// publisher) through the netsim bad-network simulator, with a synthetic OBS in
// front and a fake Twitch ingest behind. Everything is loopback; nothing here
// can reach a real service.
package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/ingest"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/netsim"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/synth"
)

// Synthetic; assembled at runtime so no key-like literal sits in the source.
var relayKey = strings.Join([]string{"synthetic", "e2e", "relay", "key"}, "-")

// Timing used by the scenarios: short enough to run quickly, same ratios as
// the production defaults (stall threshold below the delay budget).
var testConfig = relay.Config{
	Delay:           600 * time.Millisecond,
	StallTimeout:    400 * time.Millisecond,
	ReturnStable:    800 * time.Millisecond,
	RequireFallback: true,
}

type rig struct {
	t       *testing.T
	sink    *fakesink.Sink
	outLink *netsim.Link // relay -> fake Twitch
	inLink  *netsim.Link // synthetic OBS -> relay
	ch      *relay.Channel

	frameBytes int // size of each synthetic video frame (3000 B = 190 KB/s)

	mu sync.Mutex
	t0 map[byte]time.Time // production start per source tag
}

func newRig(t *testing.T) *rig { return newRigWith(t, testConfig, 3000) }

// newRigWith builds a rig with its own relay configuration and video frame size
// (20000 B per frame at 60 fps is about the real 9 Mbps).
func newRigWith(t *testing.T, cfg relay.Config, frameBytes int) *rig {
	t.Helper()
	sink, err := fakesink.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	outLink, err := netsim.Listen(sink.Addr())
	if err != nil {
		t.Fatal(err)
	}
	ch := relay.NewChannel("e2e", cfg)
	srv := ingest.NewServer([]ingest.Credential{{KeySHA256: sha256.Sum256([]byte(relayKey)), Channel: ch}},
		ingest.Options{Logger: slog.New(slog.DiscardHandler), ReadTimeout: 30 * time.Second})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	inLink, err := netsim.Listen(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, sink: sink, outLink: outLink, inLink: inLink, ch: ch, frameBytes: frameBytes, t0: map[byte]time.Time{}}
	t.Cleanup(func() {
		ch.Close()
		inLink.Close()
		ln.Close()
		outLink.Close()
		sink.Close()
	})
	if err := ch.SetClip(makeClip(t)); err != nil {
		t.Fatal(err)
	}
	return r
}

func makeClip(t *testing.T) *relay.Clip {
	t.Helper()
	o := synthOptions(9)
	g, _ := synth.New(o, 0)
	var buf bytes.Buffer
	w, _ := media.NewFLVWriter(&buf)
	for _, m := range g.Headers() {
		_ = w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body})
	}
	for i := 0; i < 61*5+1; i++ { // five whole one-second GOPs plus the closing IDR
		for _, m := range g.Next() {
			_ = w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body})
		}
	}
	_ = w.Flush()
	clip, err := relay.LoadClipFLV("clip", &buf, relay.DefaultClipLimits)
	if err != nil {
		t.Fatal(err)
	}
	return clip
}

func synthOptions(source byte) synth.Options {
	o := synth.Defaults()
	o.SourceID = source
	o.ConfigID = 1
	o.GOP = 60 // keyframe every second
	o.FrameBytes = 3000
	return o
}

func (r *rig) target() publish.Target {
	return publish.Target{ServerURL: "rtmp://" + r.outLink.Addr() + "/app", Key: "synthetic-sink-key", Mode: publish.ModeLocal}
}

// producer is a synthetic OBS: it publishes through the (possibly impaired)
// input link in real time. When the link applies backpressure it keeps its
// schedule once released, so a frozen link ends in a burst of old frames, like
// TCP after a stall.
type producer struct {
	stop chan struct{}
	done chan struct{}
	conn *rtmp.ClientConn
	// drop is the share (percent) of video frames the synthetic OBS sheds on
	// the way, the way real OBS does on a bad connection. Audio is kept.
	drop atomic.Int32
}

// shed reports whether frame number n is one of the pct percent that are
// dropped (spread evenly, the same every run).
func shed(pct int32, n uint64) bool { return int32((n*37)%100) < pct }

func (r *rig) startProducer(source byte) *producer {
	r.t.Helper()
	cc, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{
		ServerURL: "rtmp://" + r.inLink.Addr() + "/app", StreamKey: relayKey, Timeout: 5 * time.Second,
	})
	if err != nil {
		r.t.Fatalf("producer connect: %v", err)
	}
	o := synthOptions(source)
	o.FrameBytes = r.frameBytes
	g, _ := synth.New(o, 0)
	p := &producer{stop: make(chan struct{}), done: make(chan struct{}), conn: cc}
	start := time.Now()
	r.mu.Lock()
	r.t0[source] = start
	r.mu.Unlock()
	go func() {
		defer close(p.done)
		for _, m := range g.Headers() {
			if cc.WriteMedia(m.Type, m.TS, m.Body) != nil {
				return
			}
		}
		var frame uint64
		for {
			due := start.Add(time.Duration(g.FrameTime()) * time.Millisecond)
			if d := time.Until(due); d > 0 {
				select {
				case <-p.stop:
					return
				case <-time.After(d):
				}
			} else {
				select {
				case <-p.stop:
					return
				default:
				}
			}
			frame++
			dropping := shed(p.drop.Load(), frame)
			for _, m := range g.Next() {
				if m.Type == rtmp.TypeVideo && dropping {
					continue
				}
				if cc.WriteMedia(m.Type, m.TS, m.Body) != nil {
					return
				}
			}
		}
	}()
	return p
}

// halt stops the producer. Closing the connection makes a blocked write return.
func (p *producer) halt() {
	close(p.stop)
	p.conn.Close()
	<-p.done
}

func (r *rig) waitFor(what string, timeout time.Duration, cond func(relay.Status) bool) relay.Status {
	r.t.Helper()
	deadline := time.Now().Add(timeout)
	var st relay.Status
	for time.Now().Before(deadline) {
		st, _ = r.ch.Status()
		if cond(st) {
			return st
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("timeout waiting for %s; status=%+v", what, st)
	return st
}

// startOutput waits for the input to be usable, then starts the outgoing session.
func (r *rig) startOutput() {
	r.t.Helper()
	r.waitFor("input ready", 5*time.Second, func(s relay.Status) bool { return s.InputConnected && len(s.Tracks) == 3 })
	time.Sleep(300 * time.Millisecond)
	if err := r.ch.Start(r.target()); err != nil {
		r.t.Fatalf("start: %v", err)
	}
	r.waitFor("input source live", 6*time.Second, func(s relay.Status) bool { return s.Output == relay.OutputLive && s.Source == relay.SourceIngest })
}

// ---- measurements --------------------------------------------------------

type frameRec struct {
	source  byte
	idx     int
	at      time.Time
	latency time.Duration // delivery time minus the frame's nominal production time
	ts      uint32
}

// frames returns the primary-video frames received by the sink, with the
// end-to-end latency of those produced by a synthetic OBS (not the fallback).
func (r *rig) frames(s *fakesink.Session) []frameRec {
	recs, _, _ := s.Snapshot()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []frameRec
	for _, rec := range recs {
		if rec.Info.Kind != media.KindVideo || rec.Info.Type != media.TypeCodedFrames || rec.Info.Track != 0 {
			continue
		}
		tag, ok := synth.FindTag(rec.Info.Payload)
		if !ok {
			continue
		}
		fr := frameRec{source: tag.Source, idx: int(tag.Index), at: rec.Arrival, ts: rec.TS}
		if t0, ok := r.t0[tag.Source]; ok {
			nominal := t0.Add(time.Duration(float64(tag.Index)*1000/60) * time.Millisecond)
			fr.latency = rec.Arrival.Sub(nominal)
		}
		out = append(out, fr)
	}
	return out
}

func percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return s[int(float64(len(s)-1)*p)]
}

func eventsContain(st relay.Status, substr string) int {
	n := 0
	for _, e := range st.Events {
		if bytes.Contains([]byte(e.Message), []byte(substr)) {
			n++
		}
	}
	return n
}
