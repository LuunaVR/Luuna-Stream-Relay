package control

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

type stubOBS struct {
	w, h, fps int
	err       error
}

func (o *stubOBS) PrepareOBS(_ context.Context, id string, w, h, fps int) ([]byte, error) {
	o.w, o.h, o.fps = w, h, fps
	if o.err != nil {
		return nil, o.err
	}
	return []byte(`{"meta": {"config_id": "x"}}`), nil
}

func newEBServer(t *testing.T, eb bool) *Server {
	t.Helper()
	ch := relay.NewChannel("dev", relay.Config{})
	t.Cleanup(ch.Close)
	s, err := New(map[string]ChannelEntry{"dev": {Channel: ch, Mode: publish.ModeLocal, EnhancedBroadcasting: eb,
		Target: func() (publish.Target, error) { return publish.Target{}, errors.New("not used") }}}, testToken, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTheSettingsForOBSAreMadeForTheVideoSizeAsked(t *testing.T) {
	s := newEBServer(t, true)
	o := &stubOBS{}
	s.SetOBSConfig(o)
	rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/obs-settings?width=2560&height=1440&fps=60", testToken, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "config_id") || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if o.w != 2560 || o.h != 1440 || o.fps != 60 {
		t.Fatalf("made for %dx%d@%d", o.w, o.h, o.fps)
	}
	// Nothing asked for: 1080p60.
	do(t, s, http.MethodGet, "/api/v1/channels/dev/obs-settings", testToken, "")
	if o.w != 1920 || o.h != 1080 || o.fps != 60 {
		t.Fatalf("default: %dx%d@%d", o.w, o.h, o.fps)
	}
	for _, q := range []string{"?width=abc", "?width=100", "?fps=500", "?height=99999"} {
		if rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/obs-settings"+q, testToken, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/obs-settings", "", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("without a token: %d", rec.Code)
	}
	o.err = errors.New("stream key unavailable")
	if rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/obs-settings", testToken, ""); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "stream key unavailable") {
		t.Errorf("a failure: %d %s", rec.Code, rec.Body)
	}
}

func TestTheSettingsForOBSAreOnlyForEnhancedBroadcastingChannels(t *testing.T) {
	s := newEBServer(t, false)
	s.SetOBSConfig(&stubOBS{})
	if rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/obs-settings", testToken, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("a channel without Enhanced Broadcasting: %d", rec.Code)
	}
}
