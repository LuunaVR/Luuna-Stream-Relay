package control

import (
	"errors"
	"net/http"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// getSettings returns the channel's settings (the outage limit in minutes is
// always the effective one, never "default").
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	st, err := e.Channel.Settings()
	if err != nil {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// putSettings replaces the channel's settings.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	var req relay.Settings
	if !decodeJSON(w, r, &req) {
		return
	}
	// Test Broadcast can only be turned off where the relay allows going live
	// at all, and not while a stream is running (the running one keeps the mode it
	// started in, so the page would otherwise show the wrong one).
	if cur, err := e.Channel.Settings(); err == nil && req.TestBroadcastOn() != cur.TestBroadcastOn() {
		if !req.TestBroadcastOn() && e.Mode != publish.ModePublic {
			fail(w, r, http.StatusBadRequest, codeInvalidRequest, "this channel can only send test broadcasts")
			return
		}
		if st, err := e.Channel.Status(); err == nil && st.Output != relay.OutputIdle {
			fail(w, r, http.StatusConflict, codeStreamRunning, "stop the stream before changing Test Broadcast")
			return
		}
	}
	switch err := e.Channel.SetSettings(req); {
	case err == nil:
	case errors.Is(err, relay.ErrBadSettings):
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	case errors.Is(err, relay.ErrBufferLocked):
		fail(w, r, http.StatusConflict, codeStreamRunning, err.Error())
		return
	case errors.Is(err, relay.ErrChannelClose):
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	default:
		s.log.Error("saving settings failed", "channel", e.Channel.ID(), "error", err.Error())
		fail(w, r, http.StatusInternalServerError, codeInternal, "the settings could not be saved")
		return
	}
	st, err := e.Channel.Settings()
	if err != nil {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
		return
	}
	s.log.Info("settings changed", "channel", e.Channel.ID(), "outageLimitMinutes", st.OutageLimitMinutes)
	writeJSON(w, http.StatusOK, st)
}

// addOutageTime starts the outage countdown again from the full limit.
func (s *Server) addOutageTime(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	st, err := e.Channel.AddOutageTime()
	switch {
	case err == nil:
		s.log.Info("outage time added", "channel", e.Channel.ID(), "limitSeconds", st.LimitSeconds)
		writeJSON(w, http.StatusOK, st)
	case errors.Is(err, relay.ErrNotInOutage):
		fail(w, r, http.StatusConflict, codeNotInOutage, err.Error())
	default:
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
	}
}
