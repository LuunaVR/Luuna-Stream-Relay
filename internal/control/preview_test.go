package control

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/preview"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

type fakePreviewer struct {
	err     error
	frags   [][]byte
	source  string
	closed  bool
	convert error
	endWith error

	lastFallback bool
}

func (f *fakePreviewer) CanConvert() error { return f.convert }
func (f *fakePreviewer) Open(_ *relay.Channel, fallback bool) (*preview.Stream, error) {
	f.lastFallback = fallback
	if f.err != nil {
		return nil, f.err
	}
	i := 0
	return preview.NewStream("avc1.42C01F", f.source, []byte("INIT"), func(ctx context.Context) ([]byte, error) {
		if i < len(f.frags) {
			i++
			return f.frags[i-1], nil
		}
		if f.endWith != nil {
			return nil, f.endWith
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}, func() { f.closed = true }), nil
}

const previewPath = "/api/v1/channels/dev/preview"

func TestPreviewIsOffUntilTheRelayHasIt(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodGet, previewPath, testToken, "")
	if rec.Code != http.StatusServiceUnavailable || problemOf(t, rec).Code != codeUnavailable {
		t.Fatalf("no previewer: %d %s", rec.Code, rec.Body)
	}
	if info := do(t, s, http.MethodGet, "/api/v1/channels/dev", testToken, "").Body.String(); !strings.Contains(info, `"preview":false`) {
		t.Fatalf("the channel should say there is no preview: %s", info)
	}
	s.SetPreview(&fakePreviewer{})
	if info := do(t, s, http.MethodGet, "/api/v1/channels/dev", testToken, "").Body.String(); !strings.Contains(info, `"preview":true`) {
		t.Fatalf("the channel should offer a preview: %s", info)
	}
	s.SetPreview(&fakePreviewer{convert: preview.ErrConvertUnavailable})
	if info := do(t, s, http.MethodGet, "/api/v1/channels/dev", testToken, "").Body.String(); !strings.Contains(info, `"preview":false`) {
		t.Fatalf("without FFmpeg there is no preview: %s", info)
	}
	if rec := do(t, s, http.MethodGet, previewPath, testToken, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without FFmpeg: %d", rec.Code)
	}
}

func TestPreviewStreamsTheInitSegmentAndFragmentsWithTheCodecInTheHeaders(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	fp := &fakePreviewer{source: "input", frags: [][]byte{[]byte("one"), []byte("two")}, endWith: io.EOF}
	s.SetPreview(fp)
	rec := do(t, s, http.MethodGet, previewPath, testToken, "")
	h := rec.Header()
	if rec.Code != http.StatusOK || h.Get("Content-Type") != "video/mp4" || h.Get("X-Codec") != "avc1.42C01F" || h.Get("X-Preview-Source") != "input" || h.Get("X-Preview-Max-Seconds") != "60" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers: %d %v", rec.Code, h)
	}
	if rec.Body.String() != "INITonetwo" {
		t.Fatalf("body %q, want the init segment then the fragments", rec.Body)
	}
	if !fp.closed {
		t.Fatal("the preview was not closed when the stream ended")
	}
}

func TestPreviewMapsItsErrors(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	fp := &fakePreviewer{}
	s.SetPreview(fp)
	for _, c := range []struct {
		err  error
		code int
		prob string
	}{
		{relay.ErrNoInput, http.StatusConflict, codeNoInput},
		{preview.ErrBusy, http.StatusServiceUnavailable, codeUnavailable},
		{preview.ErrConvertUnavailable, http.StatusServiceUnavailable, codeUnavailable},
		{io.ErrUnexpectedEOF, http.StatusServiceUnavailable, codeUnavailable},
	} {
		fp.err = c.err
		rec := do(t, s, http.MethodGet, previewPath, testToken, "")
		if rec.Code != c.code || problemOf(t, rec).Code != c.prob {
			t.Errorf("%v: %d %s, want %d %s", c.err, rec.Code, rec.Body, c.code, c.prob)
		}
	}
	if rec := do(t, s, http.MethodGet, previewPath, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("without a token: %d", rec.Code)
	}
}

func TestPreviewOfTheFallbackIsAskedForByName(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	fp := &fakePreviewer{source: "fallback", endWith: io.EOF}
	s.SetPreview(fp)
	if rec := do(t, s, http.MethodGet, previewPath, testToken, ""); rec.Code != http.StatusOK || fp.lastFallback {
		t.Fatalf("plain: %d, fallback=%v", rec.Code, fp.lastFallback)
	}
	if rec := do(t, s, http.MethodGet, previewPath+"?source=fallback", testToken, ""); rec.Code != http.StatusOK || !fp.lastFallback {
		t.Fatalf("?source=fallback: %d, fallback=%v", rec.Code, fp.lastFallback)
	}
	if rec := do(t, s, http.MethodGet, previewPath+"?source=other", testToken, ""); rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeInvalidRequest {
		t.Fatalf("?source=other: %d %s", rec.Code, rec.Body)
	}
	fp.err = relay.ErrNoInput
	rec := do(t, s, http.MethodGet, previewPath+"?source=fallback", testToken, "")
	if rec.Code != http.StatusConflict || problemOf(t, rec).Code != codeNoInput || !strings.Contains(rec.Body.String(), "no fallback") {
		t.Fatalf("no fallback: %d %s", rec.Code, rec.Body)
	}
}
