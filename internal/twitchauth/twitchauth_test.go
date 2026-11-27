package twitchauth

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/faketwitch"
)

const (
	userA = "1001"
	userB = "1002"
)

func testSecret() string { return "test-only-secret-" + strings.Repeat("0123456789", 4) }

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type rig struct {
	t       *testing.T
	fake    *faketwitch.Server
	relay   *httptest.Server
	svc     *Service
	store   *Store
	sess    *Sessions
	dir     string
	logs    *syncBuf
	allowed map[string]bool
	secret  string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, dir: t.TempDir(), logs: &syncBuf{}, allowed: map[string]bool{userA: true}, secret: testSecret()}
	mux := http.NewServeMux()
	r.relay = httptest.NewServer(mux)
	t.Cleanup(r.relay.Close)
	redirect := r.relay.URL + "/auth/twitch/callback"
	r.fake = faketwitch.New(faketwitch.Options{
		ClientID: "test-client", ClientSecret: "test-client-secret", RedirectURL: redirect,
		Users: []faketwitch.User{{ID: userA, Login: "alice_test"}, {ID: userB, Login: "bob_test"}},
	})
	fakeSrv := httptest.NewServer(r.fake.Handler())
	t.Cleanup(fakeSrv.Close)
	cl, err := NewClient(ClientConfig{ClientID: "test-client", ClientSecret: "test-client-secret", RedirectURL: redirect, TestBaseURL: fakeSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	r.store, err = NewStore(filepath.Join(r.dir, "accounts"), r.secret)
	if err != nil {
		t.Fatal(err)
	}
	r.sess, err = NewSessions(filepath.Join(r.dir, "sessions.json"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r.svc = NewService(Options{
		Client: cl, Store: r.store, Sessions: r.sess,
		Allowed: func(id string) bool { return r.allowed[id] },
		Log:     slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	r.svc.Register(func(pattern string, h http.HandlerFunc) { mux.HandleFunc("GET "+pattern, h) }, false)
	return r
}

var noFollow = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// browserLogin plays the browser: relay login -> fake Twitch -> relay callback.
// It returns the fragment the page would see after the callback.
func (r *rig) browserLogin(dropCookie bool) url.Values {
	r.t.Helper()
	resp, err := noFollow.Get(r.relay.URL + "/auth/twitch/login")
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		r.t.Fatalf("login status %d", resp.StatusCode)
	}
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == stateCookie {
			cookie = c
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				r.t.Fatalf("state cookie is not HttpOnly+Lax: %+v", c)
			}
		}
	}
	if cookie == nil {
		r.t.Fatal("no state cookie")
	}
	resp, err = noFollow.Get(resp.Header.Get("Location")) // fake Twitch authorize
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	cb := resp.Header.Get("Location")
	req, _ := http.NewRequest(http.MethodGet, cb, nil)
	if !dropCookie {
		req.AddCookie(cookie)
	}
	resp, err = noFollow.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		r.t.Fatal(err)
	}
	if loc.Path != "/" {
		r.t.Fatalf("callback redirected to %q", loc.String())
	}
	frag, _ := url.ParseQuery(loc.Fragment)
	return frag
}

// redeem trades the one-time code for the session token, as POST
// /api/v1/sessions (served by the control package) does.
func (r *rig) redeem(code string) (string, int) {
	r.t.Helper()
	tok, _, ok := r.svc.RedeemLoginCode(code)
	if !ok {
		return "", http.StatusUnauthorized
	}
	return tok, http.StatusOK
}

// signIn runs a whole successful login and returns the session token.
func (r *rig) signIn() string {
	r.t.Helper()
	frag := r.browserLogin(false)
	if frag.Get("login") == "" {
		r.t.Fatalf("login failed: %v", frag)
	}
	tok, code := r.redeem(frag.Get("login"))
	if code != http.StatusOK || tok == "" {
		r.t.Fatalf("redeem: %d", code)
	}
	return tok
}

// browserConnect plays the browser for "connect Twitch" by a signed-in user: the
// relay starts the flow, Twitch sends the browser back to the callback.
func (r *rig) browserConnect(userID string) url.Values {
	r.t.Helper()
	state, to, err := r.svc.BeginConnect(userID)
	if err != nil {
		r.t.Fatal(err)
	}
	resp, err := noFollow.Get(to) // fake Twitch authorize
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, resp.Header.Get("Location"), nil)
	req.AddCookie(r.svc.StateCookie(state))
	resp, err = noFollow.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		r.t.Fatal(err)
	}
	frag, _ := url.ParseQuery(loc.Fragment)
	return frag
}

