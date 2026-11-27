package control

import (
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/logbuf"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/usage"
)

// SetUsage gives the admin view the record of finished stream sessions.
func (s *Server) SetUsage(u *usage.Store) { s.usage = u }

// SetLogs gives the admin view the recent log lines.
func (s *Server) SetLogs(b *logbuf.Buffer) { s.logs = b }

// streamerUsage is one streamer's (channel's) use of the relay over a period.
type streamerUsage struct {
	Channel     string `json:"channel"`
	OwnerUserID string `json:"ownerUserId,omitempty"`
	OwnerName   string `json:"ownerName,omitempty"`
	// OwnerHasPicture says the owner's profile picture can be shown (/users/{id}/avatar).
	OwnerHasPicture bool `json:"ownerHasPicture"`
	Streaming       bool `json:"streaming"` // a session is running right now
	usage.Totals
	AvgInKbps  float64    `json:"avgInKbps"`  // average bitrate from OBS while streaming
	AvgOutKbps float64    `json:"avgOutKbps"` // average bitrate to Twitch while streaming
	LastEnded  *time.Time `json:"lastEnded,omitempty"`
}

// runningSession is a session in progress.
type runningSession struct {
	Channel         string    `json:"channel"`
	OwnerName       string    `json:"ownerName,omitempty"`
	Mode            string    `json:"mode"`
	StartedAt       time.Time `json:"startedAt"`
	LiveSeconds     float64   `json:"liveSeconds"`
	InBytes         uint64    `json:"inBytes"`
	OutBytes        uint64    `json:"outBytes"`
	FallbackSeconds float64   `json:"fallbackSeconds"`
	OnFallback      bool      `json:"onFallback"`
	InBitrateBps    float64   `json:"inBitrateBps"`
	OutBitrateBps   float64   `json:"outBitrateBps"`
}

type metricsResponse struct {
	Range     string           `json:"range"`
	From      *time.Time       `json:"from,omitempty"`
	To        time.Time        `json:"to"`
	Running   []runningSession `json:"running"`
	Totals    usage.Totals     `json:"totals"` // finished sessions in the period plus the ones running now
	Streamers []streamerUsage  `json:"streamers"`
	Daily     []usage.Day      `json:"daily"`
	Channels  int              `json:"channels"`
	SignedIn  int              `json:"signedInUsers"`
}

