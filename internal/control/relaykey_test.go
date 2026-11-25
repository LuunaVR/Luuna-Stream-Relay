package control

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

func TestTheRelayKeyIsMadeByDefaultShownAgainAndCanBeReset(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	const path = "/api/v1/channels/dev/relay-key"
	get := func(method string) string {
		rec := do(t, s, method, path, testToken, "")
		var out struct {
			Key *string `json:"key"`
		}
		if json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Key == nil {
			t.Fatalf("%s: %d %s", method, rec.Code, rec.Body)
		}
		return *out.Key
	}
	first := get(http.MethodGet)
	if !strings.HasPrefix(first, "lsk_") {
		t.Fatalf("key %q", first)
	}
	if again := get(http.MethodGet); again != first {
		t.Fatal("asking again made a different key")
	}
	if ch, ok := s.relayKeys.Lookup(first); !ok || ch != "dev" {
		t.Fatalf("the key does not open the channel: %q %v", ch, ok)
	}

	renewed := get(http.MethodPost)
	if renewed == first {
		t.Fatal("a reset gave the same key")
	}
	if _, ok := s.relayKeys.Lookup(first); ok {
		t.Fatal("the old key still works after a reset")
	}
	if ch, ok := s.relayKeys.Lookup(renewed); !ok || ch != "dev" {
		t.Fatal("the new key does not work")
	}
	if shown := get(http.MethodGet); shown != renewed {
		t.Fatal("the new key is not the one shown")
	}
	if rec := do(t, s, http.MethodGet, path, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a credential: %d", rec.Code)
	}
}
