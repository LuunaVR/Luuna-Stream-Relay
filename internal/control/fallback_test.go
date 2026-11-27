package control

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fallbackgen"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// stubGen is a relay.ClipGenerator that never learns anything by itself; the
// reference is restored from the clip directory, as after a restart.
type stubGen struct {
	availErr error
	release  chan struct{}
	mu       sync.Mutex
	got      []byte
	kind     relay.GenKind
}

type stubObs struct{}

func (stubObs) Add(uint8, int64, []byte)             {}
func (stubObs) Reference() (any, bool, error)        { return nil, false, nil }
func (g *stubGen) Available() error                  { return g.availErr }
func (g *stubGen) NewObserver() relay.StreamObserver { return stubObs{} }
func (g *stubGen) Generate(ctx context.Context, ref any, kind relay.GenKind, image []byte, padKbps int) ([]byte, error) {
	g.mu.Lock()
	g.got, g.kind = image, kind
	g.mu.Unlock()
	if g.release != nil {
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return nil, errors.New("stub: nothing prepared")
}
func (g *stubGen) CheckImage(b []byte) error {
	if !bytes.HasPrefix(b, []byte("\x89PNG")) && !bytes.HasPrefix(b, []byte("\xff\xd8\xff")) {
		return errors.New("not a picture")
	}
	return nil
}
func (g *stubGen) CheckVideo(b []byte) error {
	if !bytes.HasPrefix(b, []byte("\x00\x00\x00\x18ftyp")) {
		return errors.New("This is not a supported video file")
	}
	return nil
}
func (g *stubGen) ReferenceKey(ref any) string { s, _ := ref.(string); return s }
func (g *stubGen) MarshalReference(ref any) ([]byte, error) {
	s, _ := ref.(string)
	return []byte(s), nil
}
func (g *stubGen) UnmarshalReference(b []byte) (any, error) { return string(b), nil }

func genServer(t *testing.T, g *stubGen, withReference bool) *Server {
	t.Helper()
	dir := t.TempDir()
	if withReference {
		if err := os.WriteFile(filepath.Join(dir, "reference.bin"), []byte("ref"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ch := relay.NewChannel("dev", relay.Config{ClipDir: dir, Generator: g})
	t.Cleanup(ch.Close)
	s, err := New(map[string]ChannelEntry{"dev": {Channel: ch, Mode: publish.ModeLocal, Target: func() (publish.Target, error) {
		return publish.Target{ServerURL: "rtmp://127.0.0.1:1/app", Key: "synthetic", Mode: publish.ModeLocal}, nil
	}}}, testToken, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func postImage(t *testing.T, s *Server, token, ctype string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/channels/dev/fallback/image", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestPreparingABlackScreenOrPictureNeedsToBePossible(t *testing.T) {
	// Not set up at all (no generator): a clear 503 with the reason.
	plain, _ := newTestServerCfg(t, publish.ModeLocal, relay.Config{ClipDir: t.TempDir()})
	rec := do(t, plain, http.MethodPost, "/api/v1/channels/dev/fallback/black", testToken, "")
	if rec.Code != http.StatusServiceUnavailable || problemOf(t, rec).Code != codeGenerationNA {
		t.Fatalf("not set up: %d %s", rec.Code, rec.Body)
	}
	// FFmpeg missing.
	s := genServer(t, &stubGen{availErr: errors.New("no ffmpeg")}, true)
	rec = do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/black", testToken, "")
	if rec.Code != http.StatusServiceUnavailable || problemOf(t, rec).Code != codeGenerationNA {
		t.Fatalf("no ffmpeg: %d %s", rec.Code, rec.Body)
	}
	// OBS never connected: nothing to learn the settings from.
	s = genServer(t, &stubGen{}, false)
	rec = do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/black", testToken, "")
	if rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeGenerationNA {
		t.Fatalf("needs OBS: %d %s", rec.Code, rec.Body)
	}
	st := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", testToken, "").Body.String()
	if !strings.Contains(st, `"generation":{"state":"idle","available":false,"reason":"needs_obs"}`) {
		t.Fatalf("status: %s", st)
	}
}

func TestBlackAndPictureRequestsAreAcceptedOneAtATime(t *testing.T) {
	g := &stubGen{release: make(chan struct{})}
	s := genServer(t, g, true)
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 100)...)
	rec := postImage(t, s, testToken, "image/png", png)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"state":"working"`) {
		t.Fatalf("picture: %d %s", rec.Code, rec.Body)
	}
	// Busy now, for both kinds.
	if rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/black", testToken, ""); rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeGenerationBusy {
		t.Fatalf("black while busy: %d %s", rec.Code, rec.Body)
	}
	if rec := postImage(t, s, testToken, "image/jpeg", []byte("\xff\xd8\xff\xe0 more")); rec.Code != http.StatusConflict {
		t.Fatalf("picture while busy: %d", rec.Code)
	}
	st := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", testToken, "").Body.String()
	if !strings.Contains(st, `"state":"working"`) {
		t.Fatalf("status while working: %s", st)
	}
	// The generator runs on its own goroutine: wait for it to have the bytes.
	var got []byte
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		g.mu.Lock()
		got = g.got
		g.mu.Unlock()
		if len(got) > 0 {
			break
		}
	}
	if !bytes.Equal(got, png) {
		t.Fatal("the generator did not receive the uploaded bytes")
	}
	close(g.release)
}

func TestPictureUploadsAreValidated(t *testing.T) {
	s := genServer(t, &stubGen{}, true)
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	cases := []struct {
		name, ctype string
		body        []byte
		want        int
		code        string
	}{
		{"no content type", "", png, http.StatusUnsupportedMediaType, codeUnsupportedMedia},
		{"json instead", "application/json", png, http.StatusUnsupportedMediaType, codeUnsupportedMedia},
		{"svg", "image/svg+xml", png, http.StatusUnsupportedMediaType, codeUnsupportedMedia},
		{"not a picture", "image/png", []byte("hello"), http.StatusBadRequest, codeUnsupportedImage},
		{"empty", "image/png", nil, http.StatusBadRequest, codeUnsupportedImage},
		{"too large", "image/png", append([]byte("\x89PNG"), bytes.Repeat([]byte{0}, maxImageUpload+10)...), http.StatusRequestEntityTooLarge, codeTooLarge},
	}
	for _, c := range cases {
		rec := postImage(t, s, testToken, c.ctype, c.body)
		if rec.Code != c.want || problemOf(t, rec).Code != c.code {
			t.Errorf("%s: got %d %s, want %d %s", c.name, rec.Code, rec.Body, c.want, c.code)
		}
	}
	// The big-upload allowance applies to this route only.
	big := bytes.Repeat([]byte("x"), 100<<10)
	rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/output", testToken, `{"confirmMode":"`+string(big)+`"}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a large JSON body: %d", rec.Code)
	}
}

func TestPreparingFallbacksIsPartOfManagingAChannel(t *testing.T) {
	s := genServer(t, &stubGen{}, true)
	png := append([]byte("\x89PNG"), 1)
	if rec := postImage(t, s, "wrong", "image/png", png); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/black", "wrong", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated black: %d", rec.Code)
	}
	dock := mintDock(t, s, testToken, "dev")
	if rec := postImage(t, s, dock, "image/png", png); rec.Code != http.StatusForbidden {
		t.Fatalf("a dock token uploaded a picture: %d", rec.Code)
	}
	if rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/black", dock, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a dock token prepared black: %d", rec.Code)
	}
}

