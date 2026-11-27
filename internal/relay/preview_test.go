package relay

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// A preview needs something to show, and opening another replaces the open one (so
// closing the window and opening it again is never refused as "busy").
func TestPreviewNeedsSomethingToShowAndANewOneReplacesTheOpenOne(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if _, err := h.ch.OpenPreview(); !errors.Is(err, ErrNoInput) {
		t.Fatalf("a preview with no OBS, no stream and no fallback: %v", err)
	}
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	first, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatalf("a second preview: %v", err)
	}
	select {
	case <-first.Done():
	case <-time.After(time.Second):
		t.Fatal("the first preview was not replaced")
	}
	second.Close()
	third, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatalf("a preview after closing: %v", err)
	}
	third.Close()
}

// With no OBS and no stream the preview is the fallback itself: nothing goes to the
// destination for it. It loops at the clip's own pace, and ends when OBS connects.
func TestPreviewOfTheFallbackWhenOBSIsNotThere(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	feed, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatalf("a preview of the fallback: %v", err)
	}
	defer feed.Close()
	if !feed.FromClip || feed.FromInput {
		t.Fatalf("fromClip=%v fromInput=%v", feed.FromClip, feed.FromInput)
	}
	var first PreviewFrame
	select {
	case first = <-feed.Frames:
	case <-time.After(2 * time.Second):
		t.Fatal("no frame of the fallback")
	}
	if !first.Key || len(first.Payload) == 0 {
		t.Fatalf("the first frame of the fallback: key=%v, %d bytes", first.Key, len(first.Payload))
	}
	last := first.DTS
	n := 0
	deadline := time.After(1500 * time.Millisecond)
loop:
	for {
		select {
		case fr := <-feed.Frames:
			n++
			if fr.DTS <= last {
				t.Fatalf("timestamps do not increase: %d after %d", fr.DTS, last)
			}
			last = fr.DTS
		case <-deadline:
			break loop
		}
	}
	if n < 20 || n > 120 { // the clip plays at its own speed, not faster
		t.Fatalf("%d frames in 1.5 s", n)
	}
	if st, _ := h.ch.Status(); st.Output != OutputIdle {
		t.Fatalf("the preview started an outgoing stream: %v", st.Output)
	}
	// OBS connects: the preview of the fallback ends, and a new one shows OBS.
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	select {
	case <-feed.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the preview of the fallback did not end when OBS connected")
	}
	time.Sleep(700 * time.Millisecond)
	next, err := h.ch.OpenPreview()
	if err != nil || !next.FromInput {
		t.Fatalf("after OBS connected: %v fromInput=%v", err, next != nil && next.FromInput)
	}
	next.Close()
}

// The streamer can look at their fallback whatever else is going on: OBS sending, a stream
// running. It is not moved when OBS connects or the stream starts, and it ends when the
// fallback clip is replaced.
func TestTheFallbackCanBePreviewedWhileOBSIsSendingAndEndsWhenTheClipChanges(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if _, err := h.ch.OpenFallbackPreview(); !errors.Is(err, ErrNoInput) {
		t.Fatalf("with no fallback: %v", err)
	}
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	feed, err := h.ch.OpenFallbackPreview()
	if err != nil {
		t.Fatal(err)
	}
	defer feed.Close()
	if !feed.FromClip || !feed.Chosen || feed.FromInput {
		t.Fatalf("fromClip=%v chosen=%v fromInput=%v", feed.FromClip, feed.Chosen, feed.FromInput)
	}
	select {
	case fr := <-feed.Frames:
		if !fr.Key {
			t.Fatal("the first frame is not a keyframe")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no frame of the fallback")
	}
	// OBS is live and the preview stays on the fallback.
	time.Sleep(700 * time.Millisecond)
	select {
	case <-feed.Done():
		t.Fatal("the preview of the fallback ended while OBS was live")
	default:
	}
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-feed.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the preview did not end when the fallback was replaced")
	}
}

// The preview carries the sound: AAC frames of the first audio track, starting with the picture.
func TestThePreviewCarriesTheSoundFromTheFirstPicture(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 120)); err != nil {
		t.Fatal(err)
	}
	feed, err := h.ch.OpenFallbackPreview()
	if err != nil {
		t.Fatal(err)
	}
	defer feed.Close()
	if feed.Audio == nil || len(feed.Stream.AudioConfig) < 2 || feed.Stream.AudioConfig[0]>>3 != 2 {
		t.Fatalf("no sound in the feed: %v % x", feed.Audio != nil, feed.Stream.AudioConfig)
	}
	var first PreviewFrame
	select {
	case first = <-feed.Frames:
	case <-time.After(2 * time.Second):
		t.Fatal("no picture")
	}
	var n int
	last := int64(-1)
	deadline := time.After(1200 * time.Millisecond)
loop:
	for {
		select {
		case a := <-feed.Audio:
			if a.DTS < first.DTS-10 {
				t.Fatalf("sound at %d ms starts before the first picture at %d ms", a.DTS, first.DTS)
			}
			if a.DTS < last || len(a.Payload) == 0 {
				t.Fatalf("sound frame at %d ms after %d, %d bytes", a.DTS, last, len(a.Payload))
			}
			last = a.DTS
			n++
		case <-deadline:
			break loop
		}
	}
	if n < 30 { // 47 AAC frames a second at 48 kHz
		t.Fatalf("%d sound frames in 1.2 s", n)
	}
}

