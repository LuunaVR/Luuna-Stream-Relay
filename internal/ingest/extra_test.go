package ingest

import (
	"crypto/sha256"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// Keys the relay makes itself are found through Options.Extra; the static list
// is checked first and a key in neither is refused.
func TestExtraKeysAreFoundAfterTheStaticList(t *testing.T) {
	fixed := relay.NewChannel("fixed", relay.Config{})
	made := relay.NewChannel("made", relay.Config{})
	defer fixed.Close()
	defer made.Close()
	staticKey := "synthetic-static-key"
	s := NewServer([]Credential{{KeySHA256: sha256.Sum256([]byte(staticKey)), Channel: fixed}}, Options{
		Extra: func(key string) *relay.Channel {
			if key == "synthetic-made-key" {
				return made
			}
			return nil
		},
	})
	if got := s.Lookup(staticKey); got != fixed {
		t.Fatal("the static key was not found")
	}
	if got := s.Lookup("synthetic-made-key"); got != made {
		t.Fatal("the made key was not found")
	}
	if got := s.Lookup("synthetic-unknown-key"); got != nil {
		t.Fatal("an unknown key was accepted")
	}
	plain := NewServer(nil, Options{})
	if got := plain.Lookup("synthetic-made-key"); got != nil {
		t.Fatal("a server without Extra accepted a key")
	}
}
