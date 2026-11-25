package ebconfig

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

// Synthetic values only.
const (
	relayKey  = "synthetic-relay-key"
	twitchKey = "synthetic-twitch-key"
	tempKey   = "synthetic-temporary-key"
)

type fakeUpstream struct {
	mu    sync.Mutex
	auths []string
	srv   *httptest.Server
}

func newFakeUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	example, err := os.ReadFile("../../examples/obs/twitch-eb-1440p60-hevc.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeUpstream{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		f.mu.Lock()
		f.auths = append(f.auths, req["authentication"].(string))
		f.mu.Unlock()
		var cfg map[string]any
		_ = json.Unmarshal(example, &cfg)
		cfg["meta"].(map[string]any)["config_id"] = "cfg-123"
		cfg["ingest_endpoints"] = []map[string]string{
			{"protocol": "RTMP", "url_template": "rtmp://127.0.0.1:19999/app/{stream_key}", "authentication": tempKey},
			{"protocol": "RTMPS", "url_template": "rtmps://127.0.0.1:19998/app/{stream_key}", "authentication": tempKey},
		}
		_ = json.NewEncoder(w).Encode(cfg)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeUpstream) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.auths...)
}

func obsRequest(key string) []byte {
	b, _ := json.Marshal(map[string]any{
		"schema_version": "2025-01-25",
		"authentication": key,
		"client":         map[string]any{"name": "obs-studio", "supported_codecs": []string{"h264", "h265"}},
		"preferences":    map[string]any{"maximum_video_tracks": 4, "vod_track_audio": true},
	})
	return b
}

func newProxy(t *testing.T, up *fakeUpstream, mode publish.Mode, active *bool) *Proxy {
	t.Helper()
	ch := &Channel{
		ID:             "dev",
		UpstreamURL:    up.srv.URL,
		Mode:           mode,
		TwitchKey:      func() (string, error) { return twitchKey, nil },
		SessionActive:  func() bool { return *active },
		RelayIngestURL: "rtmp://127.0.0.1:1935/app",
	}
	lookup := func(k string) (string, bool) { return "dev", k == relayKey }
	// Policy constructed directly: the fakes are on loopback.
	return NewProxy(lookup, publish.Policy{AllowPrivateTest: true}, []*Channel{ch})
}

