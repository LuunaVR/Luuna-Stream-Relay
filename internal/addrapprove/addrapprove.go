// Package addrapprove keeps the network addresses a streamer has approved to send video to
// their channel, and the addresses that asked and are waiting for an answer.
//
// The ingest address that OBS is given holds a secret (the channel's relay key), and the secret
// can end up where it should not: in a screenshot of OBS's settings, in a log file shared for
// help. A connection that knows the secret but comes from an address nobody approved is
// therefore not let in; it is recorded as a request, and the streamer approves or denies it on
// the dashboard. Two people in one home each have their own channel and their own list.
package addrapprove

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	// MaxApproved is how many addresses one channel may have approved.
	MaxApproved = 5
	// MaxPending is how many requests one channel keeps; a newer one pushes out the oldest.
	MaxPending = 5
	// ApprovedLifetime is how long an approved address stays approved without being used.
	ApprovedLifetime = 30 * 24 * time.Hour
	// PendingLifetime is how long a request waits for an answer after its last attempt.
	PendingLifetime = 24 * time.Hour
	// renewEvery is how often a use of an approved address is written to disk.
	renewEvery = time.Hour
)

var (
	// ErrNotFound means there is no such request or approved address.
	ErrNotFound = errors.New("addrapprove: not found")
	// ErrTooMany means the channel already has the most approved addresses.
	ErrTooMany = errors.New("addrapprove: too many approved addresses")
)

// Entry is one address, approved or asking.
type Entry struct {
	ID        string    `json:"id"`
	Address   string    `json:"address"`
	Client    string    `json:"client,omitempty"` // what the encoder called itself, such as an OBS version
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
	Attempts  int       `json:"attempts"` // connections seen from it (approved: since it was approved)
	Approved  time.Time `json:"approved,omitzero"`
}

type channelData struct {
	Approved []Entry `json:"approved"`
	Pending  []Entry `json:"pending"`
}

// Store is the lists of every channel. The zero value is not usable; use Open.
type Store struct {
	mu    sync.Mutex
	path  string
	now   func() time.Time
	data  map[string]*channelData
	saved time.Time
}

// Open reads the store from path (empty: kept in memory only). A missing file is an empty store.
func Open(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now, data: map[string]*channelData{}}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.data); err != nil {
		return nil, errors.New("addrapprove: the saved addresses cannot be read")
	}
	if s.data == nil {
		s.data = map[string]*channelData{}
	}
	return s, nil
}

// Normalize makes the form addresses are compared in: an IPv4 address as it is, an IPv6 address
// as its /64 network (the last 64 bits change from one connection to the next on most
// networks). It returns "" for something that is not an address.
func Normalize(remote string) string {
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ""
	}
	return p.String()
}

func idOf(channel, address string) string {
	sum := sha256.Sum256([]byte(channel + "\x00" + address))
	return hex.EncodeToString(sum[:6])
}

// Decision is what Check found.
type Decision int

const (
	// Refused: not an address, or nothing could be recorded.
	Refused Decision = iota
	// Approved: this address may send video.
	Approved
	// Pending: the address is new; it has been recorded as a request.
	Pending
)

// Check says whether a connection from remote may send video to the channel. An approved
// address is renewed. Any other address is recorded as a request (or its request is updated),
// and the answer is Pending.
func (s *Store) Check(channel, remote, client string) Decision {
	addr := Normalize(remote)
	if addr == "" {
		return Refused
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cd := s.chanLocked(channel)
	s.expireLocked(cd, now)
	for i := range cd.Approved {
		if e := &cd.Approved[i]; e.Address == addr {
			e.Attempts++
			if client != "" {
				e.Client = client
			}
			if now.Sub(e.LastSeen) >= renewEvery {
				e.LastSeen = now
				s.saveLocked(now)
			} else {
				e.LastSeen = now
			}
			return Approved
		}
	}
	for i := range cd.Pending {
		if e := &cd.Pending[i]; e.Address == addr {
			e.Attempts++
			e.LastSeen = now
			if client != "" {
				e.Client = client
			}
			s.saveLocked(now)
			return Pending
		}
	}
	cd.Pending = append(cd.Pending, Entry{ID: idOf(channel, addr), Address: addr, Client: client, FirstSeen: now, LastSeen: now, Attempts: 1})
	if len(cd.Pending) > MaxPending {
		cd.Pending = cd.Pending[len(cd.Pending)-MaxPending:]
	}
	s.saveLocked(now)
	return Pending
}

// List returns a channel's approved addresses and waiting requests, newest use first.
func (s *Store) List(channel string) (approved, pending []Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cd := s.chanLocked(channel)
	s.expireLocked(cd, s.now())
	approved = append([]Entry(nil), cd.Approved...)
	pending = append([]Entry(nil), cd.Pending...)
	for _, l := range [][]Entry{approved, pending} {
		sort.Slice(l, func(i, j int) bool { return l[i].LastSeen.After(l[j].LastSeen) })
	}
	return approved, pending
}

// PendingCount is the number of requests waiting for an answer.
func (s *Store) PendingCount(channel string) int {
	_, p := s.List(channel)
	return len(p)
}

// Approve moves a request to the approved addresses.
func (s *Store) Approve(channel, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cd := s.chanLocked(channel)
	s.expireLocked(cd, now)
	for i, e := range cd.Pending {
		if e.ID != id {
			continue
		}
		if len(cd.Approved) >= MaxApproved {
			return ErrTooMany
		}
		e.Approved, e.Attempts = now, 0
		cd.Approved = append(cd.Approved, e)
		cd.Pending = append(cd.Pending[:i], cd.Pending[i+1:]...)
		s.saveLocked(now)
		return nil
	}
	return ErrNotFound
}

// Remove denies a request or takes an address away from the approved ones.
func (s *Store) Remove(channel, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cd := s.chanLocked(channel)
	for _, l := range []*[]Entry{&cd.Pending, &cd.Approved} {
		for i, e := range *l {
			if e.ID == id {
				*l = append((*l)[:i], (*l)[i+1:]...)
				s.saveLocked(s.now())
				return nil
			}
		}
	}
	return ErrNotFound
}

// Forget drops everything kept for a channel (it was removed).
func (s *Store) Forget(channel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[channel]; ok {
		delete(s.data, channel)
		s.saveLocked(s.now())
	}
}

func (s *Store) chanLocked(channel string) *channelData {
	cd := s.data[channel]
	if cd == nil {
		cd = &channelData{}
		s.data[channel] = cd
	}
	return cd
}

func (s *Store) expireLocked(cd *channelData, now time.Time) {
	keep := func(l []Entry, life time.Duration) []Entry {
		out := l[:0]
		for _, e := range l {
			if now.Sub(e.LastSeen) < life {
				out = append(out, e)
			}
		}
		return out
	}
	cd.Approved = keep(cd.Approved, ApprovedLifetime)
	cd.Pending = keep(cd.Pending, PendingLifetime)
}

func (s *Store) saveLocked(now time.Time) {
	s.saved = now
	if s.path == "" {
		return
	}
	b, err := json.Marshal(s.data)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) != nil {
		return
	}
	if os.Rename(tmp, s.path) != nil {
		_ = os.Remove(tmp)
	}
}
