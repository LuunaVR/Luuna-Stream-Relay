// Package secretbox encrypts a secret so it can be stored and shown again later.
// It is AES-256-GCM with a key derived from a long-lived secret of the relay (the
// operator token), so a copy of the data directory alone does not reveal what is
// in it.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// DeriveKey makes a 32-byte key from a secret, separated by purpose so that
// the same secret gives different keys for different uses.
func DeriveKey(purpose, secret string) []byte {
	sum := sha256.Sum256([]byte(purpose + "|" + secret))
	return sum[:]
}

func gcm(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("secretbox: the key must be 32 bytes")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(blk)
}

// Seal encrypts plaintext. The result is text (nonce and ciphertext, base64).
func Seal(key []byte, plaintext string) (string, error) {
	g, err := gcm(key)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plaintext), nil)), nil
}

// Open decrypts what Seal made; ok is false for a wrong key or damaged data.
func Open(key []byte, sealed string) (string, bool) {
	if sealed == "" {
		return "", false
	}
	g, err := gcm(key)
	if err != nil {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil || len(raw) < g.NonceSize() {
		return "", false
	}
	pt, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	if err != nil {
		return "", false
	}
	return string(pt), true
}