// connect connects Twitch for userA and fails the test if it does not work.
func (r *rig) connect() {
	r.t.Helper()
	if frag := r.browserConnect(userA); frag.Get("connected") != "1" {
		r.t.Fatalf("connecting Twitch failed: %v", frag)
	}
}

// signInAndConnect signs in and then connects Twitch, as a streamer does.
func (r *rig) signInAndConnect() string {
	r.t.Helper()
	tok := r.signIn()
	r.connect()
	return tok
}

func TestFullLoginStoresOnlyEncryptedRefreshTokenAndFetchesTheKeyOnDemand(t *testing.T) {
	r := newRig(t)
	tok := r.signInAndConnect()
	s, ok := r.svc.Session(tok)
	if !ok || s.UserID != userA || s.Login != "alice_test" {
		t.Fatalf("session = %+v ok=%v", s, ok)
	}
	if login, ok := r.svc.Connected(userA); !ok || login != "alice_test" {
		t.Fatal("account not connected")
	}
	key, err := r.svc.StreamKey(context.Background(), userA)
	if err != nil {
		t.Fatal(err)
	}
	if key != r.fake.StreamKeyOf(userA) {
		t.Fatal("wrong stream key")
	}
	// Nothing on disk or in logs may reveal tokens or the key.
	acct, _ := r.store.Load(userA)
	var files []byte
	_ = filepath.Walk(r.dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			b, _ := os.ReadFile(p)
			files = append(files, b...)
		}
		return nil
	})
	for name, secret := range map[string]string{"refresh token": acct.RefreshToken, "stream key": key, "session token": tok} {
		if secret == "" {
			t.Fatalf("empty %s", name)
		}
		if bytes.Contains(files, []byte(secret)) {
			t.Fatalf("%s found in a file on disk", name)
		}
		if strings.Contains(r.logs.String(), secret) {
			t.Fatalf("%s found in the log", name)
		}
	}
	if _, err := os.Stat(filepath.Join(r.dir, "accounts", userA+".json")); err != nil {
		t.Fatal("account file missing")
	}
}

func TestLoginIsRefusedWithoutTheBrowsersStateCookie(t *testing.T) {
	r := newRig(t)
	frag := r.browserLogin(true)
	if frag.Get("login") != "" || frag.Get("login_error") != "failed" {
		t.Fatalf("fragment = %v", frag)
	}
	if _, ok := r.svc.Connected(userA); ok {
		t.Fatal("an account was stored for a forged login")
	}
}

func TestStateCannotBeReplayed(t *testing.T) {
	r := newRig(t)
	resp, _ := noFollow.Get(r.relay.URL + "/auth/twitch/login")
	resp.Body.Close()
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		cookie = c
	}
	resp, _ = noFollow.Get(resp.Header.Get("Location"))
	resp.Body.Close()
	cb := resp.Header.Get("Location")
	for i, want := range []string{"login", "login_error"} {
		req, _ := http.NewRequest(http.MethodGet, cb, nil)
		req.AddCookie(cookie)
		resp, _ := noFollow.Do(req)
		resp.Body.Close()
		loc, _ := url.Parse(resp.Header.Get("Location"))
		frag, _ := url.ParseQuery(loc.Fragment)
		if frag.Get(want) == "" {
			t.Fatalf("attempt %d: fragment %v, want %s", i, frag, want)
		}
	}
}

