// Package fakesink is a local stand-in for a Twitch ingest server used in
// tests and local simulations. It records every message and flags violations
// of the constraints documented for Twitch Enhanced Broadcasting / Amazon IVS
// multitrack ingest: fixed track layout, unchanged decoder configuration,
// monotonic timestamps, and a keyframe first on every video track.
//
// It never contacts any external service.
package fakesink

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
)

// Record is one received media message.
type Record struct {
	Type    uint8
	TS      uint32
	Info    media.Info
	Arrival time.Time
	Body    []byte
}

// Session is one publish session (one RTMP connection).
type Session struct {
	mu         sync.Mutex
	Key        string
	Records    []Record
	Violations []string
	Ended      bool

	discard    bool
	Messages   int64 // media messages received (always counted)
	headers    map[media.TrackKey][]byte
	lastTS     map[media.TrackKey]int64
	seenFrame  map[media.TrackKey]bool
	mediaBegan bool
	unwrap     struct {
		init bool
		last uint32
		val  int64
	}
}

func (s *Session) violate(format string, args ...any) {
	if len(s.Violations) < 100 {
		s.Violations = append(s.Violations, fmt.Sprintf(format, args...))
	}
}

func (s *Session) ts64(ts uint32) int64 {
	u := &s.unwrap
	if !u.init {
		u.init, u.last, u.val = true, ts, int64(ts)
		return u.val
	}
	u.val += int64(int32(ts - u.last))
	u.last = ts
	return u.val
}

func (s *Session) observe(m *rtmp.Message, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Messages++
	rec := Record{Type: m.Type, TS: m.Timestamp, Arrival: now, Body: m.Body}
	if m.Type == rtmp.TypeDataAMF0 {
		if !s.discard {
			s.Records = append(s.Records, rec)
		}
		return
	}
	info, err := media.Parse(m.Type, m.Body)
	if err != nil {
		s.violate("malformed message: %v", err)
		return
	}
	rec.Info = info
	if !s.discard {
		s.Records = append(s.Records, rec)
	}
	k := info.TrackKey()
	ts := s.ts64(m.Timestamp)
	switch info.Type {
	case media.TypeSequenceStart:
		if old, ok := s.headers[k]; ok {
			if !bytes.Equal(old, info.Payload) {
				s.violate("track %s: decoder configuration changed mid-session", k)
			}
			return
		}
		if s.mediaBegan {
			s.violate("track %s: added after media started", k)
		}
		s.headers[k] = bytes.Clone(info.Payload)
	case media.TypeSequenceEnd:
		s.violate("track %s: sequence end sent during session", k)
	case media.TypeCodedFrames:
		s.mediaBegan = true
		if _, ok := s.headers[k]; !ok {
			s.violate("track %s: coded frame before sequence header", k)
			return
		}
		if last, ok := s.lastTS[k]; ok {
			if ts < last || (k.Kind == media.KindVideo && ts == last) {
				s.violate("track %s: timestamp regression %d -> %d", k, last, ts)
			}
		}
		s.lastTS[k] = ts
		if k.Kind == media.KindVideo && !s.seenFrame[k] {
			s.seenFrame[k] = true
			if !info.Key {
				s.violate("track %s: first frame is not a keyframe", k)
			}
		}
	}
}

// Snapshot returns a copy of the session's records and violations.
func (s *Session) Snapshot() (records []Record, violations []string, ended bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Record(nil), s.Records...), append([]string(nil), s.Violations...), s.Ended
}

// Sink is a fake ingest server.
type Sink struct {
	ln       net.Listener
	mu       sync.Mutex
	sessions []*Session
	wg       sync.WaitGroup
	// Reject, if set, refuses publishes (simulating auth failure).
	Reject func(key string) bool
	// DiscardRecords keeps only counters and violations, not every message
	// (needed for multi-hour runs). Must be set before the first connection.
	DiscardRecords bool
	conns          map[net.Conn]struct{}
}

// Listen starts a sink on addr (use "127.0.0.1:0" for an ephemeral port).
func Listen(addr string) (*Sink, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	s := &Sink{ln: ln, conns: map[net.Conn]struct{}{}}
	s.wg.Add(1)
	go s.serve()
	return s, nil
}

// URL is the RTMP server URL (without key) for this sink.
func (s *Sink) URL() string { return "rtmp://" + s.ln.Addr().String() + "/app" }

// Addr returns the listening address.
func (s *Sink) Addr() string { return s.ln.Addr().String() }

func (s *Sink) serve() {
	defer s.wg.Done()
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[nc] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go s.handle(nc)
	}
}

func (s *Sink) handle(nc net.Conn) {
	defer s.wg.Done()
	defer func() {
		nc.Close()
		s.mu.Lock()
		delete(s.conns, nc)
		s.mu.Unlock()
	}()
	sc, err := rtmp.Accept(nc, rtmp.ServerOptions{HandshakeTimeout: 10 * time.Second})
	if err != nil {
		return
	}
	req, err := sc.AwaitPublish(context.Background(), func(r rtmp.PublishRequest) error {
		if s.Reject != nil && s.Reject(r.StreamKey) {
			return fmt.Errorf("rejected")
		}
		return nil
	})
	if err != nil {
		return
	}
	sess := &Session{
		discard:   s.DiscardRecords,
		Key:       req.StreamKey,
		headers:   map[media.TrackKey][]byte{},
		lastTS:    map[media.TrackKey]int64{},
		seenFrame: map[media.TrackKey]bool{},
	}
	s.mu.Lock()
	s.sessions = append(s.sessions, sess)
	s.mu.Unlock()
	for {
		m, err := sc.ReadMedia()
		if err != nil {
			sess.mu.Lock()
			sess.Ended = true
			sess.mu.Unlock()
			return
		}
		sess.observe(m, time.Now())
	}
}

// Sessions returns all sessions so far.
func (s *Sink) Sessions() []*Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*Session(nil), s.sessions...)
}

// DropConnections forcibly closes all active connections (simulates an
// ingest-side failure).
func (s *Sink) DropConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		c.Close()
	}
}

// Close stops the sink.
func (s *Sink) Close() {
	s.ln.Close()
	s.DropConnections()
	s.wg.Wait()
}

// MessageCount returns the number of media messages received in this session.
func (s *Session) MessageCount() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Messages
}
