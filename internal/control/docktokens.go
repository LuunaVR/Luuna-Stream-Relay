package control

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/secretbox"
)

// DockToken is the limited credential of a streamer's OBS dock page. It can read
// status and start, stop and switch one channel, nothing else, and can be
// replaced. The store keeps its SHA-256 (to check it) and an encrypted copy, so
// the streamer can be shown the same link again.
type DockToken struct {
	ID        string    `json:"id"`
	Hash      string    `json:"hash"`
	Sealed    string    `json:"sealed,omitempty"` // the token, AES-GCM encrypted (see SetKey)
	Channel   string    `json:"channel"`
	OwnerID   string    `json:"ownerId"` // Twitch user id of the creator; empty for the admin
	CreatedAt time.Time `json:"createdAt"`

	lastUsed time.Time // in memory only
}

// DockTokens is the set of dock tokens, optionally persisted. A channel has at
// most one: Replace makes the new one and revokes the old.
type DockTokens struct {
	mu   sync.Mutex
	path string
	key  []byte // encrypts the stored copy; nil keeps no copy (the link cannot be shown again)
	list []*DockToken
	now  func() time.Time
}

// NewDockTokens loads tokens from path (created if missing); an empty path
// keeps them in memory only.
func NewDockTokens(path string) (*DockTokens, error) {
	d := &DockTokens{path: path, now: time.Now}
	if path == "" {
		return d, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, errors.New("control: cannot read the dock tokens file")
	}
	if err := json.Unmarshal(b, &d.list); err != nil {
		return nil, errors.New("control: the dock tokens file is damaged")
	}
	return d, nil
}

// SetKey sets the secret the stored copies are encrypted with (the relay uses
// the operator token). Changing it later makes old copies unreadable: the
// streamer then makes a new link.
func (d *DockTokens) SetKey(secret string) {
	key := secretbox.DeriveKey("lsr-dock-link-v1", secret)
	d.mu.Lock()
	d.key = key
	d.mu.Unlock()
}

func hashDock(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// seal and open require d.mu held (they read d.key).
func (d *DockTokens) seal(tok string) string {
	if d.key == nil {
		return ""
	}
	sealed, err := secretbox.Seal(d.key, tok)
	if err != nil {
		return ""
	}
	return sealed
}

func (d *DockTokens) open(sealed string) (string, bool) {
	if d.key == nil {
		return "", false
	}
	return secretbox.Open(d.key, sealed)
}

// Replace makes the channel's dock token (revoking any earlier one) and returns
// it.
func (d *DockTokens) Replace(channel, ownerID string) (DockToken, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return DockToken{}, "", err
	}
	idb := make([]byte, 6)
	_, _ = rand.Read(idb)
	tok := "lsd_" + base64.RawURLEncoding.EncodeToString(raw)
	d.mu.Lock()
	defer d.mu.Unlock()
	t := &DockToken{ID: hex.EncodeToString(idb), Hash: hashDock(tok), Sealed: d.seal(tok), Channel: channel, OwnerID: ownerID, CreatedAt: d.now().UTC()}
	kept := d.list[:0]
	for _, o := range d.list {
		if o.Channel != channel {
			kept = append(kept, o)
		}
	}
	d.list = append(kept, t)
	return *t, tok, d.saveLocked()
}

// Reveal returns the channel's current dock token and its text, if there is one
// and its stored copy can be read.
func (d *DockTokens) Reveal(channel string) (DockToken, string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.list {
		if t.Channel == channel {
			tok, ok := d.open(t.Sealed)
			return *t, tok, ok
		}
	}
	return DockToken{}, "", false
}

// Lookup resolves a token.
func (d *DockTokens) Lookup(tok string) (DockToken, bool) {
	h := hashDock(tok)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.list {
		if t.Hash == h {
			t.lastUsed = d.now()
			return *t, true
		}
	}
	return DockToken{}, false
}

// List returns a channel's tokens, oldest first.
func (d *DockTokens) List(channel string) []DockToken {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []DockToken
	for _, t := range d.list {
		if t.Channel == channel {
			out = append(out, *t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// LastUsed reports when a token was last used (zero if not since start-up).
func (d *DockTokens) LastUsed(id string) time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.list {
		if t.ID == id {
			return t.lastUsed
		}
	}
	return time.Time{}
}

// CountOwner reports how many dock links a Twitch user has made.
func (d *DockTokens) CountOwner(ownerID string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, t := range d.list {
		if t.OwnerID == ownerID {
			n++
		}
	}
	return n
}

// DeleteOwner revokes every token created by a Twitch user (used when they
// disconnect Twitch).
func (d *DockTokens) DeleteOwner(ownerID string) {
	if ownerID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	kept := d.list[:0]
	for _, t := range d.list {
		if t.OwnerID != ownerID {
			kept = append(kept, t)
		}
	}
	d.list = kept
	_ = d.saveLocked()
}

func (d *DockTokens) saveLocked() error {
	if d.path == "" {
		return nil
	}
	b, err := json.Marshal(d.list)
	if err != nil {
		return err
	}
	tmp := d.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, d.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