// ------------------------------------------------------------------ video --

var mp4Bytes = append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00"), bytes.Repeat([]byte{1}, 200)...)

func postVideo(t *testing.T, s *Server, token, ctype string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/channels/dev/fallback/video", body)
	req.Header.Set("Authorization", "Bearer "+token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// zeros is an endless stream of zero bytes, so that a huge upload costs no memory.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestTheUploadLimitsAreTheGeneratorsOwn(t *testing.T) {
	if maxVideoUpload != fallbackgen.MaxVideoBytes || maxImageUpload != fallbackgen.MaxImageBytes {
		t.Fatalf("the HTTP limits (%d, %d) differ from the generator's (%d, %d)", maxVideoUpload, maxImageUpload, fallbackgen.MaxVideoBytes, fallbackgen.MaxImageBytes)
	}
}

func TestAVideoIsAcceptedAndHandedToTheGenerator(t *testing.T) {
	g := &stubGen{release: make(chan struct{})}
	s := genServer(t, g, true)
	rec := postVideo(t, s, testToken, "video/mp4", bytes.NewReader(mp4Bytes))
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"state":"working"`) {
		t.Fatalf("video: %d %s", rec.Code, rec.Body)
	}
	var got []byte
	var kind relay.GenKind
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		g.mu.Lock()
		got, kind = g.got, g.kind
		g.mu.Unlock()
		if len(got) > 0 {
			break
		}
	}
	if !bytes.Equal(got, mp4Bytes) || kind != relay.GenVideo {
		t.Fatalf("the generator got %d bytes of kind %q", len(got), kind)
	}
	// While it works, another upload is turned away before its bytes are read.
	rec = postVideo(t, s, testToken, "video/webm", iotest.ErrReader(errors.New("the body must not be read")))
	if rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeGenerationBusy {
		t.Fatalf("a second video: %d %s", rec.Code, rec.Body)
	}
	close(g.release)
}

func TestVideoUploadsAreValidated(t *testing.T) {
	s := genServer(t, &stubGen{}, true)
	cases := []struct {
		name, ctype string
		body        io.Reader
		want        int
		code        string
		detail      string
	}{
		{"no content type", "", bytes.NewReader(mp4Bytes), http.StatusUnsupportedMediaType, codeUnsupportedMedia, ""},
		{"json instead", "application/json", bytes.NewReader(mp4Bytes), http.StatusUnsupportedMediaType, codeUnsupportedMedia, ""},
		{"a picture type", "image/png", bytes.NewReader(mp4Bytes), http.StatusUnsupportedMediaType, codeUnsupportedMedia, ""},
		{"not a video", "video/mp4", strings.NewReader("hello"), http.StatusBadRequest, codeUnsupportedVideo, "This is not a supported video file"},
		{"a picture sent as a video", "application/octet-stream", bytes.NewReader([]byte("\x89PNG\r\n\x1a\n")), http.StatusBadRequest, codeUnsupportedVideo, "This is not a supported video file"},
		{"empty", "video/mp4", bytes.NewReader(nil), http.StatusBadRequest, codeUnsupportedVideo, "This is not a supported video file"},
		{"too large", "video/mp4", io.LimitReader(zeros{}, maxVideoUpload+10), http.StatusRequestEntityTooLarge, codeTooLarge, "100 MB"},
	}
	for _, c := range cases {
		rec := postVideo(t, s, testToken, c.ctype, c.body)
		p := problemOf(t, rec)
		if rec.Code != c.want || p.Code != c.code || !strings.Contains(p.Detail, c.detail) {
			t.Errorf("%s: got %d %s, want %d %s containing %q", c.name, rec.Code, rec.Body, c.want, c.code, c.detail)
		}
	}
	// A picture of the allowed size is still too large for the picture route's limit,
	// and the video allowance does not leak to other routes.
	big := bytes.Repeat([]byte("x"), 100<<10)
	if rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/output", testToken, `{"confirmMode":"`+string(big)+`"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a large JSON body: %d", rec.Code)
	}
	if rec := postImage(t, s, testToken, "image/png", append([]byte("\x89PNG"), bytes.Repeat([]byte{0}, maxImageUpload+10)...)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("an oversized picture: %d", rec.Code)
	}
}

func TestAVideoIsRefusedBeforeTheUploadWhenNothingCanBeDoneWithIt(t *testing.T) {
	never := iotest.ErrReader(errors.New("the body must not be read"))
	// OBS has never connected: the relay does not know the encoder settings.
	s := genServer(t, &stubGen{}, false)
	if rec := postVideo(t, s, testToken, "video/mp4", never); rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeGenerationNA {
		t.Fatalf("needs OBS: %d %s", rec.Code, rec.Body)
	}
	// FFmpeg missing.
	s = genServer(t, &stubGen{availErr: errors.New("no ffmpeg")}, true)
	if rec := postVideo(t, s, testToken, "video/mp4", never); rec.Code != http.StatusServiceUnavailable || problemOf(t, rec).Code != codeGenerationNA {
		t.Fatalf("no ffmpeg: %d %s", rec.Code, rec.Body)
	}
	// Preparing is not set up at all.
	plain, _ := newTestServerCfg(t, publish.ModeLocal, relay.Config{ClipDir: t.TempDir()})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/channels/dev/fallback/video", never)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "video/mp4")
	rec := httptest.NewRecorder()
	plain.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || problemOf(t, rec).Code != codeGenerationNA {
		t.Fatalf("not set up: %d %s", rec.Code, rec.Body)
	}
}

func TestUploadingAVideoIsPartOfManagingAChannel(t *testing.T) {
	s := genServer(t, &stubGen{}, true)
	if rec := postVideo(t, s, "wrong", "video/mp4", bytes.NewReader(mp4Bytes)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", rec.Code)
	}
	dock := mintDock(t, s, testToken, "dev")
	if rec := postVideo(t, s, dock, "video/mp4", bytes.NewReader(mp4Bytes)); rec.Code != http.StatusForbidden {
		t.Fatalf("a dock token uploaded a video: %d", rec.Code)
	}
}

// A real server cuts a request off after a few seconds of reading or writing. A
// picture or a video over a slow link takes longer, and both the reading of the
// body and the writing of the answer have to be allowed to.
func TestASlowUploadSurvivesTheServersShortTimeouts(t *testing.T) {
	for _, c := range []struct {
		name, path, ctype string
		body              []byte
	}{
		{"picture", "/api/v1/channels/dev/fallback/image", "image/png", append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{1}, 4000)...)},
		{"video", "/api/v1/channels/dev/fallback/video", "video/mp4", mp4Bytes},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &stubGen{release: make(chan struct{})}
			defer close(g.release)
			s := genServer(t, g, true)
			srv := httptest.NewUnstartedServer(s.Handler())
			srv.Config.ReadTimeout = 300 * time.Millisecond
			srv.Config.WriteTimeout = 300 * time.Millisecond
			srv.Start()
			defer srv.Close()
			pr, pw := io.Pipe()
			go func() {
				// Four pieces over a second: longer than either timeout.
				n := len(c.body) / 4
				for i := 0; i < 4; i++ {
					end := (i + 1) * n
					if i == 3 {
						end = len(c.body)
					}
					_, _ = pw.Write(c.body[i*n : end])
					time.Sleep(300 * time.Millisecond)
				}
				pw.Close()
			}()
			req, _ := http.NewRequest(http.MethodPost, srv.URL+c.path, pr)
			req.Header.Set("Authorization", "Bearer "+testToken)
			req.Header.Set("Content-Type", c.ctype)
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("a slow %s upload failed: %v", c.name, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusAccepted {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("a slow %s upload: %d %s", c.name, resp.StatusCode, b)
			}
		})
	}
}

