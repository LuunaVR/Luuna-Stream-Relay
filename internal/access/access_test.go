package access

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

func TestAPersonAsksIsApprovedAndTheListSurvivesARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.json")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("42"); ok {
		t.Fatal("a stranger is on the list")
	}
	r, err := s.Request("42", "alice", "Alice", "v1", t0)
	if err != nil || r.Status != Pending || r.Requests != 1 || r.TermsVersion != "v1" || !r.TermsAcceptedAt.Equal(t0) {
		t.Fatalf("request: %+v %v", r, err)
	}
	if s.Pending() != 1 {
		t.Fatalf("%d waiting", s.Pending())
	}
	r, err = s.Decide("42", Approved, "admin1", t0.Add(time.Hour))
	if err != nil || r.Status != Approved || r.DecidedBy != "admin1" {
		t.Fatalf("approve: %+v %v", r, err)
	}
	if err := s.SetChannel("42", "alice"); err != nil {
		t.Fatal(err)
	}
	again, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := again.Get("42")
	if !ok || got.Status != Approved || got.ChannelID != "alice" || got.DisplayName != "Alice" || got.TermsVersion != "v1" {
		t.Fatalf("after a restart: %+v %v", got, ok)
	}
	if st, _ := os.Stat(path); st.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Fatalf("the list is readable by others: %v", st.Mode())
	}
}

func TestAskingNeedsTheTermsAndAskingTwiceChangesNothing(t *testing.T) {
	s, _ := New("")
	if _, err := s.Request("1", "a", "A", "", t0); !errors.Is(err, ErrNeedsTerms) {
		t.Fatalf("without terms: %v", err)
	}
	if _, err := s.Request("1", "a", "A", "v1", t0); err != nil {
		t.Fatal(err)
	}
	r, err := s.Request("1", "a2", "A Two", "v1", t0.Add(time.Hour))
	if err != nil || r.Requests != 1 || !r.RequestedAt.Equal(t0) || r.Login != "a2" {
		t.Fatalf("a second ask while waiting: %+v %v (the place in the line is kept, the name is refreshed)", r, err)
	}
	if _, err := s.Decide("1", Approved, "x", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Request("1", "a", "A", "v1", t0.Add(time.Hour)); !errors.Is(err, ErrApproved) {
		t.Fatalf("an approved person asking: %v", err)
	}
}

func TestDecliningAndRevokingHaveACooldownBeforeAskingAgain(t *testing.T) {
	s, _ := New("")
	_, _ = s.Request("1", "a", "A", "v1", t0)
	if _, err := s.Decide("1", Denied, "x", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Request("1", "a", "A", "v1", t0.Add(2*time.Hour)); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("asking again after two hours: %v", err)
	}
	r, err := s.Request("1", "a", "A", "v1", t0.Add(RequestCooldown+time.Hour))
	if err != nil || r.Status != Pending || r.Requests != 2 || r.DecidedBy != "" {
		t.Fatalf("asking again after the cooldown: %+v %v", r, err)
	}
	_, _ = s.Decide("1", Approved, "x", t0.Add(RequestCooldown+2*time.Hour))
	if _, err := s.Decide("1", Revoked, "x", t0.Add(RequestCooldown+3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Request("1", "a", "A", "v2", t0.Add(RequestCooldown+4*time.Hour)); !errors.Is(err, ErrTooSoon) {
		t.Fatalf("asking again right after a revoke: %v", err)
	}
}

func TestOnlyTheRightDecisionsAreAllowed(t *testing.T) {
	s, _ := New("")
	if _, err := s.Decide("9", Approved, "x", t0); !errors.Is(err, ErrUnknown) {
		t.Fatalf("an unknown person: %v", err)
	}
	_, _ = s.Request("1", "a", "A", "v1", t0)
	if _, err := s.Decide("1", Revoked, "x", t0); !errors.Is(err, ErrNotPending) {
		t.Fatalf("revoking someone who is only waiting: %v", err)
	}
	if _, err := s.Decide("1", Status("maybe"), "x", t0); err == nil {
		t.Fatal("an invented decision was accepted")
	}
	_, _ = s.Decide("1", Approved, "x", t0)
	if _, err := s.Decide("1", Denied, "x", t0); !errors.Is(err, ErrNotPending) {
		t.Fatalf("declining someone already approved: %v", err)
	}
	// A declined person can still be approved later by an admin (they changed their mind).
	_, _ = s.Request("2", "b", "B", "v1", t0)
	_, _ = s.Decide("2", Denied, "x", t0)
	if r, err := s.Decide("2", Approved, "x", t0); err != nil || r.Status != Approved {
		t.Fatalf("approving after declining: %+v %v", r, err)
	}
}

func TestListPutsTheWaitingFirstOldestFirst(t *testing.T) {
	s, _ := New("")
	_, _ = s.Request("3", "c", "Carol", "v1", t0.Add(2*time.Hour))
	_, _ = s.Request("1", "a", "Alice", "v1", t0)
	_, _ = s.Request("2", "b", "Bob", "v1", t0.Add(time.Hour))
	_, _ = s.Decide("1", Approved, "x", t0)
	got := s.List()
	if len(got) != 3 || got[0].UserID != "2" || got[1].UserID != "3" || got[2].UserID != "1" {
		t.Fatalf("order: %v %v %v", got[0].UserID, got[1].UserID, got[2].UserID)
	}
}

func TestNewTermsCanBeAcceptedLater(t *testing.T) {
	s, _ := New("")
	_, _ = s.Request("1", "a", "A", "v1", t0)
	if err := s.AcceptTerms("1", "v2", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get("1"); r.TermsVersion != "v2" || !r.TermsAcceptedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("%+v", r)
	}
	if err := s.AcceptTerms("1", "", t0); !errors.Is(err, ErrNeedsTerms) {
		t.Fatalf("empty version: %v", err)
	}
	if err := s.AcceptTerms("9", "v2", t0); !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestADamagedListIsAnErrorNotAnEmptyList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.json")
	_ = os.WriteFile(path, []byte("{not json"), 0o600)
	if _, err := New(path); err == nil {
		t.Fatal("a damaged list was read as empty, which would drop everyone's access")
	}
}
