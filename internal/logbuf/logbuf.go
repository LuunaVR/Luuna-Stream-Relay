// Package logbuf keeps the most recent log lines in memory so an admin can read
// them in the dashboard. It is a slog handler that sits next to the normal one.
// Anything that looks like a credential is hidden before it is stored: the relay
// is not meant to log secrets, and this is a second line of defence.
package logbuf

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Entry is one stored log line.
type Entry struct {
	Time    time.Time         `json:"time"`
	Level   string            `json:"level"`
	Message string            `json:"message"`
	Attrs   map[string]string `json:"attrs,omitempty"`
}

// Filter selects entries. The zero value selects everything (up to Limit).
type Filter struct {
	MinLevel slog.Level
	Channel  string // entries whose "channel" attribute equals this; "" for all
	Query    string // case-insensitive text in the message or any attribute
	Limit    int    // at most this many (default 200)
}

// Buffer is a fixed-size ring of entries.
type Buffer struct {
	mu   sync.Mutex
	ring []Entry
	next int
	n    int
}

// New returns a buffer that keeps the newest max entries.
func New(max int) *Buffer {
	if max < 1 {
		max = 1
	}
	return &Buffer{ring: make([]Entry, max)}
}

func (b *Buffer) add(e Entry) {
	b.mu.Lock()
	b.ring[b.next] = e
	b.next = (b.next + 1) % len(b.ring)
	if b.n < len(b.ring) {
		b.n++
	}
	b.mu.Unlock()
}

var levelOrder = map[string]slog.Level{"DEBUG": slog.LevelDebug, "INFO": slog.LevelInfo, "WARN": slog.LevelWarn, "ERROR": slog.LevelError}

// Entries returns the entries that match, newest first.
func (b *Buffer) Entries(f Filter) []Entry {
	if f.Limit <= 0 {
		f.Limit = 200
	}
	q := strings.ToLower(f.Query)
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []Entry
	for i := 0; i < b.n && len(out) < f.Limit; i++ {
		e := b.ring[(b.next-1-i+len(b.ring))%len(b.ring)]
		if levelOrder[e.Level] < f.MinLevel {
			continue
		}
		if f.Channel != "" && e.Attrs["channel"] != f.Channel {
			continue
		}
		if q != "" && !matches(e, q) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func matches(e Entry, q string) bool {
	if strings.Contains(strings.ToLower(e.Message), q) {
		return true
	}
	for k, v := range e.Attrs {
		if strings.Contains(strings.ToLower(k), q) || strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

var secretKey = regexp.MustCompile(`(?i)(token|secret|password|passwd|authorization|cookie|key|credential)`)

// Handler returns a slog handler that stores what it is given (at or above
// level) in the buffer.
func (b *Buffer) Handler(level slog.Level) slog.Handler { return &handler{b: b, level: level} }

type handler struct {
	b      *Buffer
	level  slog.Level
	prefix string // group names so far, "a.b."
	attrs  map[string]string
}

func (h *handler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level }

func (h *handler) Handle(_ context.Context, r slog.Record) error {
	e := Entry{Time: r.Time, Level: r.Level.String(), Message: r.Message}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if len(h.attrs) > 0 || r.NumAttrs() > 0 {
		e.Attrs = map[string]string{}
		for k, v := range h.attrs {
			e.Attrs[k] = v
		}
		r.Attrs(func(a slog.Attr) bool {
			h.put(e.Attrs, h.prefix, a)
			return true
		})
	}
	h.b.add(e)
	return nil
}

func (h *handler) put(m map[string]string, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Value.Kind() == slog.KindGroup {
		for _, g := range a.Value.Group() {
			h.put(m, prefix+a.Key+".", g)
		}
		return
	}
	key := prefix + a.Key
	if secretKey.MatchString(key) {
		m[key] = "[hidden]"
		return
	}
	m[key] = fmt.Sprint(a.Value.Any())
}

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	n := *h
	n.attrs = map[string]string{}
	for k, v := range h.attrs {
		n.attrs[k] = v
	}
	for _, a := range as {
		h.put(n.attrs, h.prefix, a)
	}
	return &n
}

func (h *handler) WithGroup(name string) slog.Handler {
	n := *h
	n.prefix = h.prefix + name + "."
	return &n
}

// Tee sends every record to all the handlers.
func Tee(hs ...slog.Handler) slog.Handler { return tee(hs) }

type tee []slog.Handler

func (t tee) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range t {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (t tee) Handle(ctx context.Context, r slog.Record) error {
	var first error
	for _, h := range t {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r.Clone()); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

func (t tee) WithAttrs(as []slog.Attr) slog.Handler {
	out := make(tee, len(t))
	for i, h := range t {
		out[i] = h.WithAttrs(as)
	}
	return out
}

func (t tee) WithGroup(name string) slog.Handler {
	out := make(tee, len(t))
	for i, h := range t {
		out[i] = h.WithGroup(name)
	}
	return out
}
