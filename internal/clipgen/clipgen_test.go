package clipgen

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fallbackgen"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

const capturePath = "../../testdata/obs-nvenc-8s.flv"

func need(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(capturePath); err != nil {
		t.Skipf("the real OBS capture is not available: %v", err)
	}
	if err := fallbackgen.Available(""); err != nil {
		t.Skipf("FFmpeg with libx265 is not available: %v", err)
	}
}

func waitFor(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// feedOBS replays the first seconds of the real capture into the channel.
func feedOBS(t *testing.T, ch *relay.Channel, seconds int64) *relay.IngestHandle {
	t.Helper()
	f, err := os.Open(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fr, err := media.NewFLVReader(f)
	if err != nil {
		t.Fatal(err)
	}
	h, err := ch.AttachIngest(nil)
	if err != nil {
		t.Fatal(err)
	}
	for {
		tag, err := fr.ReadTag()
		if err != nil || int64(tag.Timestamp) > seconds*1000 {
			break
		}
		if h.Push(tag.Type, tag.Timestamp, tag.Body) != nil {
			break
		}
	}
	return h
}

func testPicture(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 255 / w), G: uint8(y * 255 / h), B: 140, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func gen(ch *relay.Channel) relay.GenerationStatus {
	st, err := ch.Status()
	if err != nil {
		return relay.GenerationStatus{}
	}
	return st.Generation
}

// TestTheRelayLearnsOBSAndPreparesFallbacksItself runs the whole path against
// a real OBS capture: no fallback is configured, OBS streams for a few
// seconds, the relay learns the encoder settings, prepares a black screen on
// its own, saves everything, and after a restart can prepare an image without
// OBS being connected.
func TestTheRelayLearnsOBSAndPreparesFallbacksItself(t *testing.T) {
	need(t)
	dir := filepath.Join(t.TempDir(), "clips")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ch := relay.NewChannel("gen", relay.Config{ClipDir: dir, MinClipSeconds: 4, Generator: New(""), PadKbps: 3000})
	if g := gen(ch); g.Available || g.Reason != "needs_obs" {
		t.Fatalf("before OBS: %+v", g)
	}
	if err := ch.StartGeneration(relay.GenBlack, nil); err != relay.ErrGenerationNeedsOBS {
		t.Fatalf("before OBS: err = %v", err)
	}
	h := feedOBS(t, ch, 6)
	waitFor(t, "the black fallback to be prepared on its own", 60*time.Second, func() bool {
		st, err := ch.Status()
		return err == nil && st.Fallback.Loaded
	})
	st, _ := ch.Status()
	if st.Fallback.Source != "black" || st.Generation.State != relay.GenIdle || !st.Generation.Available || st.Generation.Error != "" {
		t.Fatalf("after the automatic black screen: %+v %+v", st.Fallback, st.Generation)
	}
	if st.Fallback.DurationMs < 7500 {
		t.Fatalf("clip is %d ms", st.Fallback.DurationMs)
	}
	// Padded like a constant-bitrate encoder: about 3 Mbps over 8 s, not a few KB.
	if kbps := float64(st.Fallback.Bytes) * 8 / float64(st.Fallback.DurationMs); kbps < 2400 || kbps > 4200 {
		t.Fatalf("the clip averages %.0f kbps, want about 3000", kbps)
	}
	for _, f := range []string{"reference.bin", "fallback.flv", "fallback.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s was not saved: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "fallback.generating.tmp")); !os.IsNotExist(err) {
		t.Fatal("the temporary file was left behind")
	}
	// A second request while nothing runs works; two at once do not.
	if err := ch.StartGeneration(relay.GenBlack, nil); err != nil {
		st, _ := ch.Status()
		for _, e := range st.Events {
			t.Logf("event: %s", e.Message)
		}
		t.Fatal(err)
	}
	if err := ch.StartGeneration(relay.GenBlack, nil); err != relay.ErrGenerationBusy {
		t.Fatalf("second request: %v", err)
	}
	waitFor(t, "the second job", 60*time.Second, func() bool { return gen(ch).State == relay.GenIdle })
	// The real compatibility gate accepts the clip against the live stream.
	if err := ch.Start(testTarget()); err != nil {
		t.Fatalf("starting with the prepared fallback: %v", err)
	}
	if err := ch.Stop(); err != nil {
		t.Fatal(err)
	}
	h.Close()
	ch.Close()

	// A restart: the saved clip comes back with its source, and the saved
	// encoder settings let an image be prepared with OBS not connected.
	clip, err := relay.LoadSavedClip(dir, relay.DefaultClipLimits)
	if err != nil || clip.Source != "black" {
		t.Fatalf("saved clip: %v %+v", err, clip)
	}
	ch2 := relay.NewChannel("gen", relay.Config{ClipDir: dir, MinClipSeconds: 4, Generator: New("")})
	defer ch2.Close()
	if g := gen(ch2); !g.Available {
		t.Fatalf("after a restart the saved settings were not used: %+v", g)
	}
	if err := ch2.StartGeneration(relay.GenImage, []byte("not an image")); err == nil {
		t.Fatal("a non-image was accepted")
	}
	if err := ch2.StartGeneration(relay.GenImage, testPicture(1920, 1080)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the image fallback", 90*time.Second, func() bool {
		st, err := ch2.Status()
		return err == nil && st.Generation.State == relay.GenIdle && st.Generation.Error == "" && st.Fallback.Loaded && st.Fallback.Source == "image"
	})
	again, err := relay.LoadSavedClip(dir, relay.DefaultClipLimits)
	if err != nil || again.Source != "image" {
		t.Fatalf("saved image clip: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fallback-image.bin")); err != nil {
		t.Fatalf("the picture was not kept for later regeneration: %v", err)
	}
}

func TestReferencesSurviveARoundTripWithTheSameKey(t *testing.T) {
	need(t)
	g := New("")
	o := g.NewObserver()
	f, _ := os.Open(capturePath)
	defer f.Close()
	fr, _ := media.NewFLVReader(f)
	for {
		tag, err := fr.ReadTag()
		if err != nil || tag.Timestamp > 6000 {
			break
		}
		o.Add(tag.Type, int64(tag.Timestamp), tag.Body)
	}
	ref, ready, err := o.Reference()
	if err != nil || !ready {
		t.Fatalf("reference: %v %v", ready, err)
	}
	b, err := g.MarshalReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	back, err := g.UnmarshalReference(b)
	if err != nil {
		t.Fatal(err)
	}
	if g.ReferenceKey(ref) == "" || g.ReferenceKey(ref) != g.ReferenceKey(back) {
		t.Fatal("the key changed across a save and load")
	}
	// The restored reference still generates.
	if _, err := g.Generate(t.Context(), back, relay.GenBlack, nil, 0); err != nil {
		t.Fatalf("generating from a restored reference: %v", err)
	}
	if _, err := g.UnmarshalReference([]byte("garbage")); err == nil {
		t.Fatal("garbage was accepted")
	}
}

func testTarget() publish.Target {
	// A local test sink address: the development lock allows it, and nothing is
	// listening, so the session only has to start (the gate is what is tested).
	return publish.Target{ServerURL: "rtmp://127.0.0.1:1/app", Key: "synthetic-test-key", Mode: publish.ModeLocal}
}

// testVideo has FFmpeg make a small moving test video (an MP4) for the upload.
func testVideo(t *testing.T, seconds int) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "v.mp4")
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=320x180:rate=30:duration=%d", seconds),
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv", out}
	if b, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Skipf("cannot make a test video: %v %s", err, strings.TrimSpace(string(b)))
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAnUploadedVideoBecomesTheFallbackThroughTheRelay runs the upload path with
// the real generator against a real OBS capture: the relay learns the encoder
// settings, a video is checked and prepared in the background, saved for later,
// installed as the fallback, and the real compatibility gate accepts it against
// the live stream.
func TestAnUploadedVideoBecomesTheFallbackThroughTheRelay(t *testing.T) {
	need(t)
	dir := filepath.Join(t.TempDir(), "clips")
	tmp := filepath.Join(t.TempDir(), "tmp")
	gen := New("")
	gen.TempDir = tmp
	ch := relay.NewChannel("vid", relay.Config{ClipDir: dir, MinClipSeconds: 1, Generator: gen, PadKbps: 3000, AutoBlackDelay: time.Hour})
	defer ch.Close()
	h := feedOBS(t, ch, 6)
	defer h.Close()
	waitFor(t, "the relay to learn the encoder settings", 30*time.Second, func() bool { return gauge(ch).Available })

	// What is wrong with a file is said, and nothing is started.
	err := ch.StartGeneration(relay.GenVideo, []byte("this is not a video file at all"))
	if !errors.Is(err, relay.ErrGenerationBadRequest) || !strings.Contains(relay.BadRequestReason(err), "not a supported video") {
		t.Fatalf("a bad file: %v", err)
	}
	if err := ch.StartGeneration(relay.GenVideo, testVideo(t, 3)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the video to be prepared", 120*time.Second, func() bool {
		st, err := ch.Status()
		return err == nil && st.Generation.State == relay.GenIdle && (st.Fallback.Source == "video" || st.Generation.Error != "")
	})
	st, _ := ch.Status()
	if st.Generation.Error != "" || st.Fallback.Source != "video" || !st.Fallback.Loaded {
		t.Fatalf("after the upload: %+v %+v", st.Fallback, st.Generation)
	}
	if st.Fallback.DurationMs < 3900 || st.Fallback.DurationMs > 4100 {
		t.Fatalf("clip is %d ms, want 4000 (two keyframe intervals)", st.Fallback.DurationMs)
	}
	if _, err := os.Stat(filepath.Join(dir, "fallback-video.bin")); err != nil {
		t.Fatalf("the upload was not kept for later preparation: %v", err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("temporary files were left behind: %v", left)
	}
	clip, err := relay.LoadSavedClip(dir, relay.DefaultClipLimits)
	if err != nil || clip.Source != "video" {
		t.Fatalf("saved clip: %v %+v", err, clip)
	}
	if err := ch.Start(testTarget()); err != nil {
		t.Fatalf("starting with the video as fallback: %v", err)
	}
	if err := ch.Stop(); err != nil {
		t.Fatal(err)
	}
}

func gauge(ch *relay.Channel) relay.GenerationStatus {
	st, err := ch.Status()
	if err != nil {
		return relay.GenerationStatus{}
	}
	return st.Generation
}

// One video at a time on the whole host: another is turned away with a message.
func TestOnlyOneVideoIsPreparedAtATimeOnTheHost(t *testing.T) {
	need(t)
	g := New("")
	o := g.NewObserver()
	f, _ := os.Open(capturePath)
	defer f.Close()
	fr, _ := media.NewFLVReader(f)
	for {
		tag, err := fr.ReadTag()
		if err != nil || tag.Timestamp > 6000 {
			break
		}
		o.Add(tag.Type, int64(tag.Timestamp), tag.Body)
	}
	ref, _, err := o.Reference()
	if err != nil {
		t.Fatal(err)
	}
	videoSlot.Lock()
	_, err = g.Generate(t.Context(), ref, relay.GenVideo, []byte("x"), 0)
	videoSlot.Unlock()
	if !errors.Is(err, errVideoBusy) {
		t.Fatalf("a second video while one is being prepared: %v", err)
	}
}
