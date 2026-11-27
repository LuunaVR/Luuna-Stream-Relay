package addrapprove

import (
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "addresses.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	return s, &now
}

func TestANewAddressIsARequestUntilItIsApproved(t *testing.T) {
	s, now := newStore(t)
	if got := s.Check("main", "203.0.113.7:50000", "FMLE/3.0 (compatible; obs-studio/33.0.3)"); got != Pending {
		t.Fatalf("a new address: %v", got)
	}
	*now = now.Add(2 * time.Minute)
	if got := s.Check("main", "203.0.113.7:50001", ""); got != Pending {
		t.Fatalf("asking again: %v", got)
	}
	approved, pending := s.List("main")
	if len(approved) != 0 || len(pending) != 1 || pending[0].Attempts != 2 || pending[0].Address != "203.0.113.7" || pending[0].Client == "" {
		t.Fatalf("%+v %+v", approved, pending)
	}
	if err := s.Approve("main", pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := s.Check("main", "203.0.113.7:51000", ""); got != Approved {
		t.Fatalf("after approval: %v", got)
	}
	if approved, pending = s.List("main"); len(approved) != 1 || len(pending) != 0 {
		t.Fatalf("%+v %+v", approved, pending)
	}
}

func TestAnApprovalBelongsToOneChannelOnly(t *testing.T) {
	s, _ := newStore(t)
	s.Check("alice", "203.0.113.7", "")
	_, p := s.List("alice")
	if err := s.Approve("alice", p[0].ID); err != nil {
		t.Fatal(err)
	}
	// Someone else in the same home, another channel, the same address: still has to ask.
	if got := s.Check("bob", "203.0.113.7", ""); got != Pending {
		t.Fatalf("bob from alice's address: %v", got)
	}
	if got := s.Check("alice", "203.0.113.7", ""); got != Approved {
		t.Fatalf("alice: %v", got)
	}
	if err := s.Approve("bob", p[0].ID); err != ErrNotFound {
		t.Fatalf("an id of another channel's request: %v", err)
	}
}

func TestIPv6IsComparedByItsNetworkAndMappedIPv4ByItsAddress(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":                          "203.0.113.7",
		"[::ffff:203.0.113.7]:443":             "203.0.113.7",
		"[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:1": "2001:db8:1:2::/64",
		"2001:db8:1:2:1:2:3:4":                 "2001:db8:1:2::/64",
		"fe80::1%eth0":                         "fe80::/64",
		"not an address":                       "",
		"":                                     "",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	s, _ := newStore(t)
	s.Check("main", "[2001:db8:1:2:aaaa::1]:1000", "")
	_, p := s.List("main")
	if err := s.Approve("main", p[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := s.Check("main", "[2001:db8:1:2:ffff::9]:2000", ""); got != Approved {
		t.Fatalf("another address of the same /64: %v", got)
	}
	if got := s.Check("main", "[2001:db8:1:3::1]:2000", ""); got != Pending {
		t.Fatalf("another /64: %v", got)
	}
}

func TestApprovedAddressesExpireUnusedAndRequestsAreKeptADay(t *testing.T) {
	s, now := newStore(t)
	s.Check("main", "203.0.113.7", "")
	s.Check("main", "203.0.113.8", "")
	_, p := s.List("main")
	if err := s.Approve("main", p[0].ID); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(25 * time.Hour)
	if a, p := s.List("main"); len(a) != 1 || len(p) != 0 {
		t.Fatalf("a day later: %d approved, %d requests", len(a), len(p))
	}
	// Use renews it.
	*now = now.Add(20 * 24 * time.Hour)
	if got := s.Check("main", "203.0.113.7", ""); got != Approved {
		t.Fatal(got)
	}
	*now = now.Add(20 * 24 * time.Hour)
	if got := s.Check("main", "203.0.113.7", ""); got != Approved {
		t.Fatalf("40 days after approval but used in between: %v", got)
	}
	*now = now.Add(31 * 24 * time.Hour)
	if got := s.Check("main", "203.0.113.7", ""); got != Pending {
		t.Fatalf("unused for a month: %v", got)
	}
}

func TestTheListsAreBounded(t *testing.T) {
	s, _ := newStore(t)
	for i := 1; i <= MaxPending+5; i++ {
		s.Check("main", "198.51.100."+itoa(i), "")
	}
	_, p := s.List("main")
	if len(p) != MaxPending {
		t.Fatalf("%d requests kept", len(p))
	}
	for _, e := range p {
		if err := s.Approve("main", e.ID); err != nil {
			t.Fatal(err)
		}
	}
	s.Check("main", "192.0.2.1", "")
	_, p = s.List("main")
	if err := s.Approve("main", p[0].ID); err != ErrTooMany {
		t.Fatalf("an eleventh approved address: %v", err)
	}
	if a, _ := s.List("main"); len(a) != MaxApproved {
		t.Fatalf("%d approved, want %d", len(a), MaxApproved)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

func TestARequestCanBeDeniedAndAnApprovedAddressRemoved(t *testing.T) {
	s, _ := newStore(t)
	s.Check("main", "203.0.113.7", "")
	s.Check("main", "203.0.113.8", "")
	_, p := s.List("main")
	if err := s.Remove("main", p[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("main", p[0].ID); err != ErrNotFound {
		t.Fatal(err)
	}
	if err := s.Approve("main", p[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("main", p[1].ID); err != nil {
		t.Fatal(err)
	}
	if got := s.Check("main", "203.0.113.8", ""); got != Pending {
		t.Fatalf("after removing it: %v", got)
	}
	if got := s.Check("main", "garbage", ""); got != Refused {
		t.Fatalf("garbage: %v", got)
	}
}

func TestTheListsSurviveARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "addresses.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Check("main", "203.0.113.7", "OBS")
	_, p := s.List("main")
	if err := s.Approve("main", p[0].ID); err != nil {
		t.Fatal(err)
	}
	s.Check("main", "203.0.113.9", "")
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	a, pending := s2.List("main")
	if len(a) != 1 || a[0].Address != "203.0.113.7" || len(pending) != 1 {
		t.Fatalf("%+v %+v", a, pending)
	}
	s2.Forget("main")
	if a, p := s2.List("main"); len(a)+len(p) != 0 {
		t.Fatal("forgotten channel still has addresses")
	}
}
