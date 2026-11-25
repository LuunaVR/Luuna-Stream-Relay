package control

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func fromPeer(t *testing.T, s *Server, peer string, xff ...string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.RemoteAddr = peer
	for _, v := range xff {
		req.Header.Add("X-Forwarded-For", v)
	}
	return s.clientIP(req)
}

func TestForwardedAddressesAreOnlyBelievedFromTrustedProxies(t *testing.T) {
	s, _ := newTestServer(t, "local")
	// No trusted proxies: the header is ignored, however it is written.
	if got := fromPeer(t, s, "203.0.113.9:5000", "198.51.100.7"); got != "203.0.113.9" {
		t.Fatalf("untrusted: %s", got)
	}
	if err := s.SetTrustedProxies([]string{"192.0.2.0/24", "192.0.2.50", "::1"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, peer string
		xff        []string
		want       string
	}{
		{"a stranger cannot forge the header", "203.0.113.9:5000", []string{"198.51.100.7"}, "203.0.113.9"},
		{"a trusted proxy reports the client", "192.0.2.2:4000", []string{"198.51.100.7"}, "198.51.100.7"},
		{"a single trusted address works too", "192.0.2.50:4000", []string{"198.51.100.8"}, "198.51.100.8"},
		{"the client's own forged entry is skipped from the right", "192.0.2.2:4000", []string{"203.0.113.77, 198.51.100.7"}, "198.51.100.7"},
		{"a chain of trusted proxies", "192.0.2.2:4000", []string{"198.51.100.7, 192.0.2.5"}, "198.51.100.7"},
		{"several header lines", "192.0.2.2:4000", []string{"203.0.113.77", "198.51.100.7"}, "198.51.100.7"},
		{"no header: the proxy itself", "192.0.2.2:4000", nil, "192.0.2.2"},
		{"a malformed header is not believed", "192.0.2.2:4000", []string{"not-an-address"}, "192.0.2.2"},
		{"only trusted hops", "192.0.2.2:4000", []string{"192.0.2.5"}, "192.0.2.2"},
		{"IPv4-mapped IPv6 is unmapped", "192.0.2.2:4000", []string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		{"IPv6 clients", "[::1]:4000", []string{"2001:db8::7"}, "2001:db8::7"},
	}
	for _, c := range cases {
		if got := fromPeer(t, s, c.peer, c.xff...); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	if err := s.SetTrustedProxies([]string{"not a proxy"}); err == nil {
		t.Fatal("a bad entry was accepted")
	}
}

func TestRateLimitsCountTheRealClientBehindATrustedProxy(t *testing.T) {
	s, _ := newTestServer(t, "local")
	if err := s.SetTrustedProxies([]string{"192.0.2.0/24"}); err != nil {
		t.Fatal(err)
	}
	send := func(client string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil)
		req.RemoteAddr = "192.0.2.2:4000"
		req.Header.Set("X-Forwarded-For", client)
		req.Header.Set("Authorization", "Bearer wrong-token")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 0; i < 25; i++ {
		send("198.51.100.20") // one client keeps failing
	}
	if code := send("198.51.100.20"); code != http.StatusTooManyRequests {
		t.Fatalf("the failing client was not limited: %d", code)
	}
	// Another user behind the same proxy is unaffected.
	if code := send("198.51.100.21"); code != http.StatusUnauthorized {
		t.Fatalf("an innocent user behind the proxy was limited: %d", code)
	}
}
