// Package relaykeys holds each channel's relay key: the key OBS uses to connect
// to the relay (typed where OBS asks for the stream key). The relay makes it, the
// streamer sees it on the dashboard, and it can be reset. Only a hash is used to
// check a key; an encrypted copy is kept so the dashboard can show it again.
package relaykeys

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

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/secretbox"
)

type entry struct {
	Channel   string    `json:"channel"`
	Hash      string    `json:"hash"`
	Sealed    string    `json:"sealed,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Store is the set of relay keys, optionally persisted.
type Store struct {
	mu   sync.Mutex
	path string
	key  []byte
	list []*entry
	now  func() time.Time
}

// New loads the keys from path (created when first saved); an empty path keeps
// them in memory only, so they change when the relay restarts.
func New(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, errors.New("relaykeys: cannot read the keys file")
	}
	if err := json.Unmarshal(b, &s.list); err != nil {
		return nil, errors.New("relaykeys: the keys file is damaged")
	}
	return s, nil
}

// SetSecret sets the secret the stored copies are encrypted with (the relay
// uses the operator token). Changing it makes old copies unreadable.
func (s *Store) SetSecret(secret string) {
	s.mu.Lock()
	s.key = secretbox.DeriveKey("lsr-relay-key-v1", secret)
	s.mu.Unlock()
}

func hash(k string) string {
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:])
}

func (s *Store) find(channel string) *entry {
	for _, e := range s.list {
		if e.Channel == channel {
			return e
		}
	}
	return nil
}

// Info describes a channel's key.
type Info struct {
	Exists    bool
	Key       string // empty when the stored copy cannot be read
	CreatedAt time.Time
}

// Get returns the channel's key, making one the first time.
func (s *Store) Get(channel string) (Info, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.find(channel); e != nil {
		k, _ := secretbox.Open(s.key, e.Sealed)
		return Info{Exists: true, Key: k, CreatedAt: e.CreatedAt}, nil
	}
	return s.makeLocked(channel)
}

// Reset makes a new key for the channel; the old one stops working at once.
func (s *Store) Reset(channel string) (Info, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.makeLocked(channel)
}

func (s *Store) makeLocked(channel string) (Info, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Info{}, err
	}
	k := "lsk_" + base64.RawURLEncoding.EncodeToString(raw)
	sealed := ""
	if s.key != nil {
		sealed, _ = secretbox.Seal(s.key, k)
	}
	e := &entry{Channel: channel, Hash: hash(k), Sealed: sealed, CreatedAt: s.now().UTC()}
	kept := s.list[:0]
	for _, o := range s.list {
		if o.Channel != channel {
			kept = append(kept, o)
		}
	}
	s.list = append(kept, e)
	return Info{Exists: true, Key: k, CreatedAt: e.CreatedAt}, s.saveLocked()
}

// Lookup finds the channel a presented key belongs to. Every entry is compared
// in constant time.
func (s *Store) Lookup(key string) (string, bool) {
	h := hash(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	found := ""
	for _, e := range s.list {
		if subtle.ConstantTimeCompare([]byte(h), []byte(e.Hash)) == 1 {
			found = e.Channel
		}
	}
	return found, found != ""
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, err := json.Marshal(s.list)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
