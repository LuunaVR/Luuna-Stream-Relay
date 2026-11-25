package twitchauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"
)

// Session is a signed-in browser. The relay hands out a random token; only its
// SHA-256 is kept, so the sessions file is not a list of usable credentials.
type Session struct {
	UserID  string
	Login   string
	Expires time.Time
}

type sessionRecord struct {
	Hash    string    `json:"hash"`
	UserID  string    `json:"user_id"`
	Login   string    `json:"login"`
	Expires time.Time `json:"expires"`
}

const maxSessionsPerUser = 10

// Sessions is the set of valid login sessions, optionally persisted.
type Sessions struct {
	mu   sync.Mutex
	path string // empty: memory only
	ttl  time.Duration
	now  func() time.Time
	byH  map[string]sessionRecord
}

// NewSessions loads sessions from path (created if missing). An empty path
// keeps them in memory only.
func NewSessions(path string, ttl time.Duration) (*Sessions, error) {
	s := &Sessions{path: path, ttl: ttl, now: time.Now, byH: map[string]sessionRecord{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, errors.New("twitch: cannot read the sessions file")
	}
	var recs []sessionRecord
	if err := json.Unmarshal(b, &recs); err != nil {
		// A damaged sessions file only signs everyone out.
		return s, nil
	}
	for _, r := range recs {
		if r.Expires.After(s.now()) && validUserID(r.UserID) {
			s.byH[r.Hash] = r
		}
	}
	return s, nil
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// Create makes a new session and returns its token (shown once).
func (s *Sessions) Create(userID, login string) (string, error) {
	tok, err := randomToken()
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	// Keep the newest sessions per user.
	for {
		var oldestH string
		var oldest time.Time
		n := 0
		for h, r := range s.byH {
			if r.UserID != userID {
				continue
			}
			n++
			if oldestH == "" || r.Expires.Before(oldest) {
				oldestH, oldest = h, r.Expires
			}
		}
		if n < maxSessionsPerUser {
			break
		}
		delete(s.byH, oldestH)
	}
	h := hashToken(tok)
	s.byH[h] = sessionRecord{Hash: h, UserID: userID, Login: login, Expires: s.now().Add(s.ttl)}
	return tok, s.saveLocked()
}

// Lookup returns the session for a token.
func (s *Sessions) Lookup(tok string) (Session, bool) {
	if tok == "" {
		return Session{}, false
	}
	h := hashToken(tok)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.byH[h]
	if !ok || subtle.ConstantTimeCompare([]byte(r.Hash), []byte(h)) != 1 {
		return Session{}, false
	}
	if !r.Expires.After(s.now()) {
		delete(s.byH, h)
		_ = s.saveLocked()
		return Session{}, false
	}
	return Session{UserID: r.UserID, Login: r.Login, Expires: r.Expires}, true
}

// Count reports how many valid sessions a user has.
func (s *Sessions) Count(userID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.byH {
		if r.UserID == userID && r.Expires.After(s.now()) {
			n++
		}
	}
	return n
}

// Delete ends one session.
func (s *Sessions) Delete(tok string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byH, hashToken(tok))
	_ = s.saveLocked()
}

// DeleteUser ends every session of a user.
func (s *Sessions) DeleteUser(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for h, r := range s.byH {
		if r.UserID == userID {
			delete(s.byH, h)
		}
	}
	_ = s.saveLocked()
}

func (s *Sessions) pruneLocked() {
	for h, r := range s.byH {
		if !r.Expires.After(s.now()) {
			delete(s.byH, h)
		}
	}
}

func (s *Sessions) saveLocked() error {
	if s.path == "" {
		return nil
	}
	recs := make([]sessionRecord, 0, len(s.byH))
	for _, r := range s.byH {
		recs = append(recs, r)
	}
	b, err := json.Marshal(recs)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, b)
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