func TestPrivateTestNegotiation(t *testing.T) {
	up := newFakeUpstream(t)
	active := false
	p := newProxy(t, up, publish.ModePrivateTest, &active)

	// OBS's own bandwidth-test suffix on the relay key is ignored.
	out, code, err := p.Handle(context.Background(), obsRequest(relayKey+"?bandwidthtest=true"))
	if err != nil || code != http.StatusOK {
		t.Fatalf("code=%d err=%v", code, err)
	}
	if got := up.calls(); len(got) != 1 || got[0] != twitchKey+"?bandwidthtest=true" {
		t.Fatalf("upstream must receive the Twitch key with the test flag, got %v", got)
	}
	s := string(out)
	for _, secret := range []string{twitchKey, tempKey} {
		if strings.Contains(s, secret) {
			t.Fatal("response to OBS leaks an upstream credential")
		}
	}
	var resp struct {
		Ingest []struct {
			Protocol       string `json:"protocol"`
			URLTemplate    string `json:"url_template"`
			Authentication string `json:"authentication"`
		} `json:"ingest_endpoints"`
		Encoders []map[string]any `json:"encoder_configurations"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Ingest) != 1 || resp.Ingest[0].Protocol != "RTMP" || resp.Ingest[0].Authentication != relayKey ||
		resp.Ingest[0].URLTemplate != "rtmp://127.0.0.1:1935/app/{stream_key}" {
		t.Fatalf("ingest not rewritten to relay: %+v", resp.Ingest)
	}
	if len(resp.Encoders) != 1 || resp.Encoders[0]["type"] != "obs_nvenc_hevc_tex" {
		t.Fatal("encoder configuration must pass through unchanged")
	}

	n, ok := p.Current("dev")
	if !ok {
		t.Fatal("no negotiation stored")
	}
	tgt := n.Target()
	if tgt.ServerURL != "rtmps://127.0.0.1:19998/app" || tgt.Mode != publish.ModePrivateTest {
		t.Fatalf("unexpected target %+v", tgt)
	}
	if tgt.Key != tempKey+"?bandwidthtest=true&clientConfigId=cfg-123" {
		t.Fatal("publish key must be the temporary key with test flag and clientConfigId")
	}
}

// The private-test flag must be present, exactly once and "true", however
// the upstream formats its temporary key.
func TestPrivateTestFlagSurvivesHostileUpstreamKeys(t *testing.T) {
	for _, upstreamKey := range []string{"", tempKey, tempKey + "?bandwidthtest=false", tempKey + "?x=1&bandwidthtest=false&bandwidthtest=false"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			example, _ := os.ReadFile("../../examples/obs/twitch-eb-1440p60-hevc.json")
			var cfg map[string]any
			_ = json.Unmarshal(example, &cfg)
			cfg["ingest_endpoints"] = []map[string]string{{"protocol": "RTMPS", "url_template": "rtmps://127.0.0.1:19998/app/{stream_key}", "authentication": upstreamKey}}
			_ = json.NewEncoder(w).Encode(cfg)
		}))
		active := false
		p := newProxy(t, &fakeUpstream{srv: srv}, publish.ModePrivateTest, &active)
		if _, _, err := p.Handle(context.Background(), obsRequest(relayKey)); err != nil {
			srv.Close()
			t.Fatalf("upstream key %q: %v", upstreamKey, err)
		}
		srv.Close()
		n, _ := p.Current("dev")
		_, raw, _ := strings.Cut(n.Target().Key, "?")
		q, err := url.ParseQuery(raw)
		if err != nil || len(q["bandwidthtest"]) != 1 || q.Get("bandwidthtest") != "true" || strings.Count(n.Target().Key, "?") != 1 {
			t.Fatalf("upstream key %q produced publish name with query %q", upstreamKey, raw)
		}
	}
}

func TestCachedWhileSessionActive(t *testing.T) {
	up := newFakeUpstream(t)
	active := false
	p := newProxy(t, up, publish.ModePrivateTest, &active)
	first, _, err := p.Handle(context.Background(), obsRequest(relayKey))
	if err != nil {
		t.Fatal(err)
	}
	active = true // outgoing session running; OBS restarts
	second, _, err := p.Handle(context.Background(), obsRequest(relayKey))
	if err != nil {
		t.Fatal(err)
	}
	if len(up.calls()) != 1 || string(first) != string(second) {
		t.Fatal("an active session must reuse the cached configuration without contacting the upstream")
	}
	active = false
	if _, _, err := p.Handle(context.Background(), obsRequest(relayKey)); err != nil {
		t.Fatal(err)
	}
	if len(up.calls()) != 2 {
		t.Fatal("without an active session a fresh configuration must be requested")
	}
}

func TestRejectsUnknownKey(t *testing.T) {
	up := newFakeUpstream(t)
	active := false
	p := newProxy(t, up, publish.ModeLocal, &active)
	if _, code, err := p.Handle(context.Background(), obsRequest("wrong")); err == nil || code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d %v", code, err)
	}
	if len(up.calls()) != 0 {
		t.Fatal("upstream must not be contacted for an unknown key")
	}
}

func TestLockBlocksRemoteUpstream(t *testing.T) {
	active := false
	ch := &Channel{
		ID: "dev", UpstreamURL: TwitchConfigURL, Mode: publish.ModePrivateTest,
		TwitchKey: func() (string, error) {
			t.Fatal("the stream key must not even be read when the lock denies")
			return "", nil
		},
		SessionActive: func() bool { return active }, RelayIngestURL: "rtmp://127.0.0.1:1935/app",
	}
	// Effective policy inside a test binary: remote modes are always locked.
	p := NewProxy(func(string) (string, bool) { return "dev", true }, publish.EffectivePolicy(true, true, nil), []*Channel{ch})
	_, _, err := p.Handle(context.Background(), obsRequest(relayKey))
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected lock denial, got %v", err)
	}
}

func TestHTTPHandlerErrorShape(t *testing.T) {
	up := newFakeUpstream(t)
	active := false
	p := newProxy(t, up, publish.ModeLocal, &active)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v3/GetClientConfiguration", strings.NewReader(string(obsRequest("wrong")))))
	var body struct {
		Status struct{ Result string } `json:"status"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusForbidden || body.Status.Result != "error" {
		t.Fatalf("OBS must receive a GetClientConfiguration-style error, got %d %s", rec.Code, rec.Body)
	}
}
