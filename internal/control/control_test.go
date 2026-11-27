package control

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

const testToken = "synthetic-admin-token-0123456789abcdef"

func newTestServer(t *testing.T, mode publish.Mode) (*Server, *relay.Channel) {
	t.Helper()
	return newTestServerCfg(t, mode, relay.Config{})
}

func newTestServerCfg(t *testing.T, mode publish.Mode, cfg relay.Config) (*Server, *relay.Channel) {
	t.Helper()
	ch := relay.NewChannel("dev", cfg)
	t.Cleanup(ch.Close)
	s, err := New(map[string]ChannelEntry{"dev": {Channel: ch, Mode: mode, Target: func() (publish.Target, error) {
		url := "rtmps://ingest.example.invalid/app"
		if mode == publish.ModeLocal {
			url = "rtmp://127.0.0.1:1/app" // a local test sink: allowed by the development lock
		}
		return publish.Target{ServerURL: url, Key: "synthetic", Mode: mode}, nil
	}}}, testToken, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, ch
}

// do sends a request with a JSON body (when given) and an optional bearer token.
func do(t *testing.T, s *Server, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// doFrom is do with a chosen client address (the failed-sign-in limit is per address).
func doFrom(t *testing.T, s *Server, addr, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = addr
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// problemOf decodes an application/problem+json response.
func problemOf(t *testing.T, rec *httptest.ResponseRecorder) problem {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("content type %q, want application/problem+json (body %s)", ct, rec.Body)
	}
	var p problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Status != rec.Code || p.Code == "" || p.Title == "" || !strings.HasPrefix(p.Type, "urn:lsr:problem:") {
		t.Fatalf("incomplete problem document %+v (HTTP %d)", p, rec.Code)
	}
	return p
}

func TestAuthRequiredAndChallenged(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	for _, tok := range []string{"", "wrong-token"} {
		rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", tok, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: got %d", tok, rec.Code)
		}
		if p := problemOf(t, rec); p.Code != codeUnauthorized {
			t.Fatalf("code %q", p.Code)
		}
		ch := rec.Header().Get("WWW-Authenticate")
		if !strings.HasPrefix(ch, "Bearer ") || (tok != "" && !strings.Contains(ch, `error="invalid_token"`)) || (tok == "" && strings.Contains(ch, "error=")) {
			t.Fatalf("token %q: WWW-Authenticate %q", tok, ch)
		}
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", testToken, ""); rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	rec := do(t, s, http.MethodGet, "/api/v1/channels/other/status", testToken, "")
	if rec.Code != http.StatusNotFound || problemOf(t, rec).Code != codeNotFound {
		t.Fatalf("unknown channel: %d %s", rec.Code, rec.Body)
	}
}

func TestEveryResponseCarriesARequestID(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	a := do(t, s, http.MethodGet, "/healthz", "", "")
	b := do(t, s, http.MethodGet, "/api/v1/nothing", "", "")
	ida, idb := a.Header().Get("X-Request-Id"), b.Header().Get("X-Request-Id")
	if len(ida) != 16 || len(idb) != 16 || ida == idb {
		t.Fatalf("ids %q %q", ida, idb)
	}
	if p := problemOf(t, b); p.RequestID != idb {
		t.Fatalf("problem requestId %q, header %q", p.RequestID, idb)
	}
}

func TestUnknownRoutesAndMethodsAnswerWithProblems(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodGet, "/api/v1/does-not-exist", testToken, "")
	if rec.Code != http.StatusNotFound || problemOf(t, rec).Code != codeNotFound {
		t.Fatalf("404: %d %s", rec.Code, rec.Body)
	}
	rec = do(t, s, http.MethodPut, "/api/v1/channels/dev/status", testToken, "")
	if rec.Code != http.StatusMethodNotAllowed || problemOf(t, rec).Code != codeMethodNotAllowed {
		t.Fatalf("405: %d %s", rec.Code, rec.Body)
	}
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, "GET") {
		t.Fatalf("Allow %q", allow)
	}
}

