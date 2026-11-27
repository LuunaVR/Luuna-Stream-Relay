package preview

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// A prepared clip is converted to the kept 480p preview once, and watching it only plays the file.
func TestAClipIsConvertedToAKeptPreviewAndPlayedFromTheFile(t *testing.T) {
	ffmpegPath(t)
	svc := New("")
	if err := svc.CanConvert(); err != nil {
		t.Skipf("no H.264 encoder: %v", err)
	}
	f, err := os.Open(capturePath)
	if err != nil {
		t.Skipf("the real OBS capture is not available: %v", err)
	}
	defer f.Close()
	clip, err := relay.LoadClipFLV("fallback", f, relay.ClipLimits{MaxBytes: 512 << 20})
	if err != nil {
		t.Skipf("the capture is not usable as a clip: %v", err)
	}
	clip.Source = "video"
	dir := t.TempDir()
	out := filepath.Join(dir, ClipPreviewName("video"))
	if _, ok := ClipPreviewPath(dir, "video"); ok {
		t.Fatal("a preview before it was made")
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := svc.ConvertClip(ctx, clip, out); err != nil {
		t.Fatal(err)
	}
	t.Logf("converted a %.1f s clip in %s", float64(clip.Duration)/1000, time.Since(start))
	if _, ok := ClipPreviewPath(dir, "video"); !ok {
		t.Fatal("no preview file")
	}
	if _, err := os.Stat(out + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("a temporary file was left")
	}

	// It is 480p H.264 with the clip's sound, as long as the clip.
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	codec, w, h, frames, text := decode(t, data)
	if codec != "h264" || h != 480 || w < 840 || w > 860 || frames < 100 {
		t.Fatalf("decoded as %s %dx%d with %d frames", codec, w, h, frames)
	}
	if !regexp.MustCompile(`Audio: aac`).MatchString(text) {
		t.Fatalf("the preview has no sound: %s", text)
	}

	// Watching plays the file: the codec says picture and sound, the first fragments come at once.
	st, err := svc.openFile(out)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.Source != "fallback" || !strings.HasPrefix(st.Codec, "avc1.") || !strings.HasSuffix(st.Codec, ",mp4a.40.2") {
		t.Fatalf("source %q codec %q", st.Source, st.Codec)
	}
	began := time.Now()
	nctx, ncancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer ncancel()
	for i := 0; i < 5; i++ {
		if frag, err := st.Next(nctx); err != nil || len(frag) == 0 {
			t.Fatalf("fragment %d: %v", i, err)
		}
	}
	if time.Since(began) > 500*time.Millisecond {
		t.Fatalf("the first fragments were not sent at once: %s", time.Since(began))
	}
}
