package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

func recordingHarness(t *testing.T) (*harness, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clips")
	h := newHarness(t, Config{ClipDir: dir, MinClipSeconds: 2})
	return h, dir
}

func (h *harness) waitRecording(what string, timeout time.Duration, cond func(RecordingStatus) bool) RecordingStatus {
	h.t.Helper()
	var st Status
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st, _ = h.ch.Status()
		if cond(st.Recording) {
			return st.Recording
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("timeout waiting for %s; recording=%+v", what, st.Recording)
	return st.Recording
}

func TestRecordFallbackFromInputAndFailOverOnIt(t *testing.T) {
	t.Parallel()
	h, dir := recordingHarness(t)
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(500 * time.Millisecond)

	if err := h.ch.StartRecording(2); err != nil {
		t.Fatal(err)
	}
	h.waitRecording("recording to finish", 12*time.Second, func(r RecordingStatus) bool { return r.State == RecIdle && r.SavedAt != nil })

	st, _ := h.ch.Status()
	if !st.Fallback.Loaded || st.Fallback.Source != "recorded" || st.Fallback.DurationMs < 1900 || st.Fallback.DurationMs > 3200 {
		t.Fatalf("unexpected fallback after recording: %+v", st.Fallback)
	}
	if st.Recording.Error != "" {
		t.Fatalf("unexpected error %q", st.Recording.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, clipFileName)); err != nil {
		t.Fatal("the clip was not saved:", err)
	}
	if _, err := os.Stat(filepath.Join(dir, clipTempName)); !os.IsNotExist(err) {
		t.Fatal("the temporary recording file was left behind")
	}
	// The saved file loads again after a restart.
	if _, err := LoadClipFile(filepath.Join(dir, clipFileName), "recorded", DefaultClipLimits); err != nil {
		t.Fatal(err)
	}

	// Now use it: start the output, lose OBS, and the recorded clip plays.
	if err := h.ch.Start(publish.Target{ServerURL: h.sink.URL(), Key: "k", Mode: publish.ModeLocal}); err != nil {
		t.Fatalf("start with a recorded fallback must be accepted: %v", err)
	}
	h.waitSource(SourceIngest, 3*time.Second)
	time.Sleep(600 * time.Millisecond)
	f.disconnect()
	h.waitSource(SourceFallback, 3*time.Second)
	time.Sleep(4 * time.Second) // longer than the clip: it loops

	s := h.sink.Sessions()[0]
	assertNoViolations(t, s)
	assertAudioContinuous(t, s)
	// While the input is gone, frames still arrive, and their index goes back to
	// the start of the clip when it loops: they come from the recording.
	var maxIdx, loops int
	for _, fr := range videoFrames(t, s, h.log, false) {
		if fr.tag.Source != 1 {
			continue
		}
		if int(fr.tag.Index) < maxIdx-5 {
			loops++
		}
		maxIdx = max(maxIdx, int(fr.tag.Index))
	}
	if loops == 0 {
		t.Fatal("the recorded clip never looped on the output")
	}
}

func TestRecordingIsDiscardedWhenOBSDisconnects(t *testing.T) {
	t.Parallel()
	h, dir := recordingHarness(t)
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(500 * time.Millisecond)
	if err := h.ch.StartRecording(3); err != nil {
		t.Fatal(err)
	}
	h.waitRecording("recording to start", 3*time.Second, func(r RecordingStatus) bool { return r.State == RecRecording })
	f.disconnect()
	r := h.waitRecording("the recording to be discarded", 3*time.Second, func(r RecordingStatus) bool { return r.State == RecIdle && r.Error != "" })
	if !strings.Contains(r.Error, "disconnected") {
		t.Fatalf("unexpected reason %q", r.Error)
	}
	st, _ := h.ch.Status()
	if st.Fallback.Loaded {
		t.Fatal("a discarded recording must not become the fallback")
	}
	time.Sleep(300 * time.Millisecond)
	for _, name := range []string{clipFileName, clipTempName} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s exists after a discarded recording", name)
		}
	}
}

func TestCancelRecordingKeepsThePreviousClip(t *testing.T) {
	t.Parallel()
	h, dir := recordingHarness(t)
	if err := h.ch.SetClip(makeClip(t, testOptions(9, 1), 60)); err != nil {
		t.Fatal(err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(500 * time.Millisecond)
	if err := h.ch.StartRecording(5); err != nil {
		t.Fatal(err)
	}
	h.waitRecording("recording to start", 3*time.Second, func(r RecordingStatus) bool { return r.State == RecRecording })
	if err := h.ch.CancelRecording(); err != nil {
		t.Fatal(err)
	}
	if err := h.ch.CancelRecording(); err != nil { // idempotent
		t.Fatal(err)
	}
	st, _ := h.ch.Status()
	if st.Recording.State != RecIdle || !st.Fallback.Loaded || st.Fallback.Source == "recorded" {
		t.Fatalf("cancel changed the clip or left the recorder busy: %+v %+v", st.Recording, st.Fallback)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, clipTempName)); !os.IsNotExist(err) {
		t.Fatal("the temporary file survived a cancel")
	}
}

func TestRecordingRequestValidation(t *testing.T) {
	t.Parallel()
	// Not configured.
	h0 := newHarness(t, Config{})
	if err := h0.ch.StartRecording(16); err != ErrRecordingDisabled {
		t.Fatalf("got %v", err)
	}
	h, _ := recordingHarness(t)
	if err := h.ch.StartRecording(3); err != ErrRecordingNoInput {
		t.Fatalf("no input: got %v", err)
	}
	f := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer f.disconnect()
	time.Sleep(500 * time.Millisecond)
	for _, secs := range []int{0, 1, 61, 121, -5} {
		if err := h.ch.StartRecording(secs); err == nil || !strings.Contains(err.Error(), "between 2 and 60") {
			t.Fatalf("%d s: got %v", secs, err)
		}
	}
	if err := h.ch.StartRecording(3); err != nil {
		t.Fatal(err)
	}
	if err := h.ch.StartRecording(3); err != ErrRecordingBusy {
		t.Fatalf("second recording: got %v", err)
	}
}

// A recording that does not match the stream already going out must be refused:
// installing it would break the next failover.
func TestRecordedClipMustMatchTheRunningStream(t *testing.T) {
	t.Parallel()
	h, dir := recordingHarness(t)
	tmp := filepath.Join(dir, clipTempName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := makeClip(t, testOptions(1, 2), 60) // different encoder configuration
	_ = h.ch.do(func(now time.Time) {
		h.ch.rec = &recording{}
		h.ch.out.state = OutputLive
		h.ch.out.layout = makeClip(t, testOptions(1, 1), 60).Layout
		h.ch.onRecordResult(recResult{rec: h.ch.rec, clip: other, tmp: tmp}, now)
	})
	st, _ := h.ch.Status()
	if st.Fallback.Loaded || !strings.Contains(st.Recording.Error, "does not match the running stream") {
		t.Fatalf("mismatching recording was accepted: fallback=%+v error=%q", st.Fallback, st.Recording.Error)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("the rejected recording was left on disk")
	}
}
