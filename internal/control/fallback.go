package control

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// maxImageUpload is the largest picture accepted (the generator enforces the
// same limit; the HTTP layer refuses early).
const maxImageUpload = 20 << 20

// maxVideoUpload is the largest video accepted (the generator enforces the same
// limit, fallbackgen.MaxVideoBytes; the HTTP layer refuses early).
const maxVideoUpload = 100 << 20

// How long a person may take to send a picture or a video over a slow link. The
// server's own timeouts (a few seconds) are for the API's small requests.
const (
	imageUploadTime = 90 * time.Second
	videoUploadTime = 5 * time.Minute
)

// generationFailed answers for an error from relay.StartGeneration.
func generationFailed(w http.ResponseWriter, r *http.Request, err error) {
	generationFailedFor(w, r, err, relay.GenImage)
}

// generationFailedFor is generationFailed for an upload of the given kind: what
// is wrong with a bad video is explained by its own error.
func generationFailedFor(w http.ResponseWriter, r *http.Request, err error, kind relay.GenKind) {
	switch {
	case errors.Is(err, relay.ErrGenerationBusy):
		fail(w, r, http.StatusConflict, codeGenerationBusy, err.Error())
	case errors.Is(err, relay.ErrGenerationNoSaved):
		fail(w, r, http.StatusNotFound, codeNotFound, "there is no saved "+map[relay.GenKind]string{relay.GenVideo: "video", relay.GenImage: "picture"}[kind]+" to use")
	case errors.Is(err, relay.ErrGenerationNeedsOBS):
		fail(w, r, http.StatusConflict, codeGenerationNA, err.Error())
	case errors.Is(err, relay.ErrGenerationNoFFmpeg), errors.Is(err, relay.ErrGenerationDisabled):
		fail(w, r, http.StatusServiceUnavailable, codeGenerationNA, err.Error())
	case errors.Is(err, relay.ErrGenerationBadRequest) && kind == relay.GenVideo:
		fail(w, r, http.StatusBadRequest, codeUnsupportedVideo, relay.BadRequestReason(err))
	case errors.Is(err, relay.ErrGenerationBadRequest):
		fail(w, r, http.StatusBadRequest, codeUnsupportedImage, "use a PNG or JPEG picture, up to 20 MiB and 8192 pixels on each side")
	default:
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "the channel is not responding")
	}
}

// deleteFallback deletes what is kept for the fallback. Without ?kind it drops the
// clip in use (a picture, video or recording) and the stream goes back to the black
// screen, keeping the uploads; ?kind=image or ?kind=video deletes that saved upload.
func (s *Server) deleteFallback(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	var kind relay.GenKind
	switch k := r.URL.Query().Get("kind"); k {
	case "":
	case "image":
		kind = relay.GenImage
	case "video":
		kind = relay.GenVideo
	default:
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "kind must be image or video")
		return
	}
	switch err := e.Channel.DeleteFallback(kind); {
	case err == nil:
		s.log.Info("fallback deleted", "channel", e.Channel.ID(), "kind", string(kind))
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, relay.ErrGenerationBusy):
		fail(w, r, http.StatusConflict, codeGenerationBusy, err.Error())
	case errors.Is(err, relay.ErrRecordingBusy):
		fail(w, r, http.StatusConflict, codeRecordingBusy, err.Error())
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
	// ?use=saved: the picture that was uploaded before, with no body (an empty upload is
	// still a bad picture).
	if r.URL.Query().Get("use") == "saved" {
		if err := e.Channel.StartGeneration(relay.GenImage, nil); err != nil {
			generationFailedFor(w, r, err, relay.GenImage)
			return
		}
		s.log.Info("saved picture fallback requested", "channel", e.Channel.ID())
		writeJSON(w, http.StatusAccepted, map[string]string{"state": "working"})
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (mt != "image/png" && mt != "image/jpeg") {
		fail(w, r, http.StatusUnsupportedMediaType, codeUnsupportedMedia, "send the picture as image/png or image/jpeg")
		return
	}
	// A big upload over a slow link needs more than the default timeouts.
	extendDeadlines(w, imageUploadTime)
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
	if err := e.Channel.PrepareGeneration(relay.GenImage, data); err != nil {
		generationFailed(w, r, err)
		return
	}
	s.log.Info("picture fallback requested", "channel", e.Channel.ID(), "bytes", len(data))
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "working"})
}

// extendDeadlines gives a request that carries a big upload more time to be read
// and its answer more time to be written than the server's defaults.
func extendDeadlines(w http.ResponseWriter, d time.Duration) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(d))
	_ = rc.SetWriteDeadline(time.Now().Add(d + 30*time.Second))
}

