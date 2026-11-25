package control

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/logbuf"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/usage"
)

func addUsage(t *testing.T, st *usage.Store, channel string, ago time.Duration, live float64, in, out uint64, fallback float64) {
	t.Helper()
	ended := time.Now().UTC().Add(-ago)
	err := st.Add(usage.Record{Channel: channel, Mode: "private-test", Started: ended.Add(-time.Duration(live) * time.Second), Ended: ended,
		Reason: "stopped by user", LiveSeconds: live, InBytes: in, OutBytes: out, FallbackSeconds: fallback, FallbackActivations: 1})
	if err != nil {
		t.Fatal(err)
	}
}

func metricsFor(t *testing.T, r *acctRig, token, rng string) metricsResponse {
	t.Helper()
	rec := do(t, r.s, http.MethodGet, "/api/v1/admin/metrics?range="+rng, token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics %s: %d %s", rng, rec.Code, rec.Body)
	}
	var m metricsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAdminMetricsAddUpUsagePerPeriodAndPerStreamer(t *testing.T) {
	r := newAcctRig(t)
	admin, _ := r.login("1004")
	st, _ := usage.New("")
	addUsage(t, st, "alice", 2*time.Hour, 3600, 450_000_000, 405_000_000, 60)
	addUsage(t, st, "alice", 30*time.Hour, 7200, 1, 1, 0)
	addUsage(t, st, "bob", 3*24*time.Hour, 1800, 1, 1, 0)
	addUsage(t, st, "ops", 40*24*time.Hour, 600, 1, 1, 0)
	r.s.SetUsage(st)

	for rng, want := range map[string]int{"24h": 1, "7d": 3, "30d": 3, "all": 4} {
		if m := metricsFor(t, r, admin, rng); m.Totals.Sessions != want || m.Range != rng {
			t.Errorf("%s: %d sessions, want %d", rng, m.Totals.Sessions, want)
		}
	}
	day := metricsFor(t, r, admin, "24h")
	if day.Totals.LiveSeconds != 3600 || day.Totals.FallbackSeconds != 60 || day.Totals.OutBytes != 405_000_000 {
		t.Fatalf("24h totals: %+v", day.Totals)
	}
	if len(day.Streamers) != 3 {
		t.Fatalf("every channel is listed, used or not: %+v", day.Streamers)
	}
	top := day.Streamers[0]
	if top.Channel != "alice" || top.OwnerUserID != "1001" || top.Sessions != 1 || top.Streaming {
		t.Fatalf("busiest streamer: %+v", top)
	}
	if top.AvgInKbps < 999 || top.AvgInKbps > 1001 || top.AvgOutKbps < 899 || top.AvgOutKbps > 901 {
		t.Fatalf("average bitrates: in %.1f out %.1f kbps, want 1000 and 900", top.AvgInKbps, top.AvgOutKbps)
	}
	for _, s := range day.Streamers[1:] {
		if s.Sessions != 0 || s.LiveSeconds != 0 {
			t.Fatalf("an idle channel shows use: %+v", s)
		}
	}
	if n := len(day.Daily); n < 1 || day.Daily[n-1].Date != time.Now().UTC().Format("2006-01-02") {
		t.Fatalf("daily bars should end today: %+v", day.Daily)
	}
	if len(day.Running) != 0 {
		t.Fatalf("running sessions: %+v", day.Running)
	}
	week := metricsFor(t, r, admin, "7d")
	if len(week.Daily) < 7 || len(week.Daily) > 8 {
		t.Fatalf("a week has 7 or 8 daily bars (today is partial): %d", len(week.Daily))
	}

	if rec := do(t, r.s, http.MethodGet, "/api/v1/admin/metrics?range=century", admin, ""); rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeInvalidRequest {
		t.Fatalf("a bad range: %d %s", rec.Code, rec.Body)
	}
	// The default period is a week.
	rec := do(t, r.s, http.MethodGet, "/api/v1/admin/metrics", admin, "")
	var def metricsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &def)
	if def.Range != "7d" {
		t.Fatalf("default range %q", def.Range)
	}
}

func TestOnlyAdminsSeeMetricsSessionsAndLogs(t *testing.T) {
	r := newAcctRig(t)
	user, _ := r.login("1001")
	dock := mintDock(t, r.s, user, "alice")
	for _, path := range []string{"/api/v1/admin/metrics", "/api/v1/admin/sessions", "/api/v1/admin/logs"} {
		for name, tok := range map[string]string{"streamer": user, "dock link": dock} {
			if rec := do(t, r.s, http.MethodGet, path, tok, ""); rec.Code != http.StatusForbidden {
				t.Errorf("%s for a %s: %d", path, name, rec.Code)
			}
		}
		if rec := do(t, r.s, http.MethodGet, path, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a credential: %d", path, rec.Code)
		}
	}
}

func TestAdminSessionsListNewestFirstAndCanBeFiltered(t *testing.T) {
	r := newAcctRig(t)
	st, _ := usage.New("")
	addUsage(t, st, "alice", 5*time.Hour, 60, 1, 1, 0)
	addUsage(t, st, "bob", 4*time.Hour, 60, 1, 1, 0)
	addUsage(t, st, "alice", 3*time.Hour, 60, 1, 1, 0)
	r.s.SetUsage(st)
	var out struct{ Items []sessionRow }
	rec := do(t, r.s, http.MethodGet, "/api/v1/admin/sessions?limit=2", testToken, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Items) != 2 || out.Items[0].Channel != "alice" || !out.Items[0].Ended.After(out.Items[1].Ended) {
		t.Fatalf("recent: %s", rec.Body)
	}
	rec = do(t, r.s, http.MethodGet, "/api/v1/admin/sessions?channel=bob", testToken, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if len(out.Items) != 1 || out.Items[0].Channel != "bob" {
		t.Fatalf("bob: %s", rec.Body)
	}
}

func TestAdminLogsFilterAndNeverShowCredentials(t *testing.T) {
	r := newAcctRig(t)
	b := logbuf.New(100)
	l := slog.New(b.Handler(slog.LevelDebug))
	l.Info("output start requested", "channel", "alice", "mode", "private-test")
	l.Warn("input stalled", "channel", "bob")
	l.Error("destination failed", "channel", "alice", "error", "connection refused", "stream_key", "SECRET-VALUE")
	r.s.SetLogs(b)
	get := func(query string) []logbuf.Entry {
		rec := do(t, r.s, http.MethodGet, "/api/v1/admin/logs"+query, testToken, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("logs%s: %d %s", query, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "SECRET-VALUE") {
			t.Fatal("a credential reached the admin view")
		}
		var out struct{ Items []logbuf.Entry }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Items
	}
	if all := get(""); len(all) != 3 || all[0].Level != "ERROR" {
		t.Fatalf("default: %+v", all)
	}
	if got := get("?level=warn"); len(got) != 2 {
		t.Fatalf("warn and up: %+v", got)
	}
	if got := get("?channel=alice"); len(got) != 2 {
		t.Fatalf("alice: %+v", got)
	}
	if got := get("?q=REFUSED&limit=5"); len(got) != 1 {
		t.Fatalf("text: %+v", got)
	}
	if rec := do(t, r.s, http.MethodGet, "/api/v1/admin/logs?level=loud", testToken, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("a bad level: %d", rec.Code)
	}
}
