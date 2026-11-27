package control

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/addrapprove"
)

func addressRig(t *testing.T) (*acctRig, *addrapprove.Store) {
	t.Helper()
	r := newAcctRig(t)
	st, err := addrapprove.Open("")
	if err != nil {
		t.Fatal(err)
	}
	r.s.SetAddresses(st)
	return r, st
}

func readAddresses(t *testing.T, r *acctRig, token, channel string) addressList {
	t.Helper()
	rec := do(t, r.s, http.MethodGet, "/api/v1/channels/"+channel+"/addresses", token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var out addressList
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTheOwnerSeesApprovesAndRemovesAddresses(t *testing.T) {
	r, st := addressRig(t)
	owner, _ := r.login("1001")
	st.Check("alice", "203.0.113.7:5000", "FMLE/3.0 (compatible; obs-studio/33.0.3)")
	st.Check("alice", "192.0.2.1:5000", "") // httptest's own address: "you"

	l := readAddresses(t, r, owner, "alice")
	if !l.Required || len(l.Approved) != 0 || len(l.Pending) != 2 || l.MaxApproved != addrapprove.MaxApproved {
		t.Fatalf("%+v", l)
	}
	var other, mine addressView
	for _, p := range l.Pending {
		if p.You {
			mine = p
		} else {
			other = p
		}
	}
	if other.Address != "203.0.113.7" || other.Client == "" || other.Attempts != 1 || mine.Address != "192.0.2.1" {
		t.Fatalf("the requests: %+v %+v", other, mine)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/status", owner, ""); rec.Code != http.StatusOK || !jsonHas(rec.Body.Bytes(), "pendingAddresses", 2) {
		t.Fatalf("the status does not count the requests: %s", rec.Body)
	}

	rec := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/addresses/"+other.ID+"/approve", owner, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	l = readAddresses(t, r, owner, "alice")
	if len(l.Approved) != 1 || len(l.Pending) != 1 || l.Approved[0].Approved == nil {
		t.Fatalf("after approving: %+v", l)
	}
	if rec = do(t, r.s, http.MethodDelete, "/api/v1/channels/alice/addresses/"+mine.ID, owner, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("deny: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, r.s, http.MethodDelete, "/api/v1/channels/alice/addresses/"+other.ID, owner, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
	if rec = do(t, r.s, http.MethodDelete, "/api/v1/channels/alice/addresses/"+other.ID, owner, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("removing again: %d", rec.Code)
	}
	if l = readAddresses(t, r, owner, "alice"); len(l.Approved)+len(l.Pending) != 0 {
		t.Fatalf("%+v", l)
	}
}

func jsonHas(b []byte, key string, want float64) bool {
	var m map[string]any
	return json.Unmarshal(b, &m) == nil && m[key] == want
}

func TestAddressesBelongToTheirChannelOnly(t *testing.T) {
	r, st := addressRig(t)
	alice, _ := r.login("1001")
	bob, _ := r.login("1002")
	admin, _ := r.login("1004")
	dock := mintDock(t, r.s, alice, "alice")
	st.Check("alice", "203.0.113.7", "")
	_, p := st.List("alice")
	id := p[0].ID

	for name, c := range map[string]struct {
		token, method, path string
		want                int
	}{
		"nobody, list":                  {"", http.MethodGet, "/api/v1/channels/alice/addresses", http.StatusUnauthorized},
		"another streamer, list":        {bob, http.MethodGet, "/api/v1/channels/alice/addresses", http.StatusNotFound},
		"another streamer, approve":     {bob, http.MethodPost, "/api/v1/channels/alice/addresses/" + id + "/approve", http.StatusNotFound},
		"another streamer, remove":      {bob, http.MethodDelete, "/api/v1/channels/alice/addresses/" + id, http.StatusNotFound},
		"alice's dock, bob's list":      {dock, http.MethodGet, "/api/v1/channels/bob/addresses", http.StatusNotFound},
		"alice's dock, bob's request":   {dock, http.MethodPost, "/api/v1/channels/bob/addresses/" + id + "/approve", http.StatusNotFound},
		"the owner, a request of bob's": {alice, http.MethodPost, "/api/v1/channels/alice/addresses/ffffffffffff/approve", http.StatusNotFound},
	} {
		if rec := do(t, r.s, c.method, c.path, c.token, ""); rec.Code != c.want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, c.want)
		}
	}
	if l := readAddresses(t, r, alice, "alice"); len(l.Pending) != 1 {
		t.Fatalf("a refused request changed the list: %+v", l)
	}
	// An administrator can.
	if rec := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/addresses/"+id+"/approve", admin, ""); rec.Code != http.StatusOK {
		t.Fatalf("admin approve: %d %s", rec.Code, rec.Body)
	}
}

func TestTooManyApprovedAddressesAreRefused(t *testing.T) {
	r, st := addressRig(t)
	owner, _ := r.login("1001")
	for i := 1; i <= addrapprove.MaxApproved+1; i++ {
		st.Check("alice", "198.51.100."+strconv.Itoa(i), "")
	}
	_, p := st.List("alice")
	for i, e := range p {
		rec := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/addresses/"+e.ID+"/approve", owner, "")
		if i < addrapprove.MaxApproved && rec.Code != http.StatusOK {
			t.Fatalf("approval %d: %d", i, rec.Code)
		}
		if i == addrapprove.MaxApproved && (rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeTooManyAddresses) {
			t.Fatalf("one too many: %d %s", rec.Code, rec.Body)
		}
	}
}

func TestWithoutApprovalTheListIsEmptyAndNothingCanBeApproved(t *testing.T) {
	r := newAcctRig(t)
	owner, _ := r.login("1001")
	l := readAddresses(t, r, owner, "alice")
	if l.Required || len(l.Approved)+len(l.Pending) != 0 {
		t.Fatalf("%+v", l)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/addresses/abc/approve", owner, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
}

// The dock answers a request for its own channel, so it can be done from inside OBS.
func TestTheDockAnswersRequestsForItsOwnChannel(t *testing.T) {
	r, st := addressRig(t)
	alice, _ := r.login("1001")
	dock := mintDock(t, r.s, alice, "alice")
	st.Check("alice", "203.0.113.7", "")
	st.Check("alice", "203.0.113.8", "")
	l := readAddresses(t, r, dock, "alice")
	if len(l.Pending) != 2 {
		t.Fatalf("the dock sees %+v", l)
	}
	if rec := do(t, r.s, http.MethodPost, "/api/v1/channels/alice/addresses/"+l.Pending[0].ID+"/approve", dock, ""); rec.Code != http.StatusOK {
		t.Fatalf("approve from the dock: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, r.s, http.MethodDelete, "/api/v1/channels/alice/addresses/"+l.Pending[1].ID, dock, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("deny from the dock: %d %s", rec.Code, rec.Body)
	}
	if l = readAddresses(t, r, alice, "alice"); len(l.Approved) != 1 || len(l.Pending) != 0 {
		t.Fatalf("%+v", l)
	}
	// What a dock still cannot do: read the relay key or the dock link.
	if rec := do(t, r.s, http.MethodGet, "/api/v1/channels/alice/relay-key", dock, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("the dock read the relay key: %d", rec.Code)
	}
}