func TestRequestBodiesAreValidatedStrictly(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	post := func(ct, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/channels/dev/output", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testToken)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	cases := []struct {
		name, ct, body string
		want           int
		code           string
	}{
		{"wrong content type", "text/plain", `{"confirmMode":"local"}`, http.StatusUnsupportedMediaType, codeUnsupportedMedia},
		{"no content type", "", `{"confirmMode":"local"}`, http.StatusUnsupportedMediaType, codeUnsupportedMedia},
		{"not json", "application/json", `nope`, http.StatusBadRequest, codeInvalidRequest},
		{"unknown field", "application/json", `{"confirmMode":"local","extra":1}`, http.StatusBadRequest, codeInvalidRequest},
		{"old snake_case field", "application/json", `{"confirm_mode":"local"}`, http.StatusBadRequest, codeInvalidRequest},
		{"trailing data", "application/json", `{"confirmMode":"local"} {}`, http.StatusBadRequest, codeInvalidRequest},
		{"too large", "application/json", `{"confirmMode":"` + strings.Repeat("x", 70<<10) + `"}`, http.StatusRequestEntityTooLarge, codeTooLarge},
		{"charset parameter is fine", "application/json; charset=utf-8", `{"confirmMode":"public"}`, http.StatusConflict, codeModeMismatch},
	}
	for _, c := range cases {
		rec := post(c.ct, c.body)
		if rec.Code != c.want || problemOf(t, rec).Code != c.code {
			t.Errorf("%s: got %d %s, want %d %s", c.name, rec.Code, rec.Body, c.want, c.code)
		}
	}
}

func TestStartRequiresModeConfirmation(t *testing.T) {
	s, _ := newTestServer(t, publish.ModePublic)
	rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/output", testToken, `{"confirmMode":"local"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("mismatched confirmation must be refused, got %d", rec.Code)
	}
	if p := problemOf(t, rec); p.Code != codeModeMismatch || p.ConfiguredMode != "public" {
		t.Fatalf("problem %+v", p)
	}
	// Even a confirmed public start is refused by the development lock.
	rec = do(t, s, http.MethodPost, "/api/v1/channels/dev/output", testToken, `{"confirmMode":"public"}`)
	if rec.Code != http.StatusForbidden || problemOf(t, rec).Code != codePublishDenied {
		t.Fatalf("public start must be locked, got %d: %s", rec.Code, rec.Body)
	}
}

func TestStartWithoutInputOrFallbackExplainsWhy(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/output", testToken, `{"confirmMode":"local"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if c := problemOf(t, rec).Code; c != codeNoInput && c != codeNoFallback {
		t.Fatalf("code %q", c)
	}
}

func TestStopIsIdempotent(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	for i := 0; i < 2; i++ {
		rec := do(t, s, http.MethodDelete, "/api/v1/channels/dev/output", testToken, "")
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("got %d %q", rec.Code, rec.Body)
		}
	}
}

