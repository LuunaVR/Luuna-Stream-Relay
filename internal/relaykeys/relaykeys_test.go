package relaykeys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAKeyIsMadeOnFirstUseAndStaysTheSame(t *testing.T) {
	s, _ := New("")
	s.SetSecret("operator-secret")
	first, err := s.Get("alice")
	if err != nil || !first.Exists || !strings.HasPrefix(first.Key, "lsk_") {
		t.Fatalf("first: %+v %v", first, err)
	}
	again, _ := s.Get("alice")
	if again.Key != first.Key {
		t.Fatal("asking again gave a different key")
	}
	if ch, ok := s.Lookup(first.Key); !ok || ch != "alice" {
		t.Fatalf("the key does not open alice's channel: %q %v", ch, ok)
	}
	if _, ok := s.Lookup(first.Key + "x"); ok {
		t.Fatal("a wrong key was accepted")
	}
	if _, ok := s.Lookup(""); ok {
		t.Fatal("an empty key was accepted")
	}
	bob, _ := s.Get("bob")
	if bob.Key == first.Key {
		t.Fatal("two channels share a key")
	}
	if ch, _ := s.Lookup(bob.Key); ch != "bob" {
		t.Fatalf("bob's key opens %q", ch)
	}
}

func TestResettingStopsTheOldKey(t *testing.T) {
	s, _ := New("")
	s.SetSecret("operator-secret")
	old, _ := s.Get("alice")
	renewed, err := s.Reset("alice")
	if err != nil || renewed.Key == old.Key {
		t.Fatalf("reset: %+v %v", renewed, err)
	}
	if _, ok := s.Lookup(old.Key); ok {
		t.Fatal("the old key still works after a reset")
	}
	if ch, ok := s.Lookup(renewed.Key); !ok || ch != "alice" {
		t.Fatal("the new key does not work")
	}
	if got, _ := s.Get("alice"); got.Key != renewed.Key {
		t.Fatal("the new key is not the one shown")
	}
}

func TestKeysAreStoredEncryptedAndSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-keys.json")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	s.SetSecret("operator-secret")
	k, err := s.Get("alice")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), k.Key) {
		t.Fatal("the key itself was written to disk")
	}

	again, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	again.SetSecret("operator-secret")
	if got, _ := again.Get("alice"); got.Key != k.Key {
		t.Fatalf("after a restart the key shown is different: %q", got.Key)
	}
	if _, ok := again.Lookup(k.Key); !ok {
		t.Fatal("the key stopped working after a restart")
	}

	// Another operator token cannot read the stored copy, but the key still
	// works (it is checked by its hash) and a reset makes a readable one.
	other, _ := New(path)
	other.SetSecret("a-different-secret")
	got, _ := other.Get("alice")
	if !got.Exists || got.Key != "" {
		t.Fatalf("the copy was readable with the wrong secret: %+v", got)
	}
	if _, ok := other.Lookup(k.Key); !ok {
		t.Fatal("the key stopped working")
	}
	if fresh, _ := other.Reset("alice"); fresh.Key == "" {
		t.Fatal("a reset did not give a readable key")
	}
}

func TestADamagedFileIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay-keys.json")
	_ = os.WriteFile(path, []byte("{not json"), 0o600)
	if _, err := New(path); err == nil {
		t.Fatal("a damaged keys file was accepted")
	}
}