func TestAccountsOutsideTheAllowlistAreRefusedAndTwitchIsToldToForgetThem(t *testing.T) {
	r := newRig(t)
	r.fake.SetLoginAs(userB)
	frag := r.browserLogin(false)
	if frag.Get("login_error") != "not_allowed" {
		t.Fatalf("fragment = %v", frag)
	}
	if _, ok := r.svc.Connected(userB); ok {
		t.Fatal("a refused account was stored")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, _, revokes := r.fake.Counts(); revokes == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the refused grant was not revoked at Twitch")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPressingCancelAtTwitchEndsQuietly(t *testing.T) {
	r := newRig(t)
	r.fake.DenyNextLogin()
	frag := r.browserLogin(false)
	if frag.Get("login_error") != "denied" {
		t.Fatalf("fragment = %v", frag)
	}
}

func TestLoginCodeWorksOnceOnly(t *testing.T) {
	r := newRig(t)
	frag := r.browserLogin(false)
	if _, code := r.redeem(frag.Get("login")); code != http.StatusOK {
		t.Fatalf("first redeem: %d", code)
	}
	if _, code := r.redeem(frag.Get("login")); code != http.StatusUnauthorized {
		t.Fatalf("second redeem: %d", code)
	}
	if _, code := r.redeem("not-a-code"); code != http.StatusUnauthorized {
		t.Fatalf("junk redeem: %d", code)
	}
}

func TestExpiredAccessTokenIsRefreshedAndTheRotatedRefreshTokenIsSaved(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	before, _ := r.store.Load(userA)
	r.fake.ExpireAccessTokens()
	// A fresh service with the same store (a relay restart) has no cached token.
	restarted := NewService(Options{Client: r.svc.o.Client, Store: r.store, Sessions: r.sess, Allowed: r.svc.o.Allowed})
	key, err := restarted.StreamKey(context.Background(), userA)
	if err != nil || key != r.fake.StreamKeyOf(userA) {
		t.Fatalf("StreamKey after restart: %v", err)
	}
	after, _ := r.store.Load(userA)
	if after.RefreshToken == before.RefreshToken {
		t.Fatal("the rotated refresh token was not saved")
	}
	// And the saved one works again, proving the old one was replaced correctly.
	r.fake.ExpireAccessTokens()
	again := NewService(Options{Client: r.svc.o.Client, Store: r.store, Sessions: r.sess, Allowed: r.svc.o.Allowed})
	if _, err := again.StreamKey(context.Background(), userA); err != nil {
		t.Fatalf("second refresh: %v", err)
	}
}

func TestAccessTokenRejectedEarlyIsRefreshedOnceAndRetried(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	// Cached token is still "valid" locally, but Twitch has dropped it.
	r.fake.ExpireAccessTokens()
	if _, err := r.svc.StreamKey(context.Background(), userA); err != nil {
		t.Fatal(err)
	}
	if _, refreshes, _ := r.fake.Counts(); refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", refreshes)
	}
}

func TestParallelRequestsRefreshOnlyOnce(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	r.fake.ExpireAccessTokens()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.svc.StreamKey(context.Background(), userA); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, refreshes, _ := r.fake.Counts(); refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1 (rotation makes parallel refreshes destroy each other)", refreshes)
	}
}

func TestRevokedConnectionAsksForReconnectAndForgetsOnlyTheDeadConnection(t *testing.T) {
	r := newRig(t)
	tok := r.signInAndConnect()
	r.fake.RevokeUser(userA)
	r.svc.mu.Lock()
	r.svc.access = map[string]cachedAccess{}
	r.svc.mu.Unlock()
	_, err := r.svc.StreamKey(context.Background(), userA)
	if !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("err = %v, want ErrInvalidGrant", err)
	}
	if _, ok := r.svc.Connected(userA); ok {
		t.Fatal("the dead login was kept")
	}
	if _, ok := r.svc.Session(tok); !ok {
		t.Fatal("a dead Twitch connection signed the user out: only the connection is gone")
	}
	if _, err := r.svc.StreamKey(context.Background(), userA); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("second err = %v, want ErrNoAccount", err)
	}
}

