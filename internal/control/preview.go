package control

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/preview"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// Previewer opens previews of a channel's video (internal/preview).
type Previewer interface {
	// Open previews what goes out or what OBS sends, or with fallback the fallback clip itself.
	Open(ch *relay.Channel, fallback bool) (*preview.Stream, error)
	// CanConvert says whether previews can run (the relay has FFmpeg with H.264).
	CanConvert() error
}

// SetPreview turns the dashboard preview on.
func (s *Server) SetPreview(p Previewer) { s.previewer = p }

func (s *Server) previewAvailable() bool {
	return s.previewer != nil && s.previewer.CanConvert() == nil
}

// preview streams the relay's video, converted to 480p, as fragmented MP4 for a media
// source in the page: what goes out while a stream runs, what OBS sends before it
// starts, or the fallback when OBS is not there; with ?source=fallback always the fallback
// clip itself, so it can be looked at while OBS is sending or live. The headers carry the codec to ask the
// browser about, then come the initialisation segment and the fragments. It ends after
// a minute at most, or when the page goes, or when the source changes. Nothing runs for
// it before it is asked and nothing after it ends.
func (s *Server) preview(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	if !s.previewAvailable() {
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the preview is not available on this relay")
		return
	}
	fallback := false
	switch r.URL.Query().Get("source") {
	case "":
	case "fallback":
		fallback = true
	default:
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "source must be fallback, or left out")
		return
	}
	st, err := s.previewer.Open(e.Channel, fallback)
	switch {
	case err == nil:
	case errors.Is(err, relay.ErrNoInput) && fallback:
		fail(w, r, http.StatusConflict, codeNoInput, "there is no fallback to show yet")
		return
	case errors.Is(err, relay.ErrNoInput):
		fail(w, r, http.StatusConflict, codeNoInput, "OBS is not sending, so there is nothing to show")
		return
	case errors.Is(err, relay.ErrPreviewBusy), errors.Is(err, preview.ErrBusy):
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "too many previews are open right now, try again in a moment")
		return
	case errors.Is(err, preview.ErrConvertUnavailable):
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "this relay cannot convert the video for the preview")
		return
	default:
		s.log.Warn("preview failed to start", "channel", e.Channel.ID(), "error", err.Error())
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the preview is not available right now")
		return
	}
	defer st.Close()

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "video/mp4")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Codec", st.Codec)
	h.Set("X-Preview-Source", st.Source)
	h.Set("X-Preview-Max-Seconds", strconv.Itoa(int(preview.MaxDuration/time.Second)))
	write := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second)) // the server's own 10 s limit is for ordinary answers
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	w.WriteHeader(http.StatusOK)
	if !write(st.Init) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), preview.MaxDuration)
	defer cancel()
	defer func() {
		if w := st.Warnings(); w != "" {
			s.log.Warn("preview decoder warnings", "channel", e.Channel.ID(), "warnings", w)
		}
	}()
	for {
		frag, err := st.Next(ctx)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				s.log.Warn("preview ended", "channel", e.Channel.ID(), "error", err.Error())
			}
			return
		}
		if !write(frag) {
			return
		}
	}
}
