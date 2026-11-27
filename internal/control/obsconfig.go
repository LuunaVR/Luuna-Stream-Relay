package control

import (
	"context"
	"net/http"
	"strconv"
	"time"
)

// OBSConfigurer makes the settings to give OBS (Settings > Stream > Custom > Config
// Override) for a channel that uses Enhanced Broadcasting, so OBS needs no launch option.
type OBSConfigurer interface {
	PrepareOBS(ctx context.Context, channelID string, width, height, fps int) ([]byte, error)
}

// SetOBSConfig sets who makes the settings for OBS (nil: not offered).
func (s *Server) SetOBSConfig(c OBSConfigurer) { s.obsConfig = c }

// obsSettings answers with the JSON to paste into OBS's Config Override box, made for
// the video size and frame rate given (default 1920 x 1080, 60). It asks the
// configuration service with the channel's own key, so it needs the Twitch account to be
// connected, and it carries the channel's relay key.
func (s *Server) obsSettings(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	if s.obsConfig == nil || !e.EnhancedBroadcasting {
		fail(w, r, http.StatusNotFound, codeNotFound, "this channel does not use Enhanced Broadcasting")
		return
	}
	q := r.URL.Query()
	num := func(name string, def int) (int, bool) {
		v := q.Get(name)
		if v == "" {
			return def, true
		}
		n, err := strconv.Atoi(v)
		return n, err == nil
	}
	width, ok1 := num("width", 1920)
	height, ok2 := num("height", 1080)
	fps, ok3 := num("fps", 60)
	if !ok1 || !ok2 || !ok3 || width < 640 || width > 7680 || height < 360 || height > 4320 || fps < 24 || fps > 120 {
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "width, height and fps must be numbers in the range OBS supports")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := s.obsConfig.PrepareOBS(ctx, e.Channel.ID(), width, height, fps)
	if err != nil {
		s.log.Warn("settings for OBS not made", "channel", e.Channel.ID(), "error", err.Error())
		fail(w, r, http.StatusBadGateway, codeUnavailable, err.Error())
		return
	}
	s.log.Info("settings for OBS made", "channel", e.Channel.ID(), "width", width, "height", height, "fps", fps)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}
