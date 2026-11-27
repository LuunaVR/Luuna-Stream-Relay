package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/access"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// A rig with the approval list on: anyone can sign in, only the approved can use the relay.
type accessRig struct {
	*acctRig
	store *access.Store
	made  []string // the channels the provisioner made
	fail  error
}

func newAccessRig(t *testing.T) *accessRig {
	t.Helper()
	r := &accessRig{acctRig: newAcctRig(t)}
	r.allowAll = true
	st, err := access.New("")
	if err != nil {
		t.Fatal(err)
	}
	r.store = st
	r.s.SetAccess(st, provisionerFunc(func(userID, login, id string) error {
		if r.fail != nil {
			return r.fail
		}
		ch := relay.NewChannel(id, relay.Config{})
		t.Cleanup(ch.Close)
		r.made = append(r.made, id)
		return r.s.Registry().Add(id, ChannelEntry{Channel: ch, Mode: publish.ModeLocal, OwnerTwitchID: userID, KeySource: "twitch",
			Target: func() (publish.Target, error) { return publish.Target{}, nil }})
	}))
	return r
}

type provisionerFunc func(userID, login, channelID string) error

func (f provisionerFunc) Provision(userID, login, channelID string) error {
	return f(userID, login, channelID)
}

func (r *accessRig) me(token string) (int, map[string]any) {
	rec := do(r.t, r.s, http.MethodGet, "/api/v1/me", token, "")
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (r *accessRig) status(token string) string {
	_, m := r.me(token)
	a, _ := m["access"].(map[string]any)
	s, _ := a["status"].(string)
	return s
}

func (r *accessRig) ask(token string) *httptest.ResponseRecorder {
	return do(r.t, r.s, http.MethodPost, "/api/v1/access/request", token, `{"accept":true,"termsVersion":"`+TermsVersion+`"}`)
}

func (r *accessRig) decide(admin, userID, what string) *httptest.ResponseRecorder {
	return do(r.t, r.s, http.MethodPost, "/api/v1/admin/access/"+userID+"/"+what, admin, "")
}

func TestAStrangerCanSignInButOnlySeesTheirOwnAccess(t *testing.T) {
	r := newAccessRig(t)
	tok, reason := r.login("1003")
	if tok == "" {
		t.Fatalf("a stranger could not sign in: %s (they have to be able to, to ask for access)", reason)
	}
	code, m := r.me(tok)
	if code != http.StatusOK || r.status(tok) != "none" {
		t.Fatalf("me: %d %v", code, m)
	}
	if a := m["access"].(map[string]any); a["termsVersion"] != TermsVersion || a["needsTerms"] != false {
		t.Fatalf("access: %v", a)
	}
	for _, path := range []string{"/api/v1/channels", "/api/v1/channels/alice", "/api/v1/channels/alice/status", "/api/v1/admin/access", "/api/v1/admin/users"} {
		if rec := do(t, r.s, http.MethodGet, path, tok, ""); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d, a stranger must not get this", path, rec.Code)
		}
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/me/twitch/connect", tok, ""); rec.Code != http.StatusForbidden {
		t.Errorf("connecting Twitch before approval: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/access", tok, ""); rec.Code != http.StatusOK {
		t.Errorf("their own access: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/sessions/current", tok, ""); rec.Code != http.StatusNoContent {
		t.Errorf("signing out: %d", rec.Code)
	}
}

func TestAskingNeedsTheCurrentTermsAndThenAnAdminDecides(t *testing.T) {
	r := newAccessRig(t)
	tok, _ := r.login("1003")
	if rec := do(t, r.s, http.MethodPost, "/api/v1/access/request", tok, `{"accept":false,"termsVersion":"`+TermsVersion+`"}`); rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeTermsRequired {
		t.Fatalf("not accepting the terms: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/access/request", tok, `{"accept":true,"termsVersion":"1999-01-01"}`); rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeTermsChanged {
		t.Fatalf("accepting other terms: %d %s", rec.Code, rec.Body)
	}
	if rec := r.ask(tok); rec.Code != http.StatusAccepted {
		t.Fatalf("asking: %d %s", rec.Code, rec.Body)
	}
	if r.status(tok) != "pending" {
		t.Fatalf("status %q, want pending", r.status(tok))
	}
	if rec := r.ask(tok); rec.Code != http.StatusAccepted || r.store.Pending() != 1 {
		t.Fatalf("asking twice: %d, %d waiting", rec.Code, r.store.Pending())
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels", tok, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("waiting people see no channels: %d", rec.Code)
	}
	// Only an admin decides.
	if rec := r.decide(tok, "1003", "approve"); rec.Code != http.StatusForbidden {
		t.Fatalf("approving yourself: %d", rec.Code)
	}
	bob, _ := r.login("1002")
	if rec := r.decide(bob, "1003", "approve"); rec.Code != http.StatusForbidden {
		t.Fatalf("an ordinary streamer approving: %d", rec.Code)
	}
	admin, _ := r.login("1004")
	rec := do(t, r.s, http.MethodGet, "/api/v1/admin/access", admin, "")
	var list struct {
		Enabled bool `json:"enabled"`
		Waiting int  `json:"waiting"`
		Items   []struct {
			UserID       string `json:"userId"`
			Login        string `json:"login"`
			Status       string `json:"status"`
			TermsVersion string `json:"termsVersion"`
		} `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != http.StatusOK || !list.Enabled || list.Waiting != 1 || len(list.Items) != 1 || list.Items[0].UserID != "1003" || list.Items[0].Status != "pending" || list.Items[0].TermsVersion != TermsVersion {
		t.Fatalf("the admin list: %d %s", rec.Code, rec.Body)
	}
	if _, m := r.me(admin); m["pendingAccess"] != float64(1) {
		t.Fatalf("the admin should be told one person waits: %v", m["pendingAccess"])
	}

	// Approve: the channel is made from their login, and they carry on as normal.
	if rec := r.decide(admin, "1003", "approve"); rec.Code != http.StatusNoContent {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	if len(r.made) != 1 || r.made[0] != "mallory-test" {
		t.Fatalf("channels made: %v", r.made)
	}
	if r.status(tok) != "approved" {
		t.Fatalf("status %q after approval", r.status(tok))
	}
	rec = do(t, r.s, http.MethodGet, "/api/v1/channels", tok, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mallory-test"`) || strings.Contains(rec.Body.String(), `"alice"`) {
		t.Fatalf("their channels: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/mallory-test/status", tok, ""); rec.Code != http.StatusOK {
		t.Fatalf("their own channel: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", tok, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("someone else's channel: %d", rec.Code)
	}
	if got, _ := r.store.Get("1003"); got.ChannelID != "mallory-test" {
		t.Fatalf("the channel is remembered: %+v", got)
	}
	if rec := r.decide(admin, "1003", "approve"); rec.Code != http.StatusConflict {
		t.Fatalf("approving twice: %d", rec.Code)
	}
}

func TestADeclinedPersonIsToldAndCanAskAgainOnlyAfterADay(t *testing.T) {
	r := newAccessRig(t)
	tok, _ := r.login("1003")
	r.ask(tok)
	admin, _ := r.login("1004")
	if rec := r.decide(admin, "1003", "deny"); rec.Code != http.StatusNoContent {
		t.Fatalf("deny: %d", rec.Code)
	}
	_, m := r.me(tok)
	a := m["access"].(map[string]any)
	if a["status"] != "denied" || a["canAskAt"] == nil {
		t.Fatalf("a declined person: %v", a)
	}
	if rec := r.ask(tok); rec.Code != http.StatusTooManyRequests || problemOf(t, rec).Code != codeRateLimited || !strings.Contains(rec.Body.String(), "ask again after") {
		t.Fatalf("asking again at once: %d %s", rec.Code, rec.Body)
	}
	if len(r.made) != 0 {
		t.Fatalf("a channel was made for someone who was declined: %v", r.made)
	}
	// An admin can still change their mind.
	if rec := r.decide(admin, "1003", "approve"); rec.Code != http.StatusNoContent || r.status(tok) != "approved" {
		t.Fatalf("approving a declined person: %d, status %q", rec.Code, r.status(tok))
	}
}

func TestRevokingCutsEverythingOffAndApprovingAgainBringsTheChannelBack(t *testing.T) {
	r := newAccessRig(t)
	tok, _ := r.login("1003")
	r.ask(tok)
	admin, _ := r.login("1004")
	r.decide(admin, "1003", "approve")
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/mallory-test/status", tok, ""); rec.Code != http.StatusOK {
		t.Fatalf("before: %d", rec.Code)
	}
	if rec := r.decide(admin, "1003", "revoke"); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	if code, _ := r.me(tok); code != http.StatusUnauthorized {
		t.Fatalf("their sign-in should have ended: %d", code)
	}
	if r.s.Registry().Enabled("mallory-test") {
		t.Fatal("their channel is still on, OBS could still publish to it")
	}
	if _, ok := r.s.Registry().Get("mallory-test"); !ok {
		t.Fatal("their channel was deleted instead of switched off")
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/mallory-test/status", admin, ""); rec.Code != http.StatusOK {
		t.Fatalf("the admin can still see it: %d", rec.Code)
	}
	tok2, _ := r.login("1003")
	if r.status(tok2) != "revoked" {
		t.Fatalf("status %q, want revoked", r.status(tok2))
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/mallory-test/status", tok2, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a revoked person reached their channel: %d", rec.Code)
	}
	// Approved again: the same channel comes back, nothing new is made.
	if rec := r.decide(admin, "1003", "approve"); rec.Code != http.StatusNoContent {
		t.Fatalf("approve again: %d %s", rec.Code, rec.Body)
	}
	if len(r.made) != 1 || !r.s.Registry().Enabled("mallory-test") {
		t.Fatalf("made %v, enabled %v", r.made, r.s.Registry().Enabled("mallory-test"))
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/mallory-test/status", tok2, ""); rec.Code != http.StatusOK {
		t.Fatalf("after approving again: %d", rec.Code)
	}
}

func TestChangedTermsMustBeAcceptedBeforeAnythingElseWorks(t *testing.T) {
	r := newAccessRig(t)
	tok, _ := r.login("1003")
	r.ask(tok)
	admin, _ := r.login("1004")
	r.decide(admin, "1003", "approve")
	if err := r.store.AcceptTerms("1003", "1999-01-01", time.Now()); err != nil { // they accepted an older version
		t.Fatal(err)
	}
	_, m := r.me(tok)
	if a := m["access"].(map[string]any); a["status"] != "approved" || a["needsTerms"] != true {
		t.Fatalf("access: %v", a)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels", tok, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("working before accepting the new terms: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/access/terms", tok, `{"accept":true,"termsVersion":"1999-01-01"}`); rec.Code != http.StatusConflict {
		t.Fatalf("accepting the wrong version: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/access/terms", tok, `{"accept":true,"termsVersion":"`+TermsVersion+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("accepting the new terms: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels", tok, ""); rec.Code != http.StatusOK {
		t.Fatalf("after accepting: %d", rec.Code)
	}
	// Someone who was never approved cannot use the terms route to get in.
	other, _ := r.login("1001")
	_ = other
	stranger := newAccessRig(t)
	st, _ := stranger.login("1003")
	if rec := do(t, stranger.s, http.MethodPost, "/api/v1/access/terms", st, `{"accept":true,"termsVersion":"`+TermsVersion+`"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("a stranger accepting terms: %d", rec.Code)
	}
}

func TestConfiguredOwnersAndAdminsNeedNoApproval(t *testing.T) {
	r := newAccessRig(t)
	alice, _ := r.login("1001") // owns a channel in the configuration
	if r.status(alice) != "approved" {
		t.Fatalf("a configured owner: %q", r.status(alice))
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels", alice, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"alice"`) {
		t.Fatalf("their channel: %d %s", rec.Code, rec.Body)
	}
	admin, _ := r.login("1004")
	if r.status(admin) != "approved" {
		t.Fatalf("an admin: %q", r.status(admin))
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/admin/access", admin, ""); rec.Code != http.StatusOK {
		t.Fatalf("the admin list: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/admin/access", testToken, ""); rec.Code != http.StatusOK {
		t.Fatalf("the operator token: %d", rec.Code)
	}
}

func TestIfTheChannelCannotBeMadeTheRequestStaysWaiting(t *testing.T) {
	r := newAccessRig(t)
	tok, _ := r.login("1003")
	r.ask(tok)
	admin, _ := r.login("1004")
	r.fail = os.ErrPermission
	if rec := r.decide(admin, "1003", "approve"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("approve with no way to make the channel: %d", rec.Code)
	}
	if r.status(tok) != "pending" {
		t.Fatalf("status %q, want pending (nobody is approved without a channel)", r.status(tok))
	}
	r.fail = nil
	if rec := r.decide(admin, "1003", "approve"); rec.Code != http.StatusNoContent || r.status(tok) != "approved" {
		t.Fatalf("approving once it works: %d", rec.Code)
	}
}

func TestWithoutTheListEverythingWorksAsBefore(t *testing.T) {
	r := newAcctRig(t) // no approval list
	tok, _ := r.login("1001")
	rec := do(t, r.s, http.MethodGet, "/api/v1/me", tok, "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"access"`) {
		t.Fatalf("me without the list: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/access/request", tok, `{"accept":true,"termsVersion":"`+TermsVersion+`"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("asking when there is no list: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/admin/access", testToken, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("the admin list without the list: %d %s", rec.Code, rec.Body)
	}
}

func TestChannelIDsComeFromTheLogin(t *testing.T) {
	none := func(string) bool { return false }
	for _, c := range []struct{ login, user, want string }{
		{"Alice_Test", "1", "alice-test"},
		{"__weird__name__", "2", "weird-name"},
		{"日本語", "3", "u3"},
		{"", "4", "u4"},
		{strings.Repeat("a", 50), "5", strings.Repeat("a", 32)},
	} {
		if got := channelIDFor(c.login, c.user, none); got != c.want {
			t.Errorf("%q -> %q, want %q", c.login, got, c.want)
		}
	}
	if got := channelIDFor("alice", "7", func(id string) bool { return id == "alice" }); got != "u7" {
		t.Errorf("a taken id: %q", got)
	}
}

func TestTheTermsVersionInThePageMatchesTheOneTheServerWants(t *testing.T) {
	b, err := os.ReadFile("web/assets/tos.js")
	if err != nil {
		t.Skipf("no terms page yet: %v", err)
	}
	if !strings.Contains(string(b), "version: '"+TermsVersion+"'") {
		t.Fatalf("web/assets/tos.js does not carry version %s: change both together", TermsVersion)
	}
}
