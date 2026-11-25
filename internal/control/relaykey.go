package control

import (
	"net/http"
	"time"
)

// relayKeyView is a channel's relay key, the key OBS uses to connect. key is
// null when the stored copy cannot be read (then a reset makes a readable one).
type relayKeyView struct {
	Key       *string    `json:"key"`
	CreatedAt *time.Time `json:"createdAt"`
}

func relayKeyOf(key string, created time.Time) relayKeyView {
	v := relayKeyView{CreatedAt: &created}
	if key != "" {
		v.Key = &key
	}
	return v
}

// getRelayKey shows the channel's relay key (the same one every time). The key
// exists by default: it is made the first time it is asked for.
func (s *Server) getRelayKey(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	info, err := s.relayKeys.Get(e.Channel.ID())
	if err != nil {
		s.log.Error("relay key could not be saved", "channel", e.Channel.ID(), "error", err.Error())
		fail(w, r, http.StatusInternalServerError, codeInternal, "the relay key could not be saved")
		return
	}
	writeJSON(w, http.StatusOK, relayKeyOf(info.Key, info.CreatedAt))
}

// resetRelayKey makes a new relay key; the old one stops working at once (OBS
// needs the new one the next time it connects).
func (s *Server) resetRelayKey(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	info, err := s.relayKeys.Reset(e.Channel.ID())
	if err != nil {
		s.log.Error("relay key could not be saved", "channel", e.Channel.ID(), "error", err.Error())
		fail(w, r, http.StatusInternalServerError, codeInternal, "the relay key could not be saved")
		return
	}
	s.log.Info("relay key reset", "channel", e.Channel.ID())
	writeJSON(w, http.StatusCreated, relayKeyOf(info.Key, info.CreatedAt))
}
