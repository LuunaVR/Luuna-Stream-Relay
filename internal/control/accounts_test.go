package control

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/faketwitch"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/twitchauth"
)

type acctRig struct {
	t      *testing.T
	srv    *httptest.Server
	s      *Server
	fake   *faketwitch.Server
	svc    *twitchauth.Service
	store  *twitchauth.Store
	keyErr error
	// allowAll lets any Twitch account sign in (the approval list then decides what they may do).
	allowAll bool
	// clipDirs gives a channel a folder for its clips (so it can keep an uploaded video).
	clipDirs map[string]string
}

var noFollowClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func newAcctRig(t *testing.T) *acctRig {
	t.Helper()
	r := &acctRig{t: t, clipDirs: map[string]string{"alice": t.TempDir(), "bob": t.TempDir()}}
	mkChan := func(id, owner, source string) ChannelEntry {
		ch := relay.NewChannel(id, relay.Config{ClipDir: r.clipDirs[id]})
		t.Cleanup(ch.Close)
		return ChannelEntry{Channel: ch, Mode: publish.ModeLocal, OwnerTwitchID: owner, KeySource: source, Target: func() (publish.Target, error) {
			if r.keyErr != nil {
				return publish.Target{}, r.keyErr
			}
			return publish.Target{ServerURL: "rtmp://127.0.0.1:1/app", Key: "synthetic", Mode: publish.ModeLocal}, nil
		}}
	}
	entries := map[string]ChannelEntry{"alice": mkChan("alice", "1001", "twitch"), "bob": mkChan("bob", "1002", "twitch"), "ops": mkChan("ops", "", "file")}
	s, err := New(entries, testToken, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.s = s
	r.srv = httptest.NewServer(s.Handler())
	t.Cleanup(r.srv.Close)
	redirect := r.srv.URL + "/auth/twitch/callback"
	r.fake = faketwitch.New(faketwitch.Options{ClientID: "c", ClientSecret: "cs", RedirectURL: redirect,
		Users: []faketwitch.User{{ID: "1001", Login: "alice_test"}, {ID: "1002", Login: "bob_test"}, {ID: "1003", Login: "mallory_test"}, {ID: "1004", Login: "carol_test"}}})
	fs := httptest.NewServer(r.fake.Handler())
	t.Cleanup(fs.Close)
	cl, err := twitchauth.NewClient(twitchauth.ClientConfig{ClientID: "c", ClientSecret: "cs", RedirectURL: redirect, TestBaseURL: fs.URL})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r.store, _ = twitchauth.NewStore(filepath.Join(dir, "accounts"), "control-test-secret-"+strings.Repeat("7", 30))
	sess, _ := twitchauth.NewSessions("", time.Hour)
	r.svc = twitchauth.NewService(twitchauth.Options{Client: cl, Store: r.store, Sessions: sess, Log: slog.New(slog.DiscardHandler),
		Allowed: func(id string) bool { return r.allowAll || id == "1001" || id == "1002" || id == "1004" }})
	s.EnableAccounts(r.svc, false)
	s.SetAdmins([]string{"1004"})
	return r
}

// login plays a browser through the whole Twitch flow as the given user and
// returns the relay session token (or "" and the error reason).
func (r *acctRig) login(userID string) (string, string) {
	r.t.Helper()
	r.fake.SetLoginAs(userID)
	resp, err := noFollowClient.Get(r.srv.URL + "/auth/twitch/login")
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	cookie := resp.Cookies()[0]
	resp, _ = noFollowClient.Get(resp.Header.Get("Location"))
	resp.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, resp.Header.Get("Location"), nil)
	req.AddCookie(cookie)
	resp, err = noFollowClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	frag, _ := url.ParseQuery(loc.Fragment)
	if frag.Get("login") == "" {
		return "", frag.Get("login_error")
	}
	b, _ := json.Marshal(map[string]string{"code": frag.Get("login")})
	rec := do(r.t, r.s, http.MethodPost, "/api/v1/sessions", "", string(b))
	if rec.Code != http.StatusCreated {
		r.t.Fatalf("create session: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Token     string `json:"token"`
		Login     string `json:"login"`
		UserID    string `json:"userId"`
		ExpiresAt string `json:"expiresAt"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Login == "" || out.UserID == "" || out.ExpiresAt == "" {
		r.t.Fatalf("incomplete session response: %s", rec.Body)
	}
	return out.Token, ""
}

// connect plays "connect Twitch" for a signed-in user, as the page does: ask the
// API where to go, let Twitch send the browser back to the callback.
func (r *acctRig) connect(token, userID string) {
	r.t.Helper()
	r.fake.SetLoginAs(userID)
	rec := do(r.t, r.s, http.MethodPost, "/api/v1/me/twitch/connect", token, "")
	if rec.Code != http.StatusOK {
		r.t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		cookie = c
	}
	if out.URL == "" || cookie == nil || !cookie.HttpOnly {
		r.t.Fatalf("connect gave url=%q cookie=%+v", out.URL, cookie)
	}
	resp, err := noFollowClient.Get(out.URL)
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, resp.Header.Get("Location"), nil)
	req.AddCookie(cookie)
	resp, err = noFollowClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	frag, _ := url.ParseQuery(loc.Fragment)
	if frag.Get("connected") != "1" {
		r.t.Fatalf("connecting Twitch failed: %v", frag)
	}
}

// loginConnected signs in and then connects Twitch, as a streamer does.
func (r *acctRig) loginConnected(userID string) (string, string) {
	r.t.Helper()
	tok, reason := r.login(userID)
	if tok != "" {
		r.connect(tok, userID)
	}
	return tok, reason
}

func TestTwitchUserReachesOnlyTheirOwnChannel(t *testing.T) {
	r := newAcctRig(t)
	tok, reason := r.loginConnected("1001")
	if tok == "" {
		t.Fatalf("login failed: %s", reason)
	}
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/v1/channels/alice", http.StatusOK},
		{"/api/v1/channels/alice/status", http.StatusOK},
		{"/api/v1/channels/bob/status", http.StatusNotFound}, // someone else's: looks like it does not exist
		{"/api/v1/channels/bob", http.StatusNotFound},
		{"/api/v1/channels/ops/status", http.StatusNotFound}, // admin-only channel
		{"/api/v1/channels/nope/status", http.StatusNotFound},
		{"/api/v1/system", http.StatusForbidden}, // process statistics are for the admin only
	} {
		if rec := do(t, r.s, http.MethodGet, c.path, tok, ""); rec.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.path, rec.Code, c.want)
		}
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/v1/channels/bob/output", `{"confirmMode":"local"}`},
		{http.MethodDelete, "/api/v1/channels/bob/output", ""},
		{http.MethodPut, "/api/v1/channels/bob/fallback/manual", `{"active":true}`},
		{http.MethodPost, "/api/v1/channels/bob/fallback/recording", `{"seconds":16}`},
		{http.MethodPost, "/api/v1/channels/bob/dock", ""},
		{http.MethodGet, "/api/v1/channels/bob/dock", ""},
		{http.MethodGet, "/api/v1/channels/bob/relay-key", ""},
		{http.MethodPost, "/api/v1/channels/bob/relay-key", ""},
	} {
		if rec := do(t, r.s, c.method, c.path, tok, c.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: got %d, want 404", c.method, c.path, rec.Code)
		}
	}
	// The channel list shows only what the user may reach; admin sees all.
	var list struct{ Items []channelInfo }
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/channels", tok, "").Body.Bytes(), &list)
	if len(list.Items) != 1 || list.Items[0].ID != "alice" || list.Items[0].KeySource != "twitch" || list.Items[0].TwitchConnected == nil || !*list.Items[0].TwitchConnected {
		t.Fatalf("user list = %+v", list.Items)
	}
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/channels", testToken, "").Body.Bytes(), &list)
	if len(list.Items) != 3 {
		t.Fatalf("admin list = %+v", list.Items)
	}
}

func TestAdminTokenStillWorksAndSessionTokensAreNotAdmin(t *testing.T) {
	r := newAcctRig(t)
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/ops/status", testToken, ""); rec.Code != http.StatusOK {
		t.Fatalf("admin: %d", rec.Code)
	}
	tok, _ := r.loginConnected("1002")
	var me meResponse
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", tok, "").Body.Bytes(), &me)
	if me.Kind != "twitch" || me.Login != "bob_test" || me.Connected == nil || !*me.Connected || len(me.Scopes) != 3 {
		t.Fatalf("me = %+v", me)
	}
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", testToken, "").Body.Bytes(), &me)
	if me.Kind != "admin" {
		t.Fatalf("admin me = %+v", me)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/me", "not-a-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("junk token: %d", rec.Code)
	}
}

func TestAccountNotOnTheAllowlistCannotSignIn(t *testing.T) {
	r := newAcctRig(t)
	tok, reason := r.login("1003")
	if tok != "" || reason != "not_allowed" {
		t.Fatalf("token=%q reason=%q", tok, reason)
	}
}

func TestSigningOutEndsOnlyThatSession(t *testing.T) {
	r := newAcctRig(t)
	a, _ := r.login("1001")
	b, _ := r.login("1001")
	r.connect(a, "1001")
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/sessions/current", a, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("sign out: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", a, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed-out token still works: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", b, ""); rec.Code != http.StatusOK {
		t.Fatalf("other session was ended too: %d", rec.Code)
	}
	if _, ok := r.svc.Connected("1001"); !ok {
		t.Fatal("signing out must not disconnect Twitch")
	}
	// The admin token is not a session: signing out does nothing to it.
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/sessions/current", testToken, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("admin sign out: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/me", testToken, ""); rec.Code != http.StatusOK {
		t.Fatal("the admin token must keep working")
	}
}

func TestDisconnectingTwitchKeepsTheUserSignedInAndTheirDockLink(t *testing.T) {
	r := newAcctRig(t)
	tok, _ := r.loginConnected("1001")
	dock := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/dock", tok, "")
	var made struct{ Token string }
	_ = json.Unmarshal(dock.Body.Bytes(), &made)
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/me/twitch", testToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("admin disconnect: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/me/twitch", tok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("disconnect: %d", rec.Code)
	}
	if _, ok := r.svc.Connected("1001"); ok {
		t.Fatal("saved login still present")
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", tok, ""); rec.Code != http.StatusOK {
		t.Fatalf("disconnecting Twitch signed the user out: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", made.Token, ""); rec.Code != http.StatusOK {
		t.Fatalf("the dock link was removed by disconnecting Twitch: %d", rec.Code)
	}
	var me meResponse
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", tok, "").Body.Bytes(), &me)
	if me.Connected == nil || *me.Connected {
		t.Fatalf("me after disconnecting: %+v", me)
	}
	if _, _, revokes := r.fake.Counts(); revokes < 1 {
		t.Fatalf("revokes = %d", revokes)
	}
	// Connecting again needs no new sign-in.
	r.connect(tok, "1001")
	if _, ok := r.svc.Connected("1001"); !ok {
		t.Fatal("connecting again did not work")
	}
}

func TestSigningInDoesNotConnectTwitchAndConnectingIsASeparateStep(t *testing.T) {
	r := newAcctRig(t)
	tok, _ := r.login("1001")
	var me meResponse
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", tok, "").Body.Bytes(), &me)
	if me.Kind != "twitch" || me.Connected == nil || *me.Connected {
		t.Fatalf("a fresh sign-in is already connected: %+v", me)
	}
	// Without a connection a stream cannot start, and it says what to do. (The
	// rig's stream target stands in for the real one, which asks Twitch.)
	r.keyErr = twitchauth.ErrNoAccount
	rec := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/output", tok, `{"confirmMode":"local"}`)
	if rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeTwitchReconnect {
		t.Fatalf("start without Twitch: %d %s", rec.Code, rec.Body)
	}
	r.keyErr = nil
	// Only a Twitch sign-in can connect.
	if rec := do(t, r.s, http.MethodPost, "/api/v1/me/twitch/connect", testToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("operator token connect: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/me/twitch/connect", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("connect without a credential: %d", rec.Code)
	}
	r.connect(tok, "1001")
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", tok, "").Body.Bytes(), &me)
	if me.Connected == nil || !*me.Connected {
		t.Fatalf("not connected after connecting: %+v", me)
	}
}

func TestStartExplainsWhenTwitchNeedsReconnecting(t *testing.T) {
	r := newAcctRig(t)
	tok, _ := r.login("1001")
	r.keyErr = twitchauth.ErrInvalidGrant
	rec := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/output", tok, `{"confirmMode":"local"}`)
	if rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeTwitchReconnect {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "Invalid") {
		t.Fatal("raw upstream error leaked to the page")
	}
}

func TestProvidersAndTwitchRoutesWhenSignInIsOff(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodGet, "/api/v1/auth/providers", "", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"tokenLogin":true,"twitch":false}` {
		t.Fatalf("providers: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/auth/twitch/login", "/auth/twitch/callback"} {
		if rec := do(t, s, http.MethodGet, p, testToken, ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if rec := do(t, s, http.MethodPost, "/api/v1/sessions", "", `{"code":"x"}`); rec.Code != http.StatusNotFound {
		t.Errorf("sessions: %d", rec.Code)
	}
	// A made-up session token must not authenticate.
	if rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", "lss-made-up", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestProvidersAreAPublicAnswerAndLoginIsRateLimited(t *testing.T) {
	r := newAcctRig(t)
	rec := do(t, r.s, http.MethodGet, "/api/v1/auth/providers", "", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"tokenLogin":false,"twitch":true}` {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	rec = do(t, r.s, http.MethodGet, "/auth/twitch/login", "", "")
	if rec.Code != http.StatusFound || rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("login headers: %d %v", rec.Code, rec.Header())
	}
	var last *httptest.ResponseRecorder
	for i := 0; i < 40; i++ {
		last = do(t, r.s, http.MethodGet, "/auth/twitch/login", "", "")
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("login attempts were not limited: %d", last.Code)
	}
	// The code exchange is limited the same way and answers with a problem.
	for i := 0; i < 40; i++ {
		last = do(t, r.s, http.MethodPost, "/api/v1/sessions", "", `{"code":"junk"}`)
	}
	if last.Code != http.StatusTooManyRequests || problemOf(t, last).Code != codeRateLimited {
		t.Fatalf("code exchange: %d %s", last.Code, last.Body)
	}
}

func TestCheckTwitchConnectionReadsTheKeyWithoutReturningIt(t *testing.T) {
	r := newAcctRig(t)
	tok, _ := r.loginConnected("1001")
	rec := do(t, r.s, http.MethodPost, "/api/v1/me/twitch/check", tok, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), r.fake.StreamKeyOf("1001")) || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if keyReads, _, _ := r.fake.Counts(); keyReads != 1 {
		t.Fatalf("key reads = %d", keyReads)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/me/twitch/check", testToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("admin: %d", rec.Code)
	}
	r.fake.RevokeUser("1001")
	rec = do(t, r.s, http.MethodPost, "/api/v1/me/twitch/check", tok, "")
	if rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeTwitchReconnect {
		t.Fatalf("after revoke: %d %s", rec.Code, rec.Body)
	}
}

// ------------------------------------------------------------ dock links --

func mintDock(t *testing.T, s *Server, bearer, channel string) string {
	t.Helper()
	rec := do(t, s, http.MethodPost, "/api/v1/channels/"+channel+"/dock", bearer, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("make dock link: %d %s", rec.Code, rec.Body)
	}
	var out struct{ Token string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !strings.HasPrefix(out.Token, "lsd_") {
		t.Fatalf("dock link %+v", out)
	}
	return out.Token
}

func TestDockTokenCanControlOneChannelAndNothingElse(t *testing.T) {
	r := newAcctRig(t)
	owner, _ := r.login("1001")
	dock := mintDock(t, r.s, owner, "alice")

	// What the dock page needs.
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/api/v1/me", "", http.StatusOK},
		{http.MethodGet, "/api/v1/channels/alice", "", http.StatusOK},
		{http.MethodGet, "/api/v1/channels/alice/status", "", http.StatusOK},
		{http.MethodGet, "/api/v1/system", "", http.StatusForbidden},
		{http.MethodPut, "/api/v1/channels/alice/fallback/manual", `{"active":false}`, http.StatusOK},
		{http.MethodDelete, "/api/v1/channels/alice/output", "", http.StatusNoContent},
		{http.MethodPost, "/api/v1/channels/alice/output", `{"confirmMode":"local"}`, http.StatusConflict}, // reaches the start logic (no input yet)
		{http.MethodGet, "/api/v1/channels/alice/settings", "", http.StatusOK},
		{http.MethodPost, "/api/v1/channels/alice/output/add-time", "", http.StatusConflict}, // reaches the add-time logic (no outage)
		{http.MethodPut, "/api/v1/channels/alice/settings", `{"outageLimitMinutes":15}`, http.StatusForbidden},
		// What it must not do.
		{http.MethodPost, "/api/v1/channels/alice/fallback/recording", `{"seconds":16}`, http.StatusForbidden},
		{http.MethodDelete, "/api/v1/channels/alice/fallback/recording", "", http.StatusForbidden},
		{http.MethodPost, "/api/v1/channels/alice/dock", "", http.StatusForbidden},
		{http.MethodGet, "/api/v1/channels/alice/dock", "", http.StatusForbidden},
		{http.MethodGet, "/api/v1/channels/alice/relay-key", "", http.StatusForbidden}, // a dock link cannot read the stream key of OBS
		{http.MethodPost, "/api/v1/channels/alice/relay-key", "", http.StatusForbidden},
		{http.MethodDelete, "/api/v1/me/twitch", "", http.StatusForbidden},
		{http.MethodPost, "/api/v1/me/twitch/check", "", http.StatusForbidden},
		// Other channels do not exist for it.
		{http.MethodGet, "/api/v1/channels/bob/status", "", http.StatusNotFound},
		{http.MethodGet, "/api/v1/channels/ops/status", "", http.StatusNotFound},
		{http.MethodDelete, "/api/v1/channels/bob/output", "", http.StatusNotFound},
	} {
		if rec := do(t, r.s, c.method, c.path, dock, c.body); rec.Code != c.want {
			t.Errorf("%s %s: got %d, want %d (%s)", c.method, c.path, rec.Code, c.want, rec.Body)
		}
	}
	var me meResponse
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", dock, "").Body.Bytes(), &me)
	if me.Kind != "dock" || me.ChannelID != "alice" || len(me.Scopes) != 2 {
		t.Fatalf("me = %+v", me)
	}
	var list struct{ Items []channelInfo }
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/channels", dock, "").Body.Bytes(), &list)
	if len(list.Items) != 1 || list.Items[0].ID != "alice" {
		t.Fatalf("dock channel list = %+v", list.Items)
	}
}

func TestDockLinkIsShownAgainAndCanBeReset(t *testing.T) {
	r := newAcctRig(t)
	owner, _ := r.login("1001")
	first := mintDock(t, r.s, owner, "alice")
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", first, ""); rec.Code != http.StatusOK {
		t.Fatalf("use: %d", rec.Code)
	}
	type shown struct {
		Token      *string `json:"token"`
		LastUsedAt *string `json:"lastUsedAt"`
	}
	get := func() (shown, string) {
		rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/dock", owner, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("show: %d %s", rec.Code, rec.Body)
		}
		var out shown
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out, rec.Body.String()
	}
	got, body := get()
	if got.Token == nil || *got.Token != first || got.LastUsedAt == nil {
		t.Fatalf("the same link should be shown again: %s", body)
	}
	if strings.Contains(body, `"hash"`) || strings.Contains(body, `"sealed"`) {
		t.Fatal("the response exposed the stored hash or encrypted copy")
	}

	// Resetting replaces the link: the old one stops working at once.
	second := mintDock(t, r.s, owner, "alice")
	if second == first {
		t.Fatal("a reset gave the same link")
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", first, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the replaced link still works: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", second, ""); rec.Code != http.StatusOK {
		t.Fatalf("the new link: %d", rec.Code)
	}
	if got, _ := get(); got.Token == nil || *got.Token != second {
		t.Fatal("the new link is not the one shown")
	}
	if n := len(r.s.docks.List("alice")); n != 1 {
		t.Fatalf("a streamer has %d dock links, want exactly 1", n)
	}
	// A user cannot manage the link of a channel that is not theirs; the admin can.
	if rec := do(t, r.s, http.MethodPost, "/api/v1/channels/bob/dock", owner, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("other channel: %d", rec.Code)
	}
	mintDock(t, r.s, testToken, "bob")
}

func TestTheDockLinkExistsByDefaultAndStaysTheSame(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	get := func() string {
		rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/dock", testToken, "")
		var out struct{ Token *string }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Token == nil {
			t.Fatalf("got %d %s; the link should exist without being created", rec.Code, rec.Body)
		}
		return *out.Token
	}
	first := get()
	if !strings.HasPrefix(first, "lsd_") {
		t.Fatalf("link %q", first)
	}
	if again := get(); again != first {
		t.Fatal("asking again made a different link")
	}
	if n := len(s.docks.List("dev")); n != 1 {
		t.Fatalf("%d links, want exactly 1", n)
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", first, ""); rec.Code != http.StatusOK {
		t.Fatalf("the automatic link does not work: %d", rec.Code)
	}
}

func TestDockTokensStoreAnEncryptedCopyAndSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dock-tokens.json")
	d, err := NewDockTokens(path)
	if err != nil {
		t.Fatal(err)
	}
	d.SetKey("operator-secret")
	tok, secret, err := d.Replace("dev", "1001")
	if err != nil {
		t.Fatal(err)
	}
	if raw := readFile(t, path); strings.Contains(raw, secret) {
		t.Fatal("the token itself was written to disk")
	}

	again, err := NewDockTokens(path)
	if err != nil {
		t.Fatal(err)
	}
	again.SetKey("operator-secret")
	got, ok := again.Lookup(secret)
	if !ok || got.ID != tok.ID || got.Channel != "dev" || got.OwnerID != "1001" {
		t.Fatalf("lookup after restart: %+v %v", got, ok)
	}
	if _, shown, ok := again.Reveal("dev"); !ok || shown != secret {
		t.Fatal("the link cannot be shown again after a restart")
	}
	if _, ok := again.Lookup(secret + "x"); ok {
		t.Fatal("a wrong token was accepted")
	}

	// With another operator token the stored copy cannot be read, but the link
	// itself still works (it is checked by its hash).
	other, err := NewDockTokens(path)
	if err != nil {
		t.Fatal(err)
	}
	other.SetKey("a-different-secret")
	if _, shown, ok := other.Reveal("dev"); ok || shown != "" {
		t.Fatal("the copy was readable with the wrong key")
	}
	if _, ok := other.Lookup(secret); !ok {
		t.Fatal("the link stopped working")
	}

	again.DeleteOwner("1001")
	if _, ok := again.Lookup(secret); ok {
		t.Fatal("DeleteOwner left a token behind")
	}
}