func TestTheFallbackCanBeDeleted(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	if rec := do(t, s, http.MethodDelete, "/api/v1/channels/dev/fallback", testToken, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE fallback: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, http.MethodDelete, "/api/v1/channels/dev/fallback", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a token: %d", rec.Code)
	}
}

func TestSavedUploadsAreUsedWithoutANewUploadAndDeletedByKind(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	// ?use=saved: the picture or video uploaded before. Nothing was uploaded here, so there is none
	// (or the channel cannot prepare anything at all in this test); never the 415 of a bad body.
	for _, kind := range []string{"image", "video"} {
		rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/fallback/"+kind+"?use=saved", testToken, "")
		if rec.Code == http.StatusUnsupportedMediaType || rec.Code == http.StatusAccepted {
			t.Fatalf("POST fallback/%s with no body: %d %s", kind, rec.Code, rec.Body)
		}
	}
	for _, kind := range []string{"image", "video", ""} {
		path := "/api/v1/channels/dev/fallback"
		if kind != "" {
			path += "?kind=" + kind
		}
		if rec := do(t, s, http.MethodDelete, path, testToken, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := do(t, s, http.MethodDelete, "/api/v1/channels/dev/fallback?kind=recording", testToken, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown kind: %d", rec.Code)
	}
}
