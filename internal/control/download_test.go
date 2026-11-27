package control

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const videoDownloadPath = "/api/v1/channels/alice/fallback/video"

// keepVideo puts an "uploaded video" (an MP4 header and some bytes) where the channel keeps it.
func (r *acctRig) keepVideo(channel string) []byte {
	r.t.Helper()
	data := append([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 2, 0}, bytes.Repeat([]byte{7}, 5000)...)
	if err := os.WriteFile(filepath.Join(r.clipDirs[channel], "fallback-video.bin"), data, 0o600); err != nil {
		r.t.Fatal(err)
	}
	return data
}

func TestTheOwnerCanDownloadTheirUploadedVideoOnceEveryTenMinutes(t *testing.T) {
	r := newAcctRig(t)
	want := r.keepVideo("alice")
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	r.s.videoDownloads.now = func() time.Time { return now }
	tok, _ := r.login("1001")

	rec := do(t, r.s, http.MethodGet, videoDownloadPath, tok, "")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("download: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	h := rec.Header()
	if h.Get("Content-Disposition") != `attachment; filename="fallback-video.mp4"` || h.Get("Content-Length") != strconv.Itoa(len(want)) || h.Get("Cache-Control") != "no-store" || h.Get("Accept-Ranges") != "none" {
		t.Fatalf("headers %v", h)
	}

	// Again, at once: not yet.
	now = now.Add(3*time.Minute + 30*time.Second)
	rec = do(t, r.s, http.MethodGet, videoDownloadPath, tok, "")
	if rec.Code != http.StatusTooManyRequests || problemOf(t, rec).Code != codeRateLimited {
		t.Fatalf("a second download: %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != "390" {
		t.Fatalf("Retry-After %q, want 390", got)
	}
	if !strings.Contains(rec.Body.String(), "6:30") {
		t.Fatalf("the answer does not say when: %s", rec.Body)
	}
	// A piecemeal request does not get around it.
	req := httptest.NewRequest(http.MethodGet, videoDownloadPath, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Range", "bytes=0-99")
	w := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("a range request: %d", w.Code)
	}

	// Ten minutes after the first one it works again.
	now = now.Add(6*time.Minute + 30*time.Second)
	if rec = do(t, r.s, http.MethodGet, videoDownloadPath, tok, ""); rec.Code != http.StatusOK {
		t.Fatalf("after ten minutes: %d %s", rec.Code, rec.Body)
	}
}

func TestOnlyTheOwnerOrAnAdminCanDownloadAndALinkAloneDoesNothing(t *testing.T) {
	r := newAcctRig(t)
	r.keepVideo("alice")
	owner, _ := r.login("1001")
	other, _ := r.login("1002") // another signed-in streamer
	dock := mintDock(t, r.s, owner, "alice")

	for name, c := range map[string]struct {
		token string
		want  int
	}{
		"no sign-in at all":     {"", http.StatusUnauthorized},
		"a wrong token":         {"nope", http.StatusUnauthorized},
		"another streamer":      {other, http.StatusNotFound}, // someone else's channel looks like it does not exist
		"the owner's dock link": {dock, http.StatusForbidden},
	} {
		if rec := do(t, r.s, http.MethodGet, videoDownloadPath, c.token, ""); rec.Code != c.want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, c.want)
		}
	}
	// The address by itself, with the credential in the address instead of the header: nothing.
	for _, q := range []string{"?token=" + owner, "?access_token=" + owner, "?bearer=" + owner} {
		if rec := do(t, r.s, http.MethodGet, videoDownloadPath+q, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", q, rec.Code)
		}
	}
	// None of that used up the owner's turn.
	if rec := do(t, r.s, http.MethodGet, videoDownloadPath, owner, ""); rec.Code != http.StatusOK {
		t.Fatalf("the owner: %d %s", rec.Code, rec.Body)
	}
}

func TestAnAdminCanDownloadAsOftenAsTheyLike(t *testing.T) {
	r := newAcctRig(t)
	r.keepVideo("alice")
	admin, _ := r.login("1004")
	for i := 0; i < 4; i++ {
		if rec := do(t, r.s, http.MethodGet, videoDownloadPath, admin, ""); rec.Code != http.StatusOK {
			t.Fatalf("admin download %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := do(t, r.s, http.MethodGet, videoDownloadPath, testToken, ""); rec.Code != http.StatusOK {
		t.Fatalf("operator token: %d", rec.Code)
	}
	// An admin's downloads do not use up the owner's turn either.
	owner, _ := r.login("1001")
	if rec := do(t, r.s, http.MethodGet, videoDownloadPath, owner, ""); rec.Code != http.StatusOK {
		t.Fatalf("the owner after an admin: %d", rec.Code)
	}
}

func TestDownloadingWithNothingUploadedIsNotFoundAndCostsNoTurn(t *testing.T) {
	r := newAcctRig(t)
	owner, _ := r.login("1001")
	if rec := do(t, r.s, http.MethodGet, videoDownloadPath, owner, ""); rec.Code != http.StatusNotFound || problemOf(t, rec).Code != codeNotFound {
		t.Fatalf("no video: %d %s", rec.Code, rec.Body)
	}
	r.keepVideo("alice")
	if rec := do(t, r.s, http.MethodGet, videoDownloadPath, owner, ""); rec.Code != http.StatusOK {
		t.Fatalf("after uploading: %d", rec.Code)
	}
}

func TestTheVideoExtensionFollowsWhatWasUploaded(t *testing.T) {
	for want, head := range map[string][]byte{
		".mp4":  []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00"),
		".mov":  []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00"),
		".webm": []byte("\x1a\x45\xdf\xa3\x9fB\x86\x81\x01B\xf7\x81\x01B\xf2\x81\x04B\xf3\x81\x08B\x82\x84webm"),
		".mkv":  []byte("\x1a\x45\xdf\xa3\x9fB\x86\x81\x01B\xf7\x81\x01B\xf2\x81\x04B\xf3\x81\x08B\x82\x88matroska"),
		".avi":  []byte("RIFF\x00\x00\x00\x00AVI LIST"),
		".bin":  []byte("who knows"),
	} {
		if got := videoExtension(head); got != want {
			t.Errorf("%q: %s, want %s", head[:8], got, want)
		}
	}
}
