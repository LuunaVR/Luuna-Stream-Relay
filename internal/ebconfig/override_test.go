package ebconfig

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

// A proxy whose channel can make its own request (no OBS asking).
func newPreparingProxy(t *testing.T, up *fakeUpstream, bodies *[]map[string]any) *Proxy {
	t.Helper()
	// Wrap the fake upstream to see the request bodies.
	capture := httptestCapture(t, up, bodies)
	ch := &Channel{
		ID:             "dev",
		UpstreamURL:    capture,
		Mode:           publish.ModePrivateTest,
		TwitchKey:      func() (string, error) { return twitchKey, nil },
		SessionActive:  func() bool { return false },
		RelayIngestURL: "rtmp://127.0.0.1:1935/app",
		RelayKey:       func() (string, error) { return relayKey, nil },
	}
	return NewProxy(func(k string) (string, bool) { return "dev", k == relayKey }, publish.Policy{AllowPrivateTest: true}, []*Channel{ch})
}

func httptestCapture(t *testing.T, up *fakeUpstream, bodies *[]map[string]any) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		*bodies = append(*bodies, m)
		resp, err := http.Post(up.srv.URL, "application/json", strings.NewReader(string(b)))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPrepareMakesTheRequestItselfAndAnswersWithTheRelaysAddress(t *testing.T) {
	up := newFakeUpstream(t)
	var bodies []map[string]any
	p := newPreparingProxy(t, up, &bodies)

	out, err := p.Prepare(context.Background(), "dev", Settings{Width: 2560, Height: 1440, FPS: 60})
	if err != nil {
		t.Fatal(err)
	}
	// The service got the streamer's own key (with the test flag) and the video settings asked for.
	if got := up.calls(); len(got) != 1 || got[0] != twitchKey+"?bandwidthtest=true" {
		t.Fatalf("upstream got %v", got)
	}
	prefs := bodies[0]["preferences"].(map[string]any)
	canvas := prefs["canvases"].([]any)[0].(map[string]any)
	if canvas["width"].(float64) != 2560 || canvas["height"].(float64) != 1440 || canvas["framerate"].(map[string]any)["numerator"].(float64) != 60 {
		t.Fatalf("canvas: %v", canvas)
	}
	// The streamer needs a live mix and a separate VOD mix: the service only describes a VOD audio
	// track in its answer when the request asks for one.
	if prefs["vod_track_audio"] != true {
		t.Fatalf("the request does not ask for the VOD audio track: %v", prefs["vod_track_audio"])
	}
	// OBS is given the relay's address and key, and no credential of the service's.
	s := string(out)
	for _, secret := range []string{twitchKey, tempKey} {
		if strings.Contains(s, secret) {
			t.Fatal("the settings for OBS leak a credential of the service")
		}
	}
	var resp struct {
		Ingest []struct {
			URLTemplate    string `json:"url_template"`
			Authentication string `json:"authentication"`
		} `json:"ingest_endpoints"`
	}
	if err := json.Unmarshal(out, &resp); err != nil || len(resp.Ingest) != 1 || resp.Ingest[0].Authentication != relayKey ||
		resp.Ingest[0].URLTemplate != "rtmp://127.0.0.1:1935/app/{stream_key}" {
		t.Fatalf("ingest: %v %v", resp, err)
	}
	if !strings.Contains(s, "\n  ") {
		t.Fatal("the JSON is not readable for pasting")
	}
	// The stream then starts from that negotiation, with no second request.
	n, err := p.Ensure(context.Background(), "dev")
	if err != nil || n.ConfigID != "cfg-123" || !strings.HasPrefix(n.Key, tempKey) || len(up.calls()) != 1 {
		t.Fatalf("Ensure: %+v %v (calls %d)", n, err, len(up.calls()))
	}
	if n.ServerURL != "rtmps://127.0.0.1:19998/app" {
		t.Fatalf("outgoing server: %s", n.ServerURL)
	}
}

