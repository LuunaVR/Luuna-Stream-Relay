// Package access keeps the list of who may use the relay: people ask for access, accept
// the terms, and an admin approves or declines. Records are saved in a JSON file.
package access

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Status is where a person stands.
type Status string

const (
	Pending  Status = "pending"
	Approved Status = "approved"
	Denied   Status = "denied"
	Revoked  Status = "revoked"
)

// RequestCooldown is how long a declined or revoked person waits before asking again.
const RequestCooldown = 24 * time.Hour

var (
	// ErrApproved means the person already has access.
	ErrApproved = errors.New("access: already approved")
	// ErrTooSoon means a declined or revoked person asked again before the cooldown ended.
	ErrTooSoon = errors.New("access: asked again too soon")
	// ErrNeedsTerms means the terms were not accepted.
	ErrNeedsTerms = errors.New("access: the terms were not accepted")
	// ErrUnknown means there is no such person.
	ErrUnknown = errors.New("access: unknown user")
	// ErrNotPending means a decision was made about someone who is not waiting.
	ErrNotPending = errors.New("access: nothing to decide")
)

// Record is one person.
type Record struct {
	UserID      string `json:"userId"`
	Login       string `json:"login"`
	DisplayName string `json:"displayName"`
	Status      Status `json:"status"`
	// ChannelID is the channel made for them when they were approved.
	ChannelID   string    `json:"channelId,omitempty"`
	RequestedAt time.Time `json:"requestedAt"`
	Requests    int       `json:"requests"`
	DecidedAt   time.Time `json:"decidedAt,omitempty"`
	DecidedBy   string    `json:"decidedBy,omitempty"`
	// TermsVersion is the version of the terms they last accepted, and when.
	TermsVersion    string    `json:"termsVersion,omitempty"`
	TermsAcceptedAt time.Time `json:"termsAcceptedAt,omitempty"`
}

// Store is the list, saved to a file (or kept in memory if the path is empty).
type Store struct {
	path string
	mu   sync.Mutex
	recs map[string]*Record
}

// New loads the list from path (a missing file is an empty list).
func New(path string) (*Store, error) {
	s := &Store{path: path, recs: map[string]*Record{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	var list []Record
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, errors.New("access: the list is damaged: " + err.Error())
	}
	for i := range list {
		r := list[i]
		s.recs[r.UserID] = &r
	}
	return s, nil
}

func (s *Store) save() error {
	if s.path == "" {
		return nil
	}
	list := make([]Record, 0, len(s.recs))
	for _, r := range s.recs {
		list = append(list, *r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UserID < list[j].UserID })
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Get returns a person's record.
func (s *Store) Get(userID string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[userID]
	if !ok {
		return Record{}, false
	}
	return *r, true
}

// Request records that a person asked for access and accepted the terms. Asking
// again while waiting changes nothing; a declined or revoked person has to wait
// RequestCooldown.
func (s *Store) Request(userID, login, displayName, termsVersion string, now time.Time) (Record, error) {
	if strings.TrimSpace(termsVersion) == "" {
		return Record{}, ErrNeedsTerms
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[userID]
	switch {
	case ok && r.Status == Approved:
		return *r, ErrApproved
	case ok && r.Status == Pending:
		r.Login, r.DisplayName = login, displayName
		return *r, s.save()
	case ok && now.Sub(r.DecidedAt) < RequestCooldown:
		return *r, ErrTooSoon
	}
	if !ok {
		r = &Record{UserID: userID}
		s.recs[userID] = r
	}
	r.Login, r.DisplayName = login, displayName
	r.Status, r.RequestedAt, r.Requests = Pending, now, r.Requests+1
	r.DecidedAt, r.DecidedBy = time.Time{}, ""
	r.TermsVersion, r.TermsAcceptedAt = termsVersion, now
	return *r, s.save()
}

// Decide approves or declines a waiting request, or revokes an approval.
func (s *Store) Decide(userID string, to Status, by string, now time.Time) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[userID]
	if !ok {
		return Record{}, ErrUnknown
	}
	switch to {
	case Approved, Denied:
		if r.Status != Pending && !(to == Approved && (r.Status == Revoked || r.Status == Denied)) {
			return *r, ErrNotPending
		}
	case Revoked:
		if r.Status != Approved {
			return *r, ErrNotPending
		}
	default:
		return *r, errors.New("access: not a decision")
	}
	r.Status, r.DecidedAt, r.DecidedBy = to, now, by
	return *r, s.save()
}

// AcceptTerms records that an approved person accepted a (newer) version of the terms.
func (s *Store) AcceptTerms(userID, termsVersion string, now time.Time) error {
	if strings.TrimSpace(termsVersion) == "" {
		return ErrNeedsTerms
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[userID]
	if !ok {
		return ErrUnknown
	}
	r.TermsVersion, r.TermsAcceptedAt = termsVersion, now
	return s.save()
}

// SetChannel remembers the channel made for a person.
func (s *Store) SetChannel(userID, channelID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[userID]
	if !ok {
		return ErrUnknown
	}
	r.ChannelID = channelID
	return s.save()
}

// List returns everyone: the people waiting first (oldest request first), then the rest by name.
func (s *Store) List() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, 0, len(s.recs))
	for _, r := range s.recs {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Status == Pending) != (b.Status == Pending) {
			return a.Status == Pending
		}
		if a.Status == Pending {
			return a.RequestedAt.Before(b.RequestedAt)
		}
		return strings.ToLower(a.DisplayName+a.Login) < strings.ToLower(b.DisplayName+b.Login)
	})
	return out
}

// Pending is how many people are waiting.
func (s *Store) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.recs {
		if r.Status == Pending {
			n++
		}
	}
	return n
}
