package control

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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
}

type stubObs struct{}

func (stubObs) Add(uint8, int64, []byte)             {}
func (stubObs) Reference() (any, bool, error)        { return nil, false, nil }
func (g *stubGen) Available() error                  { return g.availErr }
func (g *stubGen) NewObserver() relay.StreamObserver { return stubObs{} }
func (g *stubGen) Generate(ctx context.Context, ref any, kind relay.GenKind, image []byte, padKbps int) ([]byte, error) {
	g.mu.Lock()
	g.got = image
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