func TestTheFallbackCanBeDeletedAndTheBlackScreenReturns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	h := newHarness(t, Config{ClipDir: dir})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{clipFileName, sourceFileName, imageFileName, videoFileName} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.ch.DeleteFallback(""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{clipFileName, sourceFileName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s was not deleted", name)
		}
	}
	// The uploads stay: they are the person's, and choosing them again needs no upload.
	for _, name := range []string{imageFileName, videoFileName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s was deleted with the clip in use: %v", name, err)
		}
	}
	if st, _ := h.ch.Status(); st.Fallback.Loaded {
		t.Fatalf("the fallback is still loaded after deleting it: %+v", st.Fallback)
	}
	if st, _ := h.ch.Status(); !strings.Contains(eventText(st), "fallback deleted") {
		t.Fatalf("events: %s", eventText(st))
	}
}

// The feed starts at a keyframe, carries what a decoder needs, and ends with the stream.
func TestPreviewStartsAtAKeyframeAndEndsWithTheStream(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	feed, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatal(err)
	}
	defer feed.Close()
	if feed.Stream.Codec != media.FourCCHEVC || len(feed.Stream.Config) < 23 || feed.Stream.LengthSize < 1 {
		t.Fatalf("stream description: %+v", feed.Stream)
	}
	var first PreviewFrame
	select {
	case first = <-feed.Frames:
	case <-time.After(3 * time.Second):
		t.Fatal("no frame arrived")
	}
	if !first.Key || len(first.Payload) == 0 {
		t.Fatalf("the first frame must be a keyframe: key=%v, %d bytes", first.Key, len(first.Payload))
	}
	n, keys := 0, 0
	lastDTS := first.DTS
	deadline := time.After(1500 * time.Millisecond)
loop:
	for {
		select {
		case fr := <-feed.Frames:
			n++
			if fr.Key {
				keys++
			}
			if fr.DTS <= lastDTS {
				t.Fatalf("timestamps do not increase: %d after %d", fr.DTS, lastDTS)
			}
			lastDTS = fr.DTS
		case <-deadline:
			break loop
		}
	}
	if n < 10 || keys < 1 || keys > n {
		t.Fatalf("a normal feed carries every frame: %d frames, %d keyframes in 1.5 s", n, keys)
	}
	if first.DTS < 0 || first.CTS < 0 {
		t.Fatalf("timestamps of the first frame: DTS %d CTS %d", first.DTS, first.CTS)
	}
	if err := h.ch.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-feed.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the feed did not end with the stream")
	}
}

// A reader that never reads does not hold the stream up: the feed skips ahead and
// resumes at a keyframe.
func TestASlowPreviewReaderIsSkippedNotWaitedFor(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(300 * time.Millisecond)
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	feed, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatal(err)
	}
	defer feed.Close()
	time.Sleep(7 * time.Second) // never read: the queue (256 frames) overflows
	if feed.Skipped() == 0 {
		t.Fatal("nothing was skipped although the reader never read")
	}
	if st, err := h.ch.Status(); err != nil || st.Output != OutputLive {
		t.Fatalf("the stream was disturbed: %+v %v", st.Output, err)
	}
	// What is left starts at a keyframe.
	select {
	case fr := <-feed.Frames:
		if !fr.Key {
			t.Fatal("after skipping, the feed must resume at a keyframe")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no frame after skipping")
	}
}

// With no stream running the preview is what OBS sends; starting the stream ends it
// (the output has its own timeline) and a new one follows the output.
func TestPreviewOfTheInputBeforeTheStreamStarts(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(700 * time.Millisecond)
	feed, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatalf("a preview with OBS sending and no stream: %v", err)
	}
	if !feed.FromInput {
		t.Fatal("the feed should be of the input")
	}
	select {
	case fr := <-feed.Frames:
		if !fr.Key || len(fr.Payload) == 0 {
			t.Fatalf("the first frame of the input: key=%v, %d bytes", fr.Key, len(fr.Payload))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no frame from the input")
	}
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-feed.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the preview of the input did not end when the stream started")
	}
	h.waitSource(SourceIngest, 3*time.Second)
	out, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatalf("a preview once streaming: %v", err)
	}
	defer out.Close()
	if out.FromInput {
		t.Fatal("while streaming the feed should be of the output")
	}
	if err := h.ch.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-out.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the preview of the output did not end when the stream stopped")
	}
	// OBS is still sending: a new preview shows the input again.
	again, err := h.ch.OpenPreview()
	if err != nil || !again.FromInput {
		t.Fatalf("after stopping: %v, fromInput=%v", err, again != nil && again.FromInput)
	}
	again.Close()
}

func TestNoPreviewOnceOBSIsGone(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(600 * time.Millisecond)
	feed, err := h.ch.OpenPreview()
	if err != nil {
		t.Fatal(err)
	}
	f.disconnect()
	select {
	case <-feed.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the preview of the input did not end when OBS disconnected")
	}
	if _, err := h.ch.OpenPreview(); !errors.Is(err, ErrNoInput) {
		t.Fatalf("after OBS left: %v", err)
	}
}
