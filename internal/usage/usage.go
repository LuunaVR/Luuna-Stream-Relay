// Package usage keeps a record of every finished stream session so an admin can
// see who used how much, over which period: stream hours, data in and out, time
// on the fallback. One JSON line per session, in a file in the data directory.
//
// A session belongs to the period in which it ended. A session in progress when
// the relay stops is not recorded (the relay does not guess when it ended).
package usage

import (
	"bufio"
	"encoding/json"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// maxRecords bounds the memory the store uses: the newest sessions are kept.
const maxRecords = 50000

// Record is one finished session.
type Record struct {
	Channel             string     `json:"channel"`
	Mode                string     `json:"mode"`
	Started             time.Time  `json:"started"`
	LiveAt              *time.Time `json:"liveAt,omitempty"`
	Ended               time.Time  `json:"ended"`
	Reason              string     `json:"reason"`
	LiveSeconds         float64    `json:"liveSeconds"`
	InBytes             uint64     `json:"inBytes"`
	OutBytes            uint64     `json:"outBytes"`
	FallbackSeconds     float64    `json:"fallbackSeconds"`
	FallbackActivations uint64     `json:"fallbackActivations"`
}

// Totals add up sessions.
type Totals struct {
	Sessions            int     `json:"sessions"`
	LiveSeconds         float64 `json:"liveSeconds"`
	FallbackSeconds     float64 `json:"fallbackSeconds"`
	InBytes             uint64  `json:"inBytes"`
	OutBytes            uint64  `json:"outBytes"`
	FallbackActivations uint64  `json:"fallbackActivations"`
	LongestSeconds      float64 `json:"longestSeconds"`
}

func (t *Totals) add(r Record) {
	t.Sessions++
	t.LiveSeconds += r.LiveSeconds
	t.FallbackSeconds += r.FallbackSeconds
	t.InBytes += r.InBytes
	t.OutBytes += r.OutBytes
	t.FallbackActivations += r.FallbackActivations
	t.LongestSeconds = max(t.LongestSeconds, r.LiveSeconds)
}

// ChannelUsage is one channel's totals.
type ChannelUsage struct {
	Channel   string     `json:"channel"`
	LastEnded *time.Time `json:"lastEnded,omitempty"`
	Totals
}

// Day is one calendar day (UTC).
type Day struct {
	Date        string  `json:"date"` // YYYY-MM-DD
	Sessions    int     `json:"sessions"`
	LiveSeconds float64 `json:"liveSeconds"`
	OutBytes    uint64  `json:"outBytes"`
}

// Summary is everything the admin view needs for a period.
type Summary struct {
	From     time.Time      `json:"from"`
	To       time.Time      `json:"to"`
	Totals   Totals         `json:"totals"`
	Channels []ChannelUsage `json:"channels"`
	Daily    []Day          `json:"daily"`
}

// Store is the set of finished sessions.
type Store struct {
	mu   sync.Mutex
	path string
	recs []Record
	f    *os.File
}

// New opens the usage file (an empty path keeps the records in memory only).
// Lines that cannot be read are skipped.
func New(path string) (*Store, error) {
	s := &Store{path: path}
	if path == "" {
		return s, nil
	}
	if f, err := os.Open(path); err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var r Record
			if json.Unmarshal(sc.Bytes(), &r) == nil && !r.Ended.IsZero() {
				s.recs = append(s.recs, r)
			}
		}
		f.Close()
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if len(s.recs) > maxRecords {
		s.recs = s.recs[len(s.recs)-maxRecords:]
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	s.f = f
	return s, nil
}

// Close closes the file.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	err := s.f.Close()
	s.f = nil
	return err
}

// Add records a finished session.
func (s *Store) Add(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, r)
	if len(s.recs) > maxRecords {
		s.recs = s.recs[len(s.recs)-maxRecords:]
	}
	if s.f == nil {
		return nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.f.Write(append(b, '\n'))
	return err
}

// SessionEnded makes the store a relay.UsageSink.
func (s *Store) SessionEnded(r relay.SessionRecord) {
	rec := Record{
		Channel: r.Channel, Mode: string(r.Mode), Started: r.Started.UTC(), Ended: r.Ended.UTC(), Reason: r.Reason,
		LiveSeconds: r.LiveSeconds(), InBytes: r.InBytes, OutBytes: r.OutBytes,
		FallbackSeconds: r.FallbackSeconds, FallbackActivations: r.FallbackActivations,
	}
	if !r.LiveAt.IsZero() {
		t := r.LiveAt.UTC()
		rec.LiveAt = &t
	}
	_ = s.Add(rec)
}

// Recent returns the newest sessions first, at most limit of them, optionally
// only one channel's (channel "" means every channel).
func (s *Store) Recent(channel string, limit int) []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for i := len(s.recs) - 1; i >= 0 && len(out) < limit; i-- {
		if channel == "" || s.recs[i].Channel == channel {
			out = append(out, s.recs[i])
		}
	}
	return out
}

// Summarize adds up the sessions that ended in [from, to]. A zero from means
// "from the beginning".
func (s *Store) Summarize(from, to time.Time) Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := Summary{From: from, To: to, Channels: []ChannelUsage{}, Daily: []Day{}}
	by := map[string]*ChannelUsage{}
	days := map[string]*Day{}
	first := to
	for _, r := range s.recs {
		if (!from.IsZero() && r.Ended.Before(from)) || r.Ended.After(to) {
			continue
		}
		sum.Totals.add(r)
		cu := by[r.Channel]
		if cu == nil {
			cu = &ChannelUsage{Channel: r.Channel}
			by[r.Channel] = cu
		}
		cu.add(r)
		if cu.LastEnded == nil || r.Ended.After(*cu.LastEnded) {
			e := r.Ended
			cu.LastEnded = &e
		}
		key := r.Ended.UTC().Format("2006-01-02")
		d := days[key]
		if d == nil {
			d = &Day{Date: key}
			days[key] = d
		}
		d.Sessions++
		d.LiveSeconds += r.LiveSeconds
		d.OutBytes += r.OutBytes
		if r.Ended.Before(first) {
			first = r.Ended
		}
	}
	for _, cu := range by {
		sum.Channels = append(sum.Channels, *cu)
	}
	sort.Slice(sum.Channels, func(i, j int) bool {
		if sum.Channels[i].LiveSeconds != sum.Channels[j].LiveSeconds {
			return sum.Channels[i].LiveSeconds > sum.Channels[j].LiveSeconds
		}
		return sum.Channels[i].Channel < sum.Channels[j].Channel
	})
	// Every day of the period, so quiet days show as empty bars: the period's
	// start (or the first session, for "from the beginning") up to today.
	start := from
	if start.IsZero() {
		start = first
	}
	for d := time.Date(start.UTC().Year(), start.UTC().Month(), start.UTC().Day(), 0, 0, 0, 0, time.UTC); !d.After(to.UTC()); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		if day := days[key]; day != nil {
			sum.Daily = append(sum.Daily, *day)
		} else {
			sum.Daily = append(sum.Daily, Day{Date: key})
		}
		if len(sum.Daily) >= 400 {
			break
		}
	}
	return sum
}