var periods = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// adminMetrics adds up the use of the relay for a period (24h, 7d, 30d or all):
// stream hours, sessions, data in and out, time on the fallback, per streamer and
// per day. Sessions running right now are included. Admin only.
func (s *Server) adminMetrics(w http.ResponseWriter, r *http.Request, _ principal) {
	rng := r.URL.Query().Get("range")
	if rng == "" {
		rng = "7d"
	}
	d, ok := periods[rng]
	if !ok && rng != "all" {
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "range must be 24h, 7d, 30d or all")
		return
	}
	now := time.Now().UTC()
	var from time.Time
	if ok {
		from = now.Add(-d)
	}
	var sum usage.Summary
	if s.usage != nil {
		sum = s.usage.Summarize(from, now)
	} else {
		sum = usage.Summary{Channels: []usage.ChannelUsage{}, Daily: []usage.Day{}}
	}

	resp := metricsResponse{Range: rng, To: now, Running: []runningSession{}, Totals: sum.Totals, Daily: sum.Daily, Channels: s.reg.Len()}
	if !from.IsZero() {
		resp.From = &from
	}
	if s.accounts != nil {
		for _, a := range s.accounts.Accounts() {
			if a.Sessions > 0 {
				resp.SignedIn++
			}
		}
	}

	rows := map[string]*streamerUsage{}
	pics := s.pictureOwners()
	for id, e := range s.reg.All() {
		rows[id] = &streamerUsage{Channel: id, OwnerUserID: e.OwnerTwitchID, OwnerName: s.ownerName(e.OwnerTwitchID), OwnerHasPicture: pics[e.OwnerTwitchID]}
	}
	for _, cu := range sum.Channels {
		if row := rows[cu.Channel]; row != nil {
			row.Totals, row.LastEnded = cu.Totals, cu.LastEnded
		}
	}
	// Sessions in progress count too: their hours so far, data and fallback time.
	for id, e := range s.reg.All() {
		st, err := e.Channel.Status()
		if err != nil || st.Session == nil || st.Session.LiveSince == nil {
			continue
		}
		live := now.Sub(*st.Session.LiveSince).Seconds()
		rs := runningSession{
			Channel: id, OwnerName: s.ownerName(e.OwnerTwitchID), Mode: string(st.Mode), StartedAt: st.Session.StartedAt, LiveSeconds: live,
			InBytes: st.Session.InBytes, OutBytes: st.Session.OutBytes, FallbackSeconds: st.Session.FallbackSeconds,
			OnFallback: st.Source == "fallback", InBitrateBps: st.InputBitrate, OutBitrateBps: st.OutputBitrate,
		}
		resp.Running = append(resp.Running, rs)
		cur := usage.Totals{Sessions: 1, LiveSeconds: live, FallbackSeconds: rs.FallbackSeconds, InBytes: rs.InBytes, OutBytes: rs.OutBytes, FallbackActivations: st.Session.FallbackActivations, LongestSeconds: live}
		addTotals(&resp.Totals, cur)
		row := rows[id]
		addTotals(&row.Totals, cur)
		row.Streaming = true
		// The running session counts in today's bar.
		today := now.Format("2006-01-02")
		for i := range resp.Daily {
			if resp.Daily[i].Date == today {
				resp.Daily[i].Sessions++
				resp.Daily[i].LiveSeconds += live
				resp.Daily[i].OutBytes += rs.OutBytes
			}
		}
	}
	for _, row := range rows {
		if row.LiveSeconds > 0 {
			row.AvgInKbps = float64(row.InBytes) * 8 / row.LiveSeconds / 1000
			row.AvgOutKbps = float64(row.OutBytes) * 8 / row.LiveSeconds / 1000
		}
		resp.Streamers = append(resp.Streamers, *row)
	}
	sort.Slice(resp.Streamers, func(i, j int) bool {
		if resp.Streamers[i].LiveSeconds != resp.Streamers[j].LiveSeconds {
			return resp.Streamers[i].LiveSeconds > resp.Streamers[j].LiveSeconds
		}
		return resp.Streamers[i].Channel < resp.Streamers[j].Channel
	})
	sort.Slice(resp.Running, func(i, j int) bool { return resp.Running[i].Channel < resp.Running[j].Channel })
	writeJSON(w, http.StatusOK, resp)
}

func addTotals(t *usage.Totals, o usage.Totals) {
	t.Sessions += o.Sessions
	t.LiveSeconds += o.LiveSeconds
	t.FallbackSeconds += o.FallbackSeconds
	t.InBytes += o.InBytes
	t.OutBytes += o.OutBytes
	t.FallbackActivations += o.FallbackActivations
	t.LongestSeconds = max(t.LongestSeconds, o.LongestSeconds)
}

type sessionRow struct {
	usage.Record
	OwnerName       string `json:"ownerName,omitempty"`
	OwnerUserID     string `json:"ownerUserId,omitempty"`
	OwnerHasPicture bool   `json:"ownerHasPicture"`
}

// adminSessions lists the most recent finished sessions (newest first).
func (s *Server) adminSessions(w http.ResponseWriter, r *http.Request, _ principal) {
	limit := 50
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
		limit = min(v, 200)
	}
	channel := r.URL.Query().Get("channel")
	items := []sessionRow{}
	pics := s.pictureOwners()
	if s.usage != nil {
		for _, rec := range s.usage.Recent(channel, limit) {
			row := sessionRow{Record: rec}
			if e, ok := s.reg.Get(rec.Channel); ok {
				row.OwnerName, row.OwnerUserID, row.OwnerHasPicture = s.ownerName(e.OwnerTwitchID), e.OwnerTwitchID, pics[e.OwnerTwitchID]
			}
			items = append(items, row)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// adminLogs returns recent log lines, newest first. Anything that looks like a
// credential was hidden when it was stored.
func (s *Server) adminLogs(w http.ResponseWriter, r *http.Request, _ principal) {
	q := r.URL.Query()
	f := logbuf.Filter{MinLevel: slog.LevelInfo, Channel: q.Get("channel"), Query: strings.TrimSpace(q.Get("q")), Limit: 200}
	switch strings.ToLower(q.Get("level")) {
	case "", "info":
	case "debug":
		f.MinLevel = slog.LevelDebug
	case "warn":
		f.MinLevel = slog.LevelWarn
	case "error":
		f.MinLevel = slog.LevelError
	default:
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "level must be debug, info, warn or error")
		return
	}
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		f.Limit = min(v, 500)
	}
	items := []logbuf.Entry{}
	if s.logs != nil {
		items = s.logs.Entries(f)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
