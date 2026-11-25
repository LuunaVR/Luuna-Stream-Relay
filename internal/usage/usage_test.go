package usage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

var base = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func rec(channel string, endedAgo time.Duration, live float64, in, out uint64) Record {
	ended := base.Add(-endedAgo)
	return Record{Channel: channel, Mode: "private-test", Started: ended.Add(-time.Duration(live) * time.Second), Ended: ended,
		Reason: "stopped by user", LiveSeconds: live, InBytes: in, OutBytes: out}
}

func TestPeriodsAddUpPerStreamerAndPerDay(t *testing.T) {
	s, _ := New("")
	for _, r := range []Record{
		rec("alice", 2*time.Hour, 3600, 100, 90),           // today
		rec("alice", 26*time.Hour, 7200, 200, 180),         // yesterday
		rec("bob", 3*time.Hour, 1800, 50, 45),              // today
		rec("alice", 10*24*time.Hour, 3600, 1000, 900),     // 10 days ago
		rec("alice", 60*24*time.Hour, 36000, 99999, 99999), // long ago
	} {
		r.FallbackSeconds, r.FallbackActivations = 60, 2
		if err := s.Add(r); err != nil {
			t.Fatal(err)
		}
	}

	day := s.Summarize(base.Add(-24*time.Hour), base)
	if day.Totals.Sessions != 2 || day.Totals.LiveSeconds != 5400 || day.Totals.InBytes != 150 || day.Totals.OutBytes != 135 {
		t.Fatalf("last 24 h: %+v", day.Totals)
	}
	week := s.Summarize(base.Add(-7*24*time.Hour), base)
	if week.Totals.Sessions != 3 || week.Totals.LiveSeconds != 12600 || week.Totals.LongestSeconds != 7200 {
		t.Fatalf("last 7 d: %+v", week.Totals)
	}
	if week.Totals.FallbackSeconds != 180 || week.Totals.FallbackActivations != 6 {
		t.Fatalf("fallback totals: %+v", week.Totals)
	}
	if len(week.Channels) != 2 || week.Channels[0].Channel != "alice" || week.Channels[0].Sessions != 2 || week.Channels[0].LiveSeconds != 10800 || week.Channels[1].Channel != "bob" {
		t.Fatalf("per streamer (busiest first): %+v", week.Channels)
	}
	if week.Channels[0].LastEnded == nil || !week.Channels[0].LastEnded.Equal(base.Add(-2*time.Hour)) {
		t.Fatalf("last stream of alice: %v", week.Channels[0].LastEnded)
	}
	all := s.Summarize(time.Time{}, base)
	if all.Totals.Sessions != 5 || all.Totals.OutBytes != 90+180+45+900+99999 {
		t.Fatalf("everything: %+v", all.Totals)
	}

	// Seven daily bars for the week (quiet days are empty, not missing).
	if len(week.Daily) != 8 || week.Daily[0].Date != "2026-11-13" || week.Daily[len(week.Daily)-1].Date != "2026-11-20" {
		t.Fatalf("days: %+v", week.Daily)
	}
	var today Day
	for _, d := range week.Daily {
		if d.Date == "2026-11-20" {
			today = d
		}
	}
	if today.Sessions != 2 || today.LiveSeconds != 5400 {
		t.Fatalf("today: %+v", today)
	}
	for _, d := range week.Daily {
		if d.Date == "2026-11-14" && (d.Sessions != 0 || d.LiveSeconds != 0) {
			t.Fatalf("a quiet day has numbers: %+v", d)
		}
	}
}

func TestRecentSessionsAreNewestFirstAndCanBeFiltered(t *testing.T) {
	s, _ := New("")
	for i := 0; i < 5; i++ {
		_ = s.Add(rec("alice", time.Duration(5-i)*time.Hour, 60, 1, 1))
		_ = s.Add(rec("bob", time.Duration(5-i)*time.Hour-time.Minute, 60, 1, 1))
	}
	got := s.Recent("", 3)
	if len(got) != 3 || got[0].Channel != "bob" || !got[0].Ended.After(got[1].Ended) {
		t.Fatalf("recent: %+v", got)
	}
	alice := s.Recent("alice", 10)
	if len(alice) != 5 {
		t.Fatalf("alice: %d", len(alice))
	}
	for _, r := range alice {
		if r.Channel != "alice" {
			t.Fatalf("a filter let %s through", r.Channel)
		}
	}
}

func TestSessionsSurviveARestartAndDamagedLinesAreSkipped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.jsonl")
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Add(rec("alice", time.Hour, 600, 10, 9))
	_ = s.Add(rec("bob", 2*time.Hour, 300, 5, 4))
	s.Close()

	// A half-written line (a crash mid-write) must not lose the others.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString("{\"channel\":\"carol\",\"ended\":\n")
	f.Close()

	again, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if got := again.Summarize(time.Time{}, base); got.Totals.Sessions != 2 || got.Totals.LiveSeconds != 900 {
		t.Fatalf("after a restart: %+v", got.Totals)
	}
	_ = again.Add(rec("alice", 30*time.Minute, 60, 1, 1))
	if got := again.Summarize(time.Time{}, base); got.Totals.Sessions != 3 {
		t.Fatalf("a new session after a restart: %+v", got.Totals)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "token") || strings.Contains(string(raw), "key") {
		t.Fatal("the usage file mentions credentials")
	}
}

func TestTheRelayReportsThroughTheSink(t *testing.T) {
	s, _ := New("")
	var sink relay.UsageSink = s // the store plugs into the relay
	start := base.Add(-time.Hour)
	sink.SessionEnded(relay.SessionRecord{Channel: "alice", Mode: "private-test", Started: start, LiveAt: start.Add(2 * time.Second), Ended: base,
		Reason: "stopped by user", InBytes: 10, OutBytes: 9, FallbackSeconds: 30, FallbackActivations: 1})
	sink.SessionEnded(relay.SessionRecord{Channel: "alice", Started: start, Ended: base, Reason: "connection failed"}) // never went live
	got := s.Recent("", 5)
	if len(got) != 2 || got[1].Channel != "alice" || got[1].LiveSeconds != 3598 || got[1].LiveAt == nil || got[1].FallbackSeconds != 30 {
		t.Fatalf("records: %+v", got)
	}
	if got[0].LiveSeconds != 0 || got[0].LiveAt != nil {
		t.Fatalf("a session that never went live counts no hours: %+v", got[0])
	}
}