func TestFallbackSwitchBody(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	if rec := do(t, s, http.MethodPut, "/api/v1/channels/dev/fallback/manual", testToken, `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing field: %d", rec.Code)
	}
	rec := do(t, s, http.MethodPut, "/api/v1/channels/dev/fallback/manual", testToken, `{"active":true}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"active":true}` {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
}

func TestShortTokenRejected(t *testing.T) {
	if _, err := New(nil, "short", slog.New(slog.DiscardHandler), nil); err == nil {
		t.Fatal("expected error")
	}
}

func TestSystemStatsRequireAuthAndAreMeasured(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	if rec := do(t, s, http.MethodGet, "/api/v1/system", "wrong-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", rec.Code)
	}
	rec := do(t, s, http.MethodGet, "/api/v1/system", testToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	st := ReadSystemStats()
	if st.HeapBytes == 0 || st.Goroutines < 1 || st.NumCPU < 1 || st.UptimeSeconds <= 0 {
		t.Fatalf("implausible stats %+v", st)
	}
	if st.CPUSeconds != nil && *st.CPUSeconds < 0 {
		t.Fatalf("negative CPU time %v", *st.CPUSeconds)
	}
}

func TestHealthAndReadiness(t *testing.T) {
	s, ch := newTestServer(t, publish.ModeLocal)
	if rec := do(t, s, http.MethodGet, "/healthz", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("healthz %d", rec.Code)
	}
	if rec := do(t, s, http.MethodGet, "/readyz", "", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("readyz %d %s", rec.Code, rec.Body)
	}
	ch.Close()
	rec := do(t, s, http.MethodGet, "/readyz", "", "")
	if rec.Code != http.StatusServiceUnavailable || problemOf(t, rec).Code != codeUnavailable {
		t.Fatalf("readyz with a closed channel: %d %s", rec.Code, rec.Body)
	}
}

func TestPagesAreServedWithStrictSecurityHeaders(t *testing.T) {
	s, _ := newTestServer(t, publish.ModePrivateTest)
	pages := map[string]string{
		"/": "text/html", "/dock": "text/html",
		"/assets/base.css": "text/css", "/assets/dashboard.css": "text/css", "/assets/dock.css": "text/css",
		"/assets/common.js": "text/javascript", "/assets/app.js": "text/javascript", "/assets/boot.js": "text/javascript", "/assets/dock.js": "text/javascript",
		"/assets/tab-dashboard.js": "text/javascript", "/assets/tab-fallback.js": "text/javascript", "/assets/tab-connections.js": "text/javascript",
		"/assets/tab-advanced.js": "text/javascript", "/assets/tab-admin.js": "text/javascript",
	}
	for path, ctype := range pages {
		rec := do(t, s, http.MethodGet, path, "", "") // the pages need no token and hold no data
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), ctype) {
			t.Fatalf("%s: got %d %q", path, rec.Code, rec.Header().Get("Content-Type"))
		}
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") ||
			!strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "http:") || strings.Contains(csp, "https:") {
			t.Fatalf("%s: weak CSP %q", path, csp)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("%s: missing hardening headers", path)
		}
	}
	for _, path := range []string{"/", "/dock"} {
		page := do(t, s, http.MethodGet, path, "", "").Body.String()
		if !strings.Contains(page, "Luuna Stream Relay") {
			t.Fatalf("%s: title missing", path)
		}
		// No inline script or style, and no references to other origins.
		for _, bad := range []string{"<script>", "onclick=", "style=", "https://cdn", "http://"} {
			if strings.Contains(page, bad) {
				t.Fatalf("%s contains %q", path, bad)
			}
		}
	}
	// The API keeps its own, stricter policy and is never cached.
	api := do(t, s, http.MethodGet, "/healthz", "", "")
	if got := api.Header().Get("Content-Security-Policy"); !strings.HasPrefix(got, "default-src 'none'") || strings.Contains(got, "script-src") {
		t.Fatalf("API CSP %q", got)
	}
	if api.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("API responses must not be cached")
	}
}

func TestAssetsRevalidateWithETag(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	first := do(t, s, http.MethodGet, "/assets/common.js", "", "")
	etag := first.Header().Get("ETag")
	if etag == "" || first.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("etag %q cache %q", etag, first.Header().Get("Cache-Control"))
	}
	req := httptest.NewRequest(http.MethodGet, "/assets/common.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("got %d", rec.Code)
	}
	for _, bad := range []string{"/assets/nope.js", "/assets/..%2fapp.go", "/assets/base.txt", "/assets/.hidden.css"} {
		if rec := do(t, s, http.MethodGet, bad, "", ""); rec.Code == http.StatusOK {
			t.Fatalf("%s was served", bad)
		}
	}
}

func TestPageScriptsNeverWriteHTML(t *testing.T) {
	files, err := webFS.ReadDir("web/assets")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".js") {
			continue
		}
		b, err := webFS.ReadFile("web/assets/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function"} {
			if strings.Contains(string(b), bad) {
				t.Fatalf("%s uses %s: data must only be written with textContent or DOM nodes", name, bad)
			}
		}
	}
}

func TestChannelListAndInfo(t *testing.T) {
	s, _ := newTestServer(t, publish.ModePrivateTest)
	if rec := do(t, s, http.MethodGet, "/api/v1/channels", "wrong-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", rec.Code)
	}
	rec := do(t, s, http.MethodGet, "/api/v1/channels", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"items":[`) || !strings.Contains(rec.Body.String(), `"id":"dev"`) || !strings.Contains(rec.Body.String(), `"mode":"private-test"`) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "synthetic") {
		t.Fatal("the channel list must not expose any key material")
	}
	one := do(t, s, http.MethodGet, "/api/v1/channels/dev", testToken, "")
	if one.Code != http.StatusOK || !strings.Contains(one.Body.String(), `"id":"dev"`) {
		t.Fatalf("got %d %s", one.Code, one.Body)
	}
}

func TestStatusUsesCamelCaseEverywhere(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", testToken, "")
	var v map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	var walk func(path string, x any)
	walk = func(path string, x any) {
		switch t2 := x.(type) {
		case map[string]any:
			for k, v := range t2 {
				if k == "" || k[0] < 'a' || k[0] > 'z' || strings.ContainsAny(k, "_- ") {
					t.Errorf("%s.%s is not camelCase", path, k)
				}
				walk(path+"."+k, v)
			}
		case []any:
			for _, v := range t2 {
				walk(path+"[]", v)
			}
		}
	}
	walk("status", v)
}

