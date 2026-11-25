package secretbox

import (
	"strings"
	"testing"
)

func TestSealedTextOpensOnlyWithTheSameKey(t *testing.T) {
	key := DeriveKey("test", "a-secret")
	sealed, err := Seal(key, "the plaintext")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "plaintext") {
		t.Fatal("the plaintext is visible in the sealed text")
	}
	if got, ok := Open(key, sealed); !ok || got != "the plaintext" {
		t.Fatalf("Open = %q, %v", got, ok)
	}
	if _, ok := Open(DeriveKey("test", "another-secret"), sealed); ok {
		t.Fatal("opened with the wrong secret")
	}
	if _, ok := Open(DeriveKey("other-purpose", "a-secret"), sealed); ok {
		t.Fatal("opened with the wrong purpose: keys must be separated by purpose")
	}
	if _, ok := Open(key, sealed[:len(sealed)-3]); ok {
		t.Fatal("opened damaged data")
	}
	if _, ok := Open(key, ""); ok {
		t.Fatal("opened nothing")
	}
	other, _ := Seal(key, "the plaintext")
	if other == sealed {
		t.Fatal("the same text sealed twice gave identical output: the nonce is not random")
	}
}

func TestAKeyOfTheWrongSizeIsRefused(t *testing.T) {
	if _, err := Seal([]byte("short"), "x"); err == nil {
		t.Fatal("a short key was accepted")
	}
}