func TestDisconnectRevokesAndForgetsTheTokenButKeepsTheUserSignedIn(t *testing.T) {
	r := newRig(t)
	tok := r.signInAndConnect()
	// Signing in revokes its own identity-only token quietly, in the background:
	// wait for that so the count below is about the disconnect only.
	var before int
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, _, before = r.fake.Counts(); before >= 1 {
			break
		}
	}
	if err := r.svc.Disconnect(context.Background(), userA); err != nil {
		t.Fatal(err)
	}
	if _, _, after := r.fake.Counts(); after != before+1 {
		t.Fatalf("revokes went from %d to %d, want exactly one more", before, after)
	}
	if _, ok := r.svc.Connected(userA); ok {
		t.Fatal("Twitch still connected")
	}
	if _, ok := r.svc.Session(tok); !ok {
		t.Fatal("disconnecting Twitch signed the user out")
	}
	acct, err := r.store.Load(userA)
	if err != nil || acct.RefreshToken != "" || acct.Login != "alice_test" {
		t.Fatalf("the account should keep who the user is and lose the token: %+v %v", acct, err)
	}
	if _, err := r.svc.StreamKey(context.Background(), userA); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("err = %v", err)
	}
	// Connecting again works, still without a new sign-in.
	r.connect()
	if _, err := r.svc.StreamKey(context.Background(), userA); err != nil {
		t.Fatalf("after connecting again: %v", err)
	}
}

func authorizeScopes(t *testing.T, raw string) []string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(u.Query().Get("scope"))
}

func TestSigningInAsksOnlyForIdentityAndKeepsNoTwitchToken(t *testing.T) {
	r := newRig(t)
	_, to, err := r.svc.BeginLogin()
	if err != nil {
		t.Fatal(err)
	}
	if sc := authorizeScopes(t, to); len(sc) != 1 || sc[0] != "openid" {
		t.Fatalf("signing in asked for %v, want only openid", sc)
	}
	tok := r.signIn()
	if _, ok := r.svc.Session(tok); !ok {
		t.Fatal("no session after signing in")
	}
	if _, ok := r.svc.Connected(userA); ok {
		t.Fatal("signing in connected Twitch: it must only prove who the person is")
	}
	acct, err := r.store.Load(userA)
	if err != nil || acct.RefreshToken != "" || acct.Login != "alice_test" {
		t.Fatalf("account after signing in: %+v %v", acct, err)
	}
	if _, err := r.svc.StreamKey(context.Background(), userA); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("the stream key was reachable without connecting Twitch: %v", err)
	}
}

func TestConnectingAsksForTheStreamKeyAndStartsNoSession(t *testing.T) {
	r := newRig(t)
	tok := r.signIn()
	_, to, err := r.svc.BeginConnect(userA)
	if err != nil {
		t.Fatal(err)
	}
	if sc := authorizeScopes(t, to); len(sc) != 2 || !hasScope(sc, ScopeOpenID) || !hasScope(sc, ScopeStreamKey) {
		t.Fatalf("connecting asked for %v, want openid and the stream key", sc)
	}
	sessionsBefore := r.sess.Count(userA)
	r.connect()
	if r.sess.Count(userA) != sessionsBefore {
		t.Fatal("connecting Twitch opened another session")
	}
	if _, ok := r.svc.Session(tok); !ok {
		t.Fatal("the session ended")
	}
	if key, err := r.svc.StreamKey(context.Background(), userA); err != nil || key != r.fake.StreamKeyOf(userA) {
		t.Fatalf("key after connecting: %q %v", key, err)
	}
}

func TestConnectingAsAnotherTwitchAccountIsRefused(t *testing.T) {
	r := newRig(t)
	r.allowed[userB] = true
	r.signIn() // userA signs in
	r.fake.SetLoginAs(userB)
	frag := r.browserConnect(userA)
	if frag.Get("connect_error") != "wrong_account" || frag.Get("connected") != "" {
		t.Fatalf("fragment = %v", frag)
	}
	if _, ok := r.svc.Connected(userA); ok {
		t.Fatal("userA got connected through someone else's Twitch")
	}
	if _, ok := r.svc.Connected(userB); ok {
		t.Fatal("userB got connected through userA's request")
	}
}

