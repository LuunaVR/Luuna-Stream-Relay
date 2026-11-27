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
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/addrapprove"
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
	// Approvals, when set, makes a connection that knows a channel's key but comes from an
	// address the streamer has not approved wait: it is refused and recorded as a request on the
	// dashboard. Nil lets every connection with the key in.
	Approvals *addrapprove.Store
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
	var shape string      // what a refused publish looked like, with the secret left out
	var refusal string    // why it was refused
	var credential string // the destination's own credential, when the encoder published with one
	_, err = sc.AwaitPublish(context.Background(), func(r rtmp.PublishRequest) error {
		shape = publishShape(r)
		key, _ := rtmp.SplitStreamKey(r.StreamKey)
		ch = s.lookup(key)
		if ch == nil {
			// The key may be in the address OBS was given (rtmps://host/app/<key>), which is
			// how an OBS that negotiated with Twitch itself says whose it is: the stream name is
			// then Twitch's own credential, kept to publish on with.
			if ak := appKey(r.App); ak != "" {
				if ch = s.lookup(ak); ch != nil {
					credential = r.StreamKey
				}
			}
		}
		if ch == nil {
			s.limiter.fail(remote)
			refusal = "invalid relay key"
			return errors.New("unknown key")
		}
		if s.opts.Approvals != nil {
			switch s.opts.Approvals.Check(ch.ID(), remote, r.FlashVer) {
			case addrapprove.Approved:
			case addrapprove.Pending:
				s.limiter.fail(remote) // a flood of requests from one address is cut off
				s.log.Warn("ingest address waiting for approval", "channel", ch.ID())
				refusal = "address not approved"
				ch = nil
				return errors.New("address not approved")
			default:
				refusal = "address not understood"
				ch = nil
				return errors.New("address not understood")
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, rtmp.ErrRejected) {
			s.log.Warn("ingest publish rejected", "reason", refusal, "publish", shape)
		}
		return
	}
	h, err := ch.AttachIngestWith(credential, func() { nc.Close() })
	if err != nil {
		s.log.Warn("ingest attach refused", "channel", ch.ID(), "reason", err.Error())
		return
	}
	clean := false // the encoder ended the stream on purpose (Stop Streaming in OBS)
	defer func() {
		if clean {
			h.CloseClean()
		} else {
			h.Close()
		}
	}()
	s.log.Info("ingest connected", "channel", ch.ID())
	lastMedia := time.Now()
	for {
		_ = nc.SetReadDeadline(time.Now().Add(s.opts.ReadTimeout))
		m, err := sc.ReadMedia()
		if err != nil {
			reason := "connection closed"
			if errors.Is(err, rtmp.ErrUnpublished) {
				reason = "encoder stopped"
				clean = true
			}
			// What the encoder said last, and how long it had been silent: when OBS's Stop
			// does not end the stream, this shows what it did send.
			s.log.Info("ingest disconnected", "channel", ch.ID(), "reason", reason, "error", err.Error(),
				"last_control", strings.Join(sc.LastControl(), ","), "media_silent", time.Since(lastMedia).Round(time.Second).String())
			return
		}
		if m.Type == rtmp.TypeVideo || m.Type == rtmp.TypeAudio {
			lastMedia = time.Now()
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

var twitchKeyShape = regexp.MustCompile(`^(live_\d+_)(.*)$`)

// publishShape describes a publish request for the log without any secret in it: the app and
// the address OBS used, the shape of the publish name (a Twitch key shows its public channel
// number and the length of the secret part, nothing of the secret) and the names and lengths of
// the query values. It is only used when a publish is refused, to see what an encoder sends.
func publishShape(r rtmp.PublishRequest) string {
	name, query, _ := strings.Cut(r.StreamKey, "?")
	var b strings.Builder
	fmt.Fprintf(&b, "app=%q tcUrl=%q name=", firstSegment(r.App), hidePath(r.TcURL))
	if m := twitchKeyShape.FindStringSubmatch(name); m != nil {
		fmt.Fprintf(&b, "%s<%d chars>", m[1], len(m[2]))
	} else {
		fmt.Fprintf(&b, "<%d chars>", len(name))
	}
	if query != "" {
		b.WriteString(" query=")
		for i, kv := range strings.Split(query, "&") {
			k, v, _ := strings.Cut(kv, "=")
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%s(%d)", k, len(v))
		}
	}
	return b.String()
}

// hidePath keeps the scheme, the address and the first part of the path of an rtmp address
// and drops the rest, where a key may be.
func hidePath(u string) string {
	u, _, _ = strings.Cut(u, "?")
	scheme, rest, ok := strings.Cut(u, "://")
	if !ok {
		return firstSegment(u)
	}
	host, path, _ := strings.Cut(rest, "/")
	if path == "" {
		return scheme + "://" + host
	}
	return scheme + "://" + host + "/" + firstSegment(path)
}

// firstSegment is the first part of a path ("app" of "app/<key>").
func firstSegment(p string) string {
	p = strings.TrimPrefix(p, "/")
	p, _, _ = strings.Cut(p, "?")
	p, _, _ = strings.Cut(p, "/")
	return p
}

// appKey is the key in the application name an encoder connected with ("app/<key>" gives
// "<key>"), or "" when there is none.
func appKey(app string) string {
	app = strings.TrimPrefix(app, "/")
	app, _, _ = strings.Cut(app, "?")
	_, rest, ok := strings.Cut(app, "/")
	if !ok {
		return ""
	}
	key, _, _ := strings.Cut(rest, "/")
	return key
}
