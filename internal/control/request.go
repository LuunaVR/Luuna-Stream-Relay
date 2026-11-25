package control

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"sync"
	"time"
)

// decodeJSON reads exactly one JSON object from the request body. It requires
// Content-Type: application/json, rejects unknown fields and trailing data, and
// answers with a problem document on failure (returning false).
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct := r.Header.Get("Content-Type"); ct != "" || r.ContentLength != 0 {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil || mt != "application/json" {
			fail(w, r, http.StatusUnsupportedMediaType, codeUnsupportedMedia, "send the body as application/json")
			return false
		}
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, r, http.StatusRequestEntityTooLarge, codeTooLarge, "the request body is too large")
			return false
		}
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "the body is not valid for this endpoint")
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "the body must be a single JSON object")
		return false
	}
	return true
}

// limiter is a per-key token bucket.
type limiter struct {
	mu    sync.Mutex
	rate  float64 // tokens per second
	burst float64
	now   func() time.Time
	m     map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(perMinute, burst int) *limiter {
	return &limiter{rate: float64(perMinute) / 60, burst: float64(burst), now: time.Now, m: map[string]*bucket{}}
}

func (l *limiter) refill(key string) *bucket {
	now := l.now()
	b := l.m[key]
	if b == nil {
		if len(l.m) > 10000 { // bound memory under address floods
			for k, o := range l.m {
				if now.Sub(o.last) > time.Hour {
					delete(l.m, k)
				}
			}
		}
		b = &bucket{tokens: l.burst, last: now}
		l.m[key] = b
		return b
	}
	b.tokens += now.Sub(b.last).Seconds() * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	return b
}

// allow consumes one token and reports whether one was available.
func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.refill(key)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// available reports whether a token is available without consuming it.
func (l *limiter) available(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.refill(key).tokens >= 1
}

// spend consumes one token (used for failed attempts).
func (l *limiter) spend(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.refill(key); b.tokens >= 1 {
		b.tokens--
	} else {
		b.tokens = 0
	}
}
