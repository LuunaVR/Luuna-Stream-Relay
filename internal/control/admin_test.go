package control

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAdminPanelIsForAdminsOnly(t *testing.T) {
	r := newAcctRig(t)
	user, _ := r.login("1001")
	admin, _ := r.login("1004")
	dock := mintDock(t, r.s, user, "alice")
	for _, path := range []string{"/api/v1/admin/channels", "/api/v1/admin/users", "/api/v1/admin/metrics", "/api/v1/admin/sessions", "/api/v1/admin/logs"} {
		if rec := do(t, r.s, http.MethodGet, path, user, ""); rec.Code != http.StatusForbidden || problemOf(t, rec).Code != codeForbidden {
			t.Errorf("%s as a normal user: %d %s", path, rec.Code, rec.Body)
		}
		if rec := do(t, r.s, http.MethodGet, path, dock, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s with a dock token: %d", path, rec.Code)
		}
		if rec := do(t, r.s, http.MethodGet, path, admin, ""); rec.Code != http.StatusOK {
			t.Errorf("%s as an admin: %d %s", path, rec.Code, rec.Body)
		}
		if rec := do(t, r.s, http.MethodGet, path, testToken, ""); rec.Code != http.StatusOK {
			t.Errorf("%s with the operator token: %d", path, rec.Code)
		}
	}
	// The admin scope is reported, and only to admins.
	var me meResponse
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", admin, "").Body.Bytes(), &me)
	if !contains(me.Scopes, "admin") || me.Kind != "twitch" {
		t.Fatalf("admin me = %+v", me)
	}
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", user, "").Body.Bytes(), &me)
	if contains(me.Scopes, "admin") {
		t.Fatalf("a normal user was given the admin scope: %+v", me)
	}
	// An admin account reaches every channel.
	for _, id := range []string{"alice", "bob", "ops"} {
		if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/"+id+"/status", admin, ""); rec.Code != http.StatusOK {
			t.Errorf("admin on %s: %d", id, rec.Code)
		}
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestAdminListsChannelsAndUsersWithoutSecrets(t *testing.T) {
	r := newAcctRig(t)
	r.loginConnected("1001")
	admin, _ := r.loginConnected("1004")
	rec := do(t, r.s, http.MethodGet, "/api/v1/admin/channels", admin, "")
	var ch struct{ Items []adminChannel }
	_ = json.Unmarshal(rec.Body.Bytes(), &ch)
	if len(ch.Items) != 3 || ch.Items[0].ID != "alice" || ch.Items[0].OwnerUserID != "1001" || ch.Items[0].OwnerName == "" || ch.Items[0].Output != "idle" {
		t.Fatalf("channels = %s", rec.Body)
	}
	rec = do(t, r.s, http.MethodGet, "/api/v1/admin/users", admin, "")
	var us struct{ Items []adminUser }
	_ = json.Unmarshal(rec.Body.Bytes(), &us)
	byID := map[string]adminUser{}
	for _, u := range us.Items {
		byID[u.UserID] = u
	}
	if a := byID["1001"]; !a.Connected || a.Login != "alice_test" || a.DisplayName != "Alice_test" || len(a.Channels) != 1 || a.Channels[0] != "alice" || !a.HasPicture || a.Sessions != 1 || a.Admin {
		t.Fatalf("alice = %+v", a)
	}
	// Bob owns a channel but never signed in; the admin is listed as an admin.
	if b := byID["1002"]; b.Connected || len(b.Channels) != 1 {
		t.Fatalf("bob = %+v", b)
	}
	if c := byID["1004"]; !c.Admin || !c.Connected {
		t.Fatalf("carol = %+v", c)
	}
	body := rec.Body.String()
	for _, bad := range []string{"refresh", "token", "hash", "secret"} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Fatalf("the user list mentions %q: %s", bad, body)
		}
	}
}

func TestAdminCanSignUsersOutAndDisconnectThem(t *testing.T) {
	r := newAcctRig(t)
	user, _ := r.loginConnected("1001")
	admin, _ := r.login("1004")
	dock := mintDock(t, r.s, user, "alice")
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/admin/users/1001/sessions", user, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a user ended sessions: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/admin/users/1001/sessions", admin, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("sign out everywhere: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/me", user, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the user's session survived: %d", rec.Code)
	}
	if _, ok := r.svc.Connected("1001"); !ok {
		t.Fatal("signing out must keep the Twitch connection")
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", dock, ""); rec.Code != http.StatusOK {
		t.Fatal("signing out must keep dock links")
	}
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/admin/users/1001/twitch", admin, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("disconnect: %d", rec.Code)
	}
	if _, ok := r.svc.Connected("1001"); ok {
		t.Fatal("still connected")
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", dock, ""); rec.Code != http.StatusOK {
		t.Fatalf("the dock link was removed when an admin disconnected Twitch: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/admin/users/1001/twitch", admin, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second disconnect: %d", rec.Code)
	}
}

func TestAvatarIsServedByTheRelayToTheOwnerAndAdminsOnly(t *testing.T) {
	r := newAcctRig(t)
	alice, _ := r.login("1001")
	bob, _ := r.login("1002")
	admin, _ := r.login("1004")
	rec := do(t, r.s, http.MethodGet, "/api/v1/users/1001/avatar", alice, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(rec.Body.String(), "\x89PNG") {
		t.Fatalf("own avatar: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.HasPrefix(cc, "private") {
		t.Fatalf("avatar cache control %q", cc)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/users/1001/avatar", bob, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("another user's avatar: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/users/1001/avatar", admin, ""); rec.Code != http.StatusOK {
		t.Fatalf("admin on someone's avatar: %d", rec.Code)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/users/9999/avatar", admin, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown user: %d", rec.Code)
	}
	var me meResponse
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/me", alice, "").Body.Bytes(), &me)
	if me.DisplayName != "Alice_test" || me.AvatarURL != "/api/v1/users/1001/avatar" {
		t.Fatalf("me = %+v", me)
	}
}

func TestAboutIsPublicAndChannelInfoCarriesTheConnectionDetails(t *testing.T) {
	r := newAcctRig(t)
	r.s.SetAbout(AboutInfo{Version: "1.2.3", RepositoryURL: "https://example.invalid/repo"})
	rec := do(t, r.s, http.MethodGet, "/api/v1/about", "", "")
	var about map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &about)
	if rec.Code != http.StatusOK || about["version"] != "1.2.3" || about["repositoryUrl"] != "https://example.invalid/repo" || about["name"] != "Luuna Stream Relay" || about["goVersion"] == "" {
		t.Fatalf("about = %d %s", rec.Code, rec.Body)
	}
	tok, _ := r.login("1001")
	var info channelInfo
	_ = json.Unmarshal(do(t, r.s, http.MethodGet, "/api/v1/channels/alice", tok, "").Body.Bytes(), &info)
	if info.RecordingMinSeconds != 15 && info.RecordingMinSeconds != 0 {
		t.Fatalf("recording limits %+v", info)
	}
	if info.RecordingMaxSeconds != 120 {
		t.Fatalf("recording max %d", info.RecordingMaxSeconds)
	}
}
