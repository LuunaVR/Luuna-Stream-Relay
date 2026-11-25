package control

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// maxImageUpload is the largest picture accepted (the generator enforces the
// same limit; the HTTP layer refuses early).
const maxImageUpload = 20 << 20

// generationFailed answers for an error from relay.StartGeneration.
func generationFailed(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, relay.ErrGenerationBusy):
		fail(w, r, http.StatusConflict, codeGenerationBusy, err.Error())
	case errors.Is(err, relay.ErrGenerationNeedsOBS):
		fail(w, r, http.StatusConflict, codeGenerationNA, err.Error())
	case errors.Is(err, relay.ErrGenerationNoFFmpeg), errors.Is(err, relay.ErrGenerationDisabled):
		fail(w, r, http.StatusServiceUnavailable, codeGenerationNA, err.Error())
	case errors.Is(err, relay.ErrGenerationBadRequest):
		fail(w, r, http.StatusBadRequest, codeUnsupportedImage, "use a PNG or JPEG picture, up to 20 MiB and 8192 pixels on each side")
	default:
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
	}
}

// prepareBlack asks the relay to prepare a black screen as the fallback.
func (s *Server) prepareBlack(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	// No body is needed; a JSON object is accepted for symmetry with the other actions.
	if r.ContentLength != 0 {
		var req struct{}
		if !decodeJSON(w, r, &req) {
			return
		}
	}
	if err := e.Channel.StartGeneration(relay.GenBlack, nil); err != nil {
		generationFailed(w, r, err)
		return
	}
	s.log.Info("black-screen fallback requested", "channel", e.Channel.ID())
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "working"})
}

// prepareImage takes a PNG or JPEG as the request body and asks the relay to
// prepare it as the fallback picture.
func (s *Server) prepareImage(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mt != "image/png" && mt != "image/jpeg") {
		fail(w, r, http.StatusUnsupportedMediaType, codeUnsupportedMedia, "send the picture as image/png or image/jpeg")
		return
	}
	// A big upload over a slow link needs more than the default read timeout.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(90 * time.Second))
	data, err := io.ReadAll(io.LimitReader(r.Body, maxImageUpload+1))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, r, http.StatusRequestEntityTooLarge, codeTooLarge, "the picture is too large")
			return
		}
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "the upload was interrupted")
		return
	}
	if len(data) > maxImageUpload {
		fail(w, r, http.StatusRequestEntityTooLarge, codeTooLarge, "the picture is too large")
		return
	}
	if err := e.Channel.StartGeneration(relay.GenImage, data); err != nil {
		generationFailed(w, r, err)
		return
	}
	s.log.Info("picture fallback requested", "channel", e.Channel.ID(), "bytes", len(data))
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "working"})
}