func TestAnOldNegotiationIsMadeAgainForTheSameVideoSettings(t *testing.T) {
	up := newFakeUpstream(t)
	var bodies []map[string]any
	p := newPreparingProxy(t, up, &bodies)
	if _, err := p.Prepare(context.Background(), "dev", Settings{Width: 2560, Height: 1440, FPS: 30}); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.current["dev"].ObtainedAt = time.Now().Add(-2 * maxAge)
	p.mu.Unlock()
	if _, err := p.Ensure(context.Background(), "dev"); err != nil {
		t.Fatal(err)
	}
	if len(up.calls()) != 2 {
		t.Fatalf("an old negotiation should have been made again: %v", up.calls())
	}
	canvas := bodies[1]["preferences"].(map[string]any)["canvases"].([]any)[0].(map[string]any)
	if canvas["width"].(float64) != 2560 || canvas["framerate"].(map[string]any)["numerator"].(float64) != 30 {
		t.Fatalf("the settings last used were not kept: %v", canvas)
	}
}

func TestPrepareRefusesWhatItCannotDo(t *testing.T) {
	up := newFakeUpstream(t)
	var bodies []map[string]any
	p := newPreparingProxy(t, up, &bodies)
	if _, err := p.Prepare(context.Background(), "dev", Settings{Width: 10, Height: 10, FPS: 60}); err == nil {
		t.Fatal("a tiny video size was accepted")
	}
	if _, err := p.Prepare(context.Background(), "nobody", DefaultSettings); err == nil {
		t.Fatal("an unknown channel was accepted")
	}
	// No relay key function and nothing negotiated: nothing to start from.
	active := false
	q := newProxy(t, up, publish.ModePrivateTest, &active)
	if _, err := q.Ensure(context.Background(), "dev"); err == nil || !strings.Contains(err.Error(), "start streaming in OBS first") {
		t.Fatalf("Ensure without OBS asking: %v", err)
	}
	if len(up.calls()) != 0 {
		t.Fatalf("the service was contacted: %v", up.calls())
	}
}

// The log line about a credential carries its shape and nothing of its secret.
func TestACredentialIsDescribedWithoutItsSecret(t *testing.T) {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES384","typ":"JWT"}`))
	claims := base64.RawURLEncoding.EncodeToString([]byte(`{"channel":"123456789","exp":1799999999,"nonce":"supersecretnonce"}`))
	got := credentialShape(hdr + "." + claims + ".AAAAsignatureBBBB?x=y")
	for _, secret := range []string{"supersecretnonce", "123456789", "signature", "ES384", "x=y"} {
		if strings.Contains(got, secret) {
			t.Fatalf("the shape leaks %q: %s", secret, got)
		}
	}
	for _, want := range []string{"3 parts", "alg=string(5)", "typ=string(3)", "channel=string(9)", "exp=number", "nonce=string(16)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the shape lacks %q: %s", want, got)
		}
	}
}

func TestTheOutgoingNameIsBuiltFromWhatOBSPublishedWith(t *testing.T) {
	name := "opaqueCredential-_0123?clientConfigId=0f0e0d0c-0b0a-0908-0706-050403020100&bandwidthtest=false&extra=1"
	got, ok := ForwardKey(name, publish.ModePrivateTest)
	if !ok || got != "opaqueCredential-_0123?bandwidthtest=true&clientConfigId=0f0e0d0c-0b0a-0908-0706-050403020100" {
		t.Fatalf("private test: %q %v", got, ok)
	}
	got, _ = ForwardKey(name, publish.ModePublic)
	if got != "opaqueCredential-_0123?clientConfigId=0f0e0d0c-0b0a-0908-0706-050403020100" {
		t.Fatalf("public: %q", got)
	}
	if got, _ = ForwardKey("onlyTheCredential", publish.ModePublic); got != "onlyTheCredential" {
		t.Fatalf("no query: %q", got)
	}
	if _, ok := ForwardKey("?clientConfigId=x", publish.ModePublic); ok {
		t.Fatal("a name with no credential was accepted")
	}
}