func TestSigningInAgainKeepsAnExistingConnection(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	r.signIn()
	if _, ok := r.svc.Connected(userA); !ok {
		t.Fatal("a later sign-in dropped the Twitch connection")
	}
	if _, err := r.svc.StreamKey(context.Background(), userA); err != nil {
		t.Fatalf("key after signing in again: %v", err)
	}
}

func TestCancellingTheConnectionAtTwitchSaysSoOnTheRightFragment(t *testing.T) {
	r := newRig(t)
	r.signIn()
	r.fake.DenyNextLogin()
	frag := r.browserConnect(userA)
	if frag.Get("connect_error") != "denied" || frag.Get("login_error") != "" {
		t.Fatalf("fragment = %v", frag)
	}
	if _, ok := r.svc.Connected(userA); ok {
		t.Fatal("cancelled, but connected")
	}
}

func TestAConnectFlowNeedsTheBrowsersOwnStateCookie(t *testing.T) {
	r := newRig(t)
	r.signIn()
	state, to, _ := r.svc.BeginConnect(userA)
	resp, _ := noFollow.Get(to)
	resp.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, resp.Header.Get("Location"), nil) // no cookie
	resp, _ = noFollow.Do(req)
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	frag, _ := url.ParseQuery(loc.Fragment)
	if frag.Get("connect_error") != "failed" {
		t.Fatalf("fragment = %v (state %s...)", frag, state[:4])
	}
	if _, ok := r.svc.Connected(userA); ok {
		t.Fatal("a forged connect was accepted")
	}
}