// prepareVideo takes a video file (MP4, MOV, WebM, MKV or AVI) as the request
// body and asks the relay to prepare it as the fallback video. It answers as soon
// as the job is queued; the preparation takes minutes and is followed in the
// channel's status.
func (s *Server) prepareVideo(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	// ?use=saved: the video that was uploaded before, with no body.
	if r.URL.Query().Get("use") == "saved" {
		if err := e.Channel.StartGeneration(relay.GenVideo, nil); err != nil {
			generationFailedFor(w, r, err, relay.GenVideo)
			return
		}
		s.log.Info("saved video fallback requested", "channel", e.Channel.ID())
		writeJSON(w, http.StatusAccepted, map[string]string{"state": "working"})
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || (!strings.HasPrefix(mt, "video/") && mt != "application/octet-stream") {
		fail(w, r, http.StatusUnsupportedMediaType, codeUnsupportedMedia, "send the video as video/mp4, video/webm or another video type")
		return
	}
	// Say no before the upload when nothing could be done with it.
	if st, err := e.Channel.Status(); err == nil {
		switch {
		case st.Generation.State == relay.GenWorking:
			generationFailedFor(w, r, relay.ErrGenerationBusy, relay.GenVideo)
			return
		case !st.Generation.Available:
			switch st.Generation.Reason {
			case "needs_obs":
				generationFailedFor(w, r, relay.ErrGenerationNeedsOBS, relay.GenVideo)
			case "no_ffmpeg":
				generationFailedFor(w, r, relay.ErrGenerationNoFFmpeg, relay.GenVideo)
			case "disabled":
				generationFailedFor(w, r, relay.ErrGenerationDisabled, relay.GenVideo)
			default:
				msg := "the relay cannot prepare a fallback for this encoder configuration"
				if st.Generation.Error != "" {
					msg = st.Generation.Error
				}
				fail(w, r, http.StatusConflict, codeGenerationNA, msg)
			}
			return
		}
	}
	extendDeadlines(w, videoUploadTime)
	data, err := io.ReadAll(io.LimitReader(r.Body, maxVideoUpload+1))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, r, http.StatusRequestEntityTooLarge, codeTooLarge, tooLarge())
			return
		}
		fail(w, r, http.StatusBadRequest, codeInvalidRequest, "the upload was interrupted")
		return
	}
	if len(data) > maxVideoUpload {
		fail(w, r, http.StatusRequestEntityTooLarge, codeTooLarge, tooLarge())
		return
	}
	if err := e.Channel.PrepareGeneration(relay.GenVideo, data); err != nil {
		generationFailedFor(w, r, err, relay.GenVideo)
		return
	}
	s.log.Info("video fallback requested", "channel", e.Channel.ID(), "bytes", len(data))
	writeJSON(w, http.StatusAccepted, map[string]string{"state": "working"})
}

func tooLarge() string {
	return fmt.Sprintf("the video is too large, the limit is %d MB", maxVideoUpload>>20)
}

// videoDownloadInterval is how often a streamer may download their uploaded video again.
// Administrators are not limited.
const videoDownloadInterval = 10 * time.Minute

// downloadLimiter remembers when each channel's video was last downloaded. The zero value
// is ready to use.
type downloadLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time // nil: time.Now
}

func (l *downloadLimiter) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// take claims a download for the channel. It returns zero when allowed (and counts it), or how
// long to wait.
func (l *downloadLimiter) take(channel string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	for id, t := range l.last { // forget what has run out
		if now.Sub(t) >= videoDownloadInterval {
			delete(l.last, id)
		}
	}
	if t, ok := l.last[channel]; ok {
		return videoDownloadInterval - now.Sub(t)
	}
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	l.last[channel] = now
	return 0
}

// refund gives a claimed download back (it did not get to the viewer).
func (l *downloadLimiter) refund(channel string) {
	l.mu.Lock()
	delete(l.last, channel)
	l.mu.Unlock()
}

// videoExtension guesses the file extension of an uploaded video from its first bytes.
func videoExtension(head []byte) string {
	switch {
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		if string(head[8:10]) == "qt" {
			return ".mov"
		}
		return ".mp4"
	case len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3:
		if bytes.Contains(head, []byte("webm")) {
			return ".webm"
		}
		return ".mkv"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "AVI ":
		return ".avi"
	}
	return ".bin"
}

// downloadVideo sends the streamer the video they uploaded, exactly as they uploaded it. It is
// for the signed-in owner (or an administrator): the bearer token must come in the request's
// Authorization header, so a copied address does nothing for anybody else, and a dock link
// cannot do it. An owner may download once every ten minutes; administrators as often as they
// like.
func (s *Server) downloadVideo(w http.ResponseWriter, r *http.Request, e ChannelEntry, p principal) {
	f, size, err := e.Channel.OpenSavedVideo()
	if err != nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "there is no uploaded video to download")
		return
	}
	defer f.Close()
	id := e.Channel.ID()
	limited := p.scopes&scopeAdmin == 0
	if limited {
		if wait := s.videoDownloads.take(id); wait > 0 {
			secs := int(wait.Seconds() + 0.999)
			w.Header().Set("Retry-After", strconv.Itoa(secs))
			fail(w, r, http.StatusTooManyRequests, codeRateLimited, fmt.Sprintf("you can download your video once every 10 minutes, try again in %d:%02d", secs/60, secs%60))
			return
		}
	}
	head := make([]byte, 64)
	n, _ := io.ReadFull(f, head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		if limited {
			s.videoDownloads.refund(id)
		}
		fail(w, r, http.StatusInternalServerError, codeUnavailable, "the video could not be read")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="fallback-video`+videoExtension(head[:n])+`"`)
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Accept-Ranges", "none") // one answer per claimed download: no piecemeal requests
	extendDeadlines(w, videoUploadTime)
	w.WriteHeader(http.StatusOK)
	if written, err := io.Copy(w, f); err != nil || written != size {
		if limited {
			s.videoDownloads.refund(id) // it did not arrive: no need to wait ten minutes for another try
		}
		return
	}
	s.log.Info("uploaded video downloaded", "channel", id, "bytes", size, "by", p.login)
}
