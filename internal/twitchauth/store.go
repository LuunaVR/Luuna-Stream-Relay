package twitchauth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Account is what the relay remembers about a connected Twitch user. The
// refresh token is a credential equivalent to the stream key: it never leaves
// this package, and is stored only encrypted.
type Account struct {
	UserID       string    `json:"user_id"`
	Login        string    `json:"login"`
	RefreshToken string    `json:"refresh_token"`
	LinkedAt     time.Time `json:"linked_at"`
	// DisplayName and PictureURL come from the Twitch profile (best effort).
	DisplayName string `json:"display_name,omitempty"`
	PictureURL  string `json:"picture_url,omitempty"`
	// Connected is set by List: whether a refresh token was stored (the token
	// itself is cleared there). It is never saved.
	Connected bool `json:"-"`
}

// ErrNoAccount means the user has not connected Twitch (or disconnected).
var ErrNoAccount = errors.New("Twitch is not connected for this account")

// Store keeps one encrypted file per connected user.
type Store struct {
	dir  string
	aead cipher.AEAD
	mu   sync.Mutex
}

// NewStore opens (and creates, owner-only) the account directory. secret is
// the master secret from a file outside the data directory; it must be long
// enough to be random (at least 32 characters).
func NewStore(dir, secret string) (*Store, error) {
	if len(secret) < 32 {
		return nil, errors.New("twitch: the account encryption secret must be at least 32 characters")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("twitch: cannot create the account directory: %w", err)
	}
	sum := sha256.Sum256([]byte("lsr-account-store-v1\x00" + secret))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Store{dir: dir, aead: aead}, nil
}

type sealed struct {
	V     int    `json:"v"`
	Nonce string `json:"nonce"`
	Data  string `json:"data"`
}

func (s *Store) path(userID string) (string, error) {
	if !validUserID(userID) {
		return "", errors.New("twitch: invalid user id")
	}
	return filepath.Join(s.dir, userID+".json"), nil
}

// Save encrypts and writes an account atomically.
func (s *Store) Save(a Account) error {
	p, err := s.path(a.UserID)
	if err != nil {
		return err
	}
	plain, err := json.Marshal(a)
	if err != nil {
		return err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	// The user id is bound to the ciphertext: a file copied under another
	// user's name does not decrypt.
	ct := s.aead.Seal(nil, nonce, plain, []byte("lsr-account-v1:"+a.UserID))
	b, err := json.Marshal(sealed{V: 1, Nonce: base64.StdEncoding.EncodeToString(nonce), Data: base64.StdEncoding.EncodeToString(ct)})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeFileAtomic(p, b)
}

// Load reads and decrypts an account. ErrNoAccount if there is none.
func (s *Store) Load(userID string) (Account, error) {
	p, err := s.path(userID)
	if err != nil {
		return Account{}, err
	}
	s.mu.Lock()
	b, err := os.ReadFile(p)
	s.mu.Unlock()
	if errors.Is(err, os.ErrNotExist) {
		return Account{}, ErrNoAccount
	}
	if err != nil {
		return Account{}, errors.New("twitch: cannot read the saved account")
	}
	var f sealed
	if err := json.Unmarshal(b, &f); err != nil || f.V != 1 {
		return Account{}, errors.New("twitch: the saved account file is damaged")
	}
	nonce, err1 := base64.StdEncoding.DecodeString(f.Nonce)
	ct, err2 := base64.StdEncoding.DecodeString(f.Data)
	if err1 != nil || err2 != nil || len(nonce) != s.aead.NonceSize() {
		return Account{}, errors.New("twitch: the saved account file is damaged")
	}
	plain, err := s.aead.Open(nil, nonce, ct, []byte("lsr-account-v1:"+userID))
	if err != nil {
		return Account{}, errors.New("twitch: cannot decrypt the saved account (wrong encryption secret?)")
	}
	var a Account
	if err := json.Unmarshal(plain, &a); err != nil || a.UserID != userID {
		return Account{}, errors.New("twitch: the saved account file is damaged")
	}
	return a, nil
}

// List returns every saved account (the returned values have RefreshToken
// cleared; Connected says whether there was one). Accounts that cannot be read
// are skipped.
func (s *Store) List() []Account {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []Account
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !validUserID(id) {
			continue
		}
		if a, err := s.Load(id); err == nil {
			a.Connected = a.RefreshToken != ""
			a.RefreshToken = ""
			out = append(out, a)
		}
	}
	return out
}

// Delete removes an account. Missing is not an error.
func (s *Store) Delete(userID string) error {
	p, err := s.path(userID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