func TestFallbackRecordingAPI(t *testing.T) {
	// Recording not configured.
	s, _ := newTestServer(t, publish.ModeLocal)
	if rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/recording", "wrong-token", `{"seconds":16}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: got %d", rec.Code)
	}
	if rec := do(t, s, http.MethodDelete, "/api/v1/channels/dev/fallback/recording", "wrong-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated cancel: got %d", rec.Code)
	}
	rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/recording", testToken, `{"seconds":16}`)
	if rec.Code != http.StatusServiceUnavailable || problemOf(t, rec).Code != codeRecordingDisabled {
		t.Fatalf("not configured: got %d %s", rec.Code, rec.Body)
	}

	// Configured, but no OBS input.
	s2, _ := newTestServerCfg(t, publish.ModeLocal, relay.Config{ClipDir: t.TempDir()})
	cases := []struct {
		body string
		want int
		code string
	}{
		{`{}`, http.StatusBadRequest, codeInvalidRequest},
		{`not json`, http.StatusBadRequest, codeInvalidRequest},
		{`{"seconds":0}`, http.StatusBadRequest, codeRecordingLength},  // shorter than the 1 s minimum
		{`{"seconds":61}`, http.StatusBadRequest, codeRecordingLength}, // longer than the 60 s maximum
		{`{"seconds":16}`, http.StatusConflict, codeRecordingNoInput},  // no usable OBS input
	}
	for _, c := range cases {
		rec := do(t, s2, http.MethodPost, "/api/v1/channels/dev/fallback/recording", testToken, c.body)
		if rec.Code != c.want || problemOf(t, rec).Code != c.code {
			t.Fatalf("body %q: got %d %s, want %d %s", c.body, rec.Code, rec.Body, c.want, c.code)
		}
	}
	// Cancel is idempotent.
	for i := 0; i < 2; i++ {
		if rec := do(t, s2, http.MethodDelete, "/api/v1/channels/dev/fallback/recording", testToken, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("cancel: got %d", rec.Code)
		}
	}
	// The status shows the recorder state and the clip in use.
	st := do(t, s2, http.MethodGet, "/api/v1/channels/dev/status", testToken, "")
	if !strings.Contains(st.Body.String(), `"recording":{"state":"idle"`) || !strings.Contains(st.Body.String(), `"fallback":{"loaded":false}`) {
		t.Fatalf("status lacks recorder/fallback info: %s", st.Body)
	}
}

func TestFailedSignInsAreRateLimitedPerAddress(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	var last *httptest.ResponseRecorder
	for i := 0; i < 25; i++ {
		last = do(t, s, http.MethodGet, "/api/v1/channels", "wrong-token", "")
	}
	if last.Code != http.StatusTooManyRequests || problemOf(t, last).Code != codeRateLimited || last.Header().Get("Retry-After") == "" {
		t.Fatalf("after 25 failures: %d %s", last.Code, last.Body)
	}
	// Even the right token waits: the limit is on the address, so guessing cannot continue.
	if rec := do(t, s, http.MethodGet, "/api/v1/channels", testToken, ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d", rec.Code)
	}
	// Other addresses are unaffected, and successes never use up the budget.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil)
	req.RemoteAddr = "198.51.100.7:4000"
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("another address: %d", rec.Code)
	}
	s2, _ := newTestServer(t, publish.ModeLocal)
	for i := 0; i < 100; i++ {
		if rec := do(t, s2, http.MethodGet, "/api/v1/channels", testToken, ""); rec.Code != http.StatusOK {
			t.Fatalf("success %d was limited: %d", i, rec.Code)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHistoryIsServedWithTheirBoundsAndRefusesBadRequests(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	const path = "/api/v1/channels/dev/history"
	rec := do(t, s, http.MethodGet, path, testToken, "")
	var h struct {
		IntervalSeconds int       `json:"intervalSeconds"`
		InBps           []float64 `json:"inBps"`
		OutBps          []float64 `json:"outBps"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &h) != nil || h.IntervalSeconds != 1 || h.InBps == nil || len(h.InBps) != len(h.OutBps) {
		t.Fatalf("history: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodGet, path+"?seconds=21600", testToken, ""); rec.Code != http.StatusOK {
		t.Fatalf("six hours: %d", rec.Code)
	}
	for _, bad := range []string{"?seconds=5", "?seconds=21601", "?seconds=abc", "?seconds=-1"} {
		rec := do(t, s, http.MethodGet, path+bad, testToken, "")
		if rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeInvalidRequest {
			t.Errorf("%s: %d %s, want 400 invalid_request", bad, rec.Code, rec.Body)
		}
	}
	if rec := do(t, s, http.MethodGet, path, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a credential: %d", rec.Code)
	}
}

func TestRatesAreSmallAndNeedNoMoreThanReadAccess(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/rates", testToken, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	var r map[string]float64
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if _, ok := r["inBps"]; !ok {
		t.Fatalf("%s", rec.Body)
	}
	if _, ok := r["outBps"]; !ok || len(rec.Body.Bytes()) > 100 {
		t.Fatalf("%d bytes: %s", rec.Body.Len(), rec.Body)
	}
	if rec = do(t, s, http.MethodGet, "/api/v1/channels/dev/rates", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a token: %d", rec.Code)
	}
}
