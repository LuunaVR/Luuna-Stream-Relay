// Package ingest accepts RTMP publish connections from encoders (OBS),
// authenticates them with per-channel relay credentials and feeds the
// channel. The relay credential is independent from any Twitch credential.
package ingest

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
)

// Credential binds a relay ingest key hash to a channel.
type Credential struct {
	KeySHA256 [32]byte
	Channel   *relay.Channel
}

// ParseKeyHash decodes a hex SHA-256 digest.
func ParseKeyHash(s string) ([32]byte, error) {
	var out [32]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return out, errors.New("ingest: key hash must be 64 hex characters (SHA-256)")
	}
	copy(out[:], b)
	return out, nil
}

// Options configure the server.
type Options struct {
	MaxConns         int
	HandshakeTimeout time.Duration
	ReadTimeout      time.Duration // per message; detects dead connections
	Logger           *slog.Logger
	// Extra finds the channel of a key that is not in the static credential
	// list (the keys the relay makes and shows on the dashboard). It may be nil.
	Extra func(key string) *relay.Channel
}

// Server is an RTMP ingest server.
type Server struct {
	creds   []Credential
	opts    Options
	sem     chan struct{}
	limiter *failLimiter
	log     *slog.Logger
}

// NewServer creates a server.
func NewServer(creds []Credential, opts Options) *Server {
	if opts.MaxConns <= 0 {
		opts.MaxConns = 16
	}
	if opts.HandshakeTimeout <= 0 {
		opts.HandshakeTimeout = 10 * time.Second
	}
	if opts.ReadTimeout <= 0 {
		opts.ReadTimeout = 30 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Server{
		creds:   creds,
		opts:    opts,
		sem:     make(chan struct{}, opts.MaxConns),
		limiter: newFailLimiter(5, time.Minute),
		log:     opts.Logger,
	}
}

// Lookup returns the channel for a presented relay key (without query), or
// nil. Each entry is compared in constant time.
func (s *Server) Lookup(key string) *relay.Channel {
	return s.lookup(key)
}

// lookup finds the channel for a presented key in constant time per entry.
func (s *Server) lookup(key string) *relay.Channel {
	sum := sha256.Sum256([]byte(key))
	var found *relay.Channel
	for i := range s.creds {
		if subtle.ConstantTimeCompare(sum[:], s.creds[i].KeySHA256[:]) == 1 {
			found = s.creds[i].Channel
		}
	}
	if found == nil && s.opts.Extra != nil {
		found = s.opts.Extra(key)
	}
	return found
}

// Serve accepts connections until ln is closed.
func (s *Server) Serve(ln net.Listener) error {
	for {
		nc, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		select {
		case s.sem <- struct{}{}:
			go func() {
				defer func() { <-s.sem }()
				s.handle(nc)
			}()
		default:
			nc.Close() // connection limit reached
		}
	}
}

func hostOf(a net.Addr) string {
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return host
}

func (s *Server) handle(nc net.Conn) {
	defer nc.Close()
	remote := hostOf(nc.RemoteAddr())
	if s.limiter.blocked(remote) {
		return
	}
	sc, err := rtmp.Accept(nc, rtmp.ServerOptions{HandshakeTimeout: s.opts.HandshakeTimeout})
	if err != nil {
		return
	}
	var ch *relay.Channel
	_, err = sc.AwaitPublish(context.Background(), func(r rtmp.PublishRequest) error {
		key, _ := rtmp.SplitStreamKey(r.StreamKey)
		ch = s.lookup(key)
		if ch == nil {
			s.limiter.fail(remote)
			return errors.New("unknown key")
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, rtmp.ErrRejected) {
			s.log.Warn("ingest publish rejected", "reason", "invalid relay key")
		}
		return
	}
	h, err := ch.AttachIngest(func() { nc.Close() })
	if err != nil {
		s.log.Warn("ingest attach refused", "channel", ch.ID(), "reason", err.Error())
		return
	}
	defer h.Close()
	s.log.Info("ingest connected", "channel", ch.ID())
	for {
		_ = nc.SetReadDeadline(time.Now().Add(s.opts.ReadTimeout))
		m, err := sc.ReadMedia()
		if err != nil {
			reason := "connection closed"
			if errors.Is(err, rtmp.ErrUnpublished) {
				reason = "encoder stopped"
			}
			s.log.Info("ingest disconnected", "channel", ch.ID(), "reason", reason)
			return
		}
		if err := h.Push(m.Type, m.Timestamp, m.Body); err != nil {
			return
		}
	}
}

// failLimiter blocks addresses with repeated authentication failures.
type failLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	fails  map[string][]time.Time
}

func newFailLimiter(max int, window time.Duration) *failLimiter {
	return &failLimiter{max: max, window: window, fails: map[string][]time.Time{}}
}

func (l *failLimiter) prune(addr string, now time.Time) []time.Time {
	f := l.fails[addr]
	i := 0
	for i < len(f) && now.Sub(f[i]) > l.window {
		i++
	}
	f = f[i:]
	if len(f) == 0 {
		delete(l.fails, addr)
	} else {
		l.fails[addr] = f
	}
	return f
}

func (l *failLimiter) blocked(addr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.prune(addr, time.Now())) >= l.max
}

func (l *failLimiter) fail(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	f := l.prune(addr, now)
	if len(l.fails) > 10000 {
		return // bounded memory under address-spraying
	}
	l.fails[addr] = append(f, now)
}