func TestStoreRefusesWrongSecretCopiedFilesAndBadIds(t *testing.T) {
	dir := t.TempDir()
	s, err := NewStore(dir, testSecret())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(Account{UserID: userA, Login: "alice_test", RefreshToken: "rt-one", LinkedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	other, _ := NewStore(dir, "a-completely-different-secret-"+strings.Repeat("9", 20))
	if _, err := other.Load(userA); err == nil || strings.Contains(err.Error(), "rt-one") {
		t.Fatalf("wrong secret: err = %v", err)
	}
	// A file copied to another user's name must not decrypt.
	b, _ := os.ReadFile(filepath.Join(dir, userA+".json"))
	_ = os.WriteFile(filepath.Join(dir, userB+".json"), b, 0o600)
	if _, err := s.Load(userB); err == nil {
		t.Fatal("a copied file decrypted under another user id")
	}
	for _, bad := range []string{"../escape", "", "12a", strings.Repeat("1", 21), "1/2", `1\2`} {
		if err := s.Save(Account{UserID: bad, RefreshToken: "x"}); err == nil {
			t.Fatalf("user id %q was accepted", bad)
		}
		if _, err := s.Load(bad); err == nil {
			t.Fatalf("user id %q was accepted for load", bad)
		}
	}
	if _, err := NewStore(t.TempDir(), "too-short"); err == nil {
		t.Fatal("a short secret was accepted")
	}
	if _, err := s.Load("999"); !errors.Is(err, ErrNoAccount) {
		t.Fatalf("missing account err = %v", err)
	}
}

func TestSessionsExpirePersistAndKeepOnlyHashes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	s, _ := NewSessions(path, time.Hour)
	tok, err := s.Create(userA, "alice_test")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if bytes.Contains(b, []byte(tok)) {
		t.Fatal("the session token itself was written to disk")
	}
	again, _ := NewSessions(path, time.Hour)
	if _, ok := again.Lookup(tok); !ok {
		t.Fatal("session lost across a restart")
	}
	if _, ok := again.Lookup(tok + "x"); ok {
		t.Fatal("a wrong token was accepted")
	}
	later := time.Now().Add(2 * time.Hour)
	again.now = func() time.Time { return later }
	if _, ok := again.Lookup(tok); ok {
		t.Fatal("an expired session was accepted")
	}
	// Per-user cap.
	c, _ := NewSessions("", time.Hour)
	var first string
	for i := 0; i < maxSessionsPerUser+3; i++ {
		t2, _ := c.Create(userA, "alice_test")
		if i == 0 {
			first = t2
		}
		time.Sleep(time.Millisecond)
	}
	if _, ok := c.Lookup(first); ok {
		t.Fatal("the oldest session survived the per-user cap")
	}
}

func TestClientRefusesUnsafeConfiguration(t *testing.T) {
	base := ClientConfig{ClientID: "c", ClientSecret: "s", RedirectURL: "https://relay.example.net/auth/twitch/callback"}
	if _, err := NewClient(base); err != nil {
		t.Fatalf("a normal https configuration was refused: %v", err)
	}
	bad := map[string]ClientConfig{
		"http redirect off localhost": {ClientID: "c", ClientSecret: "s", RedirectURL: "http://relay.example.net/cb"},
		"redirect with query":         {ClientID: "c", ClientSecret: "s", RedirectURL: "https://relay.example.net/cb?x=1"},
		"missing secret":              {ClientID: "c", RedirectURL: base.RedirectURL},
		"non-loopback test base":      {ClientID: "c", ClientSecret: "s", RedirectURL: base.RedirectURL, TestBaseURL: "https://evil.example.net"},
		"test base with a path":       {ClientID: "c", ClientSecret: "s", RedirectURL: base.RedirectURL, TestBaseURL: "http://127.0.0.1:1/x"},
	}
	for name, cfg := range bad {
		if _, err := NewClient(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c, _ := NewClient(base)
	u := c.AuthorizeURL("st", ScopeOpenID, ScopeStreamKey)
	if !strings.HasPrefix(u, "https://id.twitch.tv/oauth2/authorize?") || !strings.Contains(u, "scope=openid+channel%3Aread%3Astream_key") {
		t.Fatalf("authorize URL = %s", u)
	}
}

func TestClientDoesNotFollowRedirectsWithCredentials(t *testing.T) {
	var hit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	c, err := NewClient(ClientConfig{ClientID: "c", ClientSecret: "s", RedirectURL: "http://localhost/cb", TestBaseURL: redirector.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Refresh(context.Background(), "some-refresh-token"); err == nil {
		t.Fatal("expected an error")
	}
	if hit {
		t.Fatal("the client followed a redirect with credentials")
	}
}

func TestErrorsNeverContainSecrets(t *testing.T) {
	r := newRig(t)
	tok := r.signInAndConnect()
	acct, _ := r.store.Load(userA)
	key := r.fake.StreamKeyOf(userA)
	r.fake.RevokeUser(userA)
	r.svc.mu.Lock()
	r.svc.access = map[string]cachedAccess{}
	r.svc.mu.Unlock()
	_, err := r.svc.StreamKey(context.Background(), userA)
	for _, s := range []string{acct.RefreshToken, key, tok, "test-client-secret"} {
		if err != nil && strings.Contains(err.Error(), s) {
			t.Fatalf("error text contains a secret: %v", err)
		}
		if strings.Contains(r.logs.String(), s) {
			t.Fatal("log contains a secret")
		}
	}
}

func TestLoginStoresTheDisplayNameAndPictureAndAvatarIsCached(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	acct, _ := r.store.Load(userA)
	if acct.DisplayName != "Alice_test" || !strings.HasSuffix(acct.PictureURL, "/avatar/"+userA+".png") {
		t.Fatalf("account = %+v", acct)
	}
	data, ctype, err := r.svc.Avatar(context.Background(), userA)
	if err != nil || ctype != "image/png" || !bytes.HasPrefix(data, []byte("\x89PNG")) {
		t.Fatalf("avatar: %v %q", err, ctype)
	}
	again, _, err := r.svc.Avatar(context.Background(), userA)
	if err != nil || !bytes.Equal(again, data) {
		t.Fatalf("second avatar: %v", err)
	}
	if got := r.svc.DisplayName(userA); got != "Alice_test" {
		t.Fatalf("display name %q", got)
	}
}

func TestAnAccountSavedWithoutAPictureGetsItOnFirstUse(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	acct, _ := r.store.Load(userA)
	acct.PictureURL, acct.DisplayName = "", ""
	if err := r.store.Save(acct); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.svc.Avatar(context.Background(), userA); err != nil {
		t.Fatalf("avatar for an old account: %v", err)
	}
	if fresh, _ := r.store.Load(userA); fresh.PictureURL == "" || fresh.DisplayName == "" {
		t.Fatalf("profile was not filled in: %+v", fresh)
	}
}

func TestAvatarAddressesAreRestrictedToTwitchsImageServer(t *testing.T) {
	c, err := NewClient(ClientConfig{ClientID: "c", ClientSecret: "s", RedirectURL: "https://relay.example.net/cb"})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"http://static-cdn.jtvnw.net/a.png",                 // not https
		"https://static-cdn.jtvnw.net.evil.example/a.png",   // look-alike host
		"https://" + "user" + "@static-cdn.jtvnw.net/a.png", // credentials in the URL
		"https://127.0.0.1/a.png",                           // internal address
		"https://169.254." + "169.254/latest/meta-data",     // cloud metadata
		"file:///c:/windows/win.ini", "ftp://static-cdn.jtvnw.net/a.png", "", "not a url",
	} {
		if _, _, err := c.FetchAvatar(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
	if !c.avatarAllowed("https://static-cdn.jtvnw.net/jtv_user_pictures/x-profile_image-300x300.png") {
		t.Fatal("Twitch's own image server was refused")
	}
}

func TestAvatarFetchRefusesLargeAndNonImageResponses(t *testing.T) {
	var body []byte
	var ctype string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ctype)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	c, _ := NewClient(ClientConfig{ClientID: "c", ClientSecret: "s", RedirectURL: "http://localhost/cb", TestBaseURL: srv.URL})
	for name, tc := range map[string]struct {
		ct   string
		size int
	}{"html page": {"text/html", 100}, "svg": {"image/svg+xml", 100}, "too large": {"image/png", maxAvatarBytes + 10}} {
		ctype, body = tc.ct, bytes.Repeat([]byte("x"), tc.size)
		if _, _, err := c.FetchAvatar(context.Background(), srv.URL+"/a.png"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ctype, body = "image/png", []byte("\x89PNG small")
	if _, _, err := c.FetchAvatar(context.Background(), srv.URL+"/a.png"); err != nil {
		t.Fatalf("a normal picture was refused: %v", err)
	}
}

func TestAccountListHasNoCredentialsAndCountsSessions(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	r.signInAndConnect()
	list := r.svc.Accounts()
	if len(list) != 1 || list[0].UserID != userA || list[0].Sessions != 2 || !list[0].HasPicture {
		t.Fatalf("accounts = %+v", list)
	}
	for _, a := range r.store.List() {
		if a.RefreshToken != "" {
			t.Fatal("the account list carried a refresh token")
		}
	}
	// Foreign files in the account directory are ignored.
	_ = os.WriteFile(filepath.Join(r.dir, "accounts", "notes.txt"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(r.dir, "accounts", "..evil.json"), []byte("x"), 0o600)
	if n := len(r.store.List()); n != 1 {
		t.Fatalf("list has %d entries", n)
	}
}

// Signing in again while Twitch is connected revokes the new sign-in's own token. That must not
// end the connection made earlier: it is a separate authorization.
func TestASecondSignInDoesNotEndTheConnection(t *testing.T) {
	r := newRig(t)
	r.signInAndConnect()
	r.signIn()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, revokes := r.fake.Counts(); revokes >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sign-in tokens were never revoked")
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.fake.ExpireAccessTokens()
	if _, err := r.svc.StreamKey(context.Background(), userA); err != nil {
		t.Fatalf("the connection ended with the second sign-in: %v", err)
	}
}
