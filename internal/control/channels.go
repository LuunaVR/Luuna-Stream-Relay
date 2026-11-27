package control

import (
	"errors"
	"net/http"
	"sort"
	"strconv"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/twitchauth"
)

// channelInfo is the static description of a channel. It never involves key
// material.
type channelInfo struct {
	ID   string       `json:"id"`
	Mode publish.Mode `json:"mode"` // the mode in force (a private test while Test Broadcast is on)
	// ModeChoice says the streamer can choose between a test and going live
	// (Test Broadcast): only where the relay is set up for public broadcasts.
	ModeChoice bool `json:"modeChoice"`
	// Preview says the dashboard can show the relay's video (the relay has FFmpeg).
	Preview   bool   `json:"preview"`
	KeySource string `json:"keySource,omitempty"`
	// TwitchConnected says whether the owner's Twitch connection exists (only
	// for channels whose key comes from Twitch).
	TwitchConnected *bool `json:"twitchConnected,omitempty"`
	// IngestUrl is where OBS publishes; EnhancedBroadcasting means OBS must be
	// started with --config-url pointing at this relay.
	IngestURL            string `json:"ingestUrl,omitempty"`
	EnhancedBroadcasting bool   `json:"enhancedBroadcasting"`
	// Recording says whether the relay can record a fallback clip, and the
	// accepted length range.
	RecordingEnabled    bool `json:"recordingEnabled"`
	RecordingMinSeconds int  `json:"recordingMinSeconds"`
	RecordingMaxSeconds int  `json:"recordingMaxSeconds"`
}

func (s *Server) info(e ChannelEntry) channelInfo {
	ci := channelInfo{ID: e.Channel.ID(), Mode: s.modeOf(e), ModeChoice: e.Mode == publish.ModePublic, KeySource: e.KeySource, IngestURL: e.IngestURL, EnhancedBroadcasting: e.EnhancedBroadcasting}
	ci.RecordingEnabled, ci.RecordingMinSeconds, ci.RecordingMaxSeconds = e.Channel.RecordingLimits()
	ci.Preview = s.previewAvailable()
	if e.KeySource == "twitch" && s.accounts != nil {
		_, ok := s.accounts.Connected(e.OwnerTwitchID)
		ci.TwitchConnected = &ok
	}
	return ci
}

// modeOf is the mode a channel publishes in right now: what the relay allows,
// lowered to a private test while the streamer has Test Broadcast on.
func (s *Server) modeOf(e ChannelEntry) publish.Mode {
	st, err := e.Channel.Settings()
	return publish.Effective(e.Mode, err != nil || st.TestBroadcastOn())
}

func (s *Server) listChannels(w http.ResponseWriter, r *http.Request, p principal) {
	all := s.reg.All()
	items := make([]channelInfo, 0, len(all))
	for id, e := range all {
		if p.canAccess(e) && (p.scopes&scopeAdmin != 0 || s.reg.Enabled(id)) {
			items = append(items, s.info(e))
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getChannel(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	writeJSON(w, http.StatusOK, s.info(e))
}

func (s *Server) status(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	st, err := e.Channel.Status()
	if err != nil {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	}
	out := statusWithAddresses{Status: st}
	if s.addresses != nil {
		out.PendingAddresses = s.addresses.PendingCount(e.Channel.ID())
	}
	writeJSON(w, http.StatusOK, out)
}

// rates is the bitrate in and out averaged over the last second and renewed five times a second:
// small and answered without waiting for the channel loop, so the OBS dock can ask for it often.
func (s *Server) rates(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, e.Channel.LiveRates())
}

// startRequest must confirm the requested mode explicitly so a stray or
// replayed request cannot silently pick a different destination class.
type startRequest struct {
	ConfirmMode publish.Mode `json:"confirmMode"`
}

func (s *Server) startOutput(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	var req startRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	t, err := e.Target()
	switch {
	case errors.Is(err, twitchauth.ErrInvalidGrant), errors.Is(err, twitchauth.ErrNoAccount), errors.Is(err, twitchauth.ErrNotAllowed):
		fail(w, r, http.StatusConflict, codeTwitchReconnect, "connect Twitch first")
		return
	case err != nil:
		s.log.Error("output target unavailable", "channel", e.Channel.ID(), "error", err.Error())
		fail(w, r, http.StatusInternalServerError, codeInternal, "the output target is unavailable")
		return
	}
	if req.ConfirmMode != t.Mode {
		failWith(w, r, problem{Status: http.StatusConflict, Code: codeModeMismatch, Detail: "confirmMode does not match the configured mode", ConfiguredMode: string(t.Mode)})
		return
	}
	switch err := e.Channel.Start(t); {
	case err == nil:
	case errors.Is(err, publish.ErrDenied):
		fail(w, r, http.StatusForbidden, codePublishDenied, err.Error())
		return
	case errors.Is(err, relay.ErrModeActive):
		fail(w, r, http.StatusConflict, codeModeActive, err.Error())
		return
	case errors.Is(err, relay.ErrNoFallback):
		fail(w, r, http.StatusConflict, codeNoFallback, err.Error())
		return
	case errors.Is(err, relay.ErrNoInput):
		fail(w, r, http.StatusConflict, codeNoInput, err.Error())
		return
	default:
		fail(w, r, http.StatusConflict, codeUnavailable, err.Error())
		return
	}
	s.log.Info("output start requested", "channel", e.Channel.ID(), "mode", string(t.Mode))
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "starting"})
}

func (s *Server) stopOutput(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	if err := e.Channel.Stop(); err != nil {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	}
	s.log.Info("output stop requested", "channel", e.Channel.ID())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) putFallback(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	var req struct {
		Active *bool `json:"active"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Active == nil {
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, `the body must be {"active": true|false}`)
		return
	}
	if err := e.Channel.SetManualFallback(*req.Active); err != nil {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"active": *req.Active})
}

func (s *Server) startRecording(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	var req struct {
		Seconds *int `json:"seconds"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Seconds == nil {
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, `the body must be {"seconds": N}`)
		return
	}
	err := e.Channel.StartRecording(*req.Seconds)
	switch {
	case err == nil:
		s.log.Info("fallback recording requested", "channel", e.Channel.ID(), "seconds", *req.Seconds)
		writeJSON(w, http.StatusAccepted, map[string]string{"state": "armed"})
	case errors.Is(err, relay.ErrRecordingLength):
		fail(w, r, http.StatusBadRequest, codeRecordingLength, err.Error())
	case errors.Is(err, relay.ErrRecordingDisabled):
		fail(w, r, http.StatusServiceUnavailable, codeRecordingDisabled, err.Error())
	case errors.Is(err, relay.ErrRecordingBusy):
		fail(w, r, http.StatusConflict, codeRecordingBusy, err.Error())
	default:
		fail(w, r, http.StatusConflict, codeRecordingNoInput, err.Error())
	}
}

func (s *Server) cancelRecording(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	if err := e.Channel.CancelRecording(); err != nil {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// history returns the channel's bitrate over the last few seconds, minutes or
// hours (up to six hours), averaged into at most 720 equal steps, so the chart can
// show a whole stream even when the page was opened in the middle of it.
func (s *Server) history(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	seconds := 120
	if v := r.URL.Query().Get("seconds"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 10 || n > 6*3600 {
			fail(w, r, http.StatusBadRequest, codeInvalidRequest, "seconds must be a whole number from 10 to 21600")
			return
		}
		seconds = n
	}
	h, err := e.Channel.History(seconds, 720)
	if err != nil {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	}
	writeJSON(w, http.StatusOK, h)
}
