package relay

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/synth"
)

// fakeGen is a ClipGenerator that needs no FFmpeg: it "learns" a reference after
// a number of video messages and hands back a synthetic clip.
type fakeGen struct {
	t        *testing.T
	availErr error
	refErr   error
	learnAt  int    // video messages before the reference is ready
	refName  string // key of the reference learned on the next connection
	genErr   error
	block    chan struct{} // when set, Generate waits for it
	opts     synth.Options
	calls    atomic.Int32
	mu       sync.Mutex
	kinds    []GenKind
	images   [][]byte
	pads     []int
}

func (f *fakeGen) Available() error { return f.availErr }

type fakeObs struct {
	f     *fakeGen
	name  string
	video int
}

func (f *fakeGen) NewObserver() StreamObserver {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &fakeObs{f: f, name: f.refName}
}

func (o *fakeObs) Add(msgType uint8, dtsMs int64, body []byte) {
	if msgType == 9 {
		o.video++
	}
}

func (o *fakeObs) Reference() (any, bool, error) {
	if o.f.refErr != nil {
		return nil, false, o.f.refErr
	}
	if o.video < o.f.learnAt {
		return nil, false, nil
	}
	return o.name, true, nil
}

func (f *fakeGen) Generate(ctx context.Context, ref any, kind GenKind, image []byte, padKbps int) ([]byte, error) {
	f.calls.Add(1)
	f.mu.Lock()
	f.pads = append(f.pads, padKbps)
	f.kinds = append(f.kinds, kind)
	f.images = append(f.images, image)
	f.mu.Unlock()
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f.genErr != nil {
		return nil, f.genErr
	}
	return makeClipBytes(f.t, f.opts, 90), nil
}

func (f *fakeGen) CheckImage(data []byte) error {
	if !bytes.HasPrefix(data, []byte("IMG")) {
		return errors.New("not a picture")
	}
	return nil
}
func (f *fakeGen) CheckVideo(data []byte) error {
	if !bytes.HasPrefix(data, []byte("VID")) {
		return errors.New("This is not a supported video file")
	}
	return nil
}
func (f *fakeGen) ReferenceKey(ref any) string { s, _ := ref.(string); return s }
func (f *fakeGen) MarshalReference(ref any) ([]byte, error) {
	s, _ := ref.(string)
	return []byte(s), nil
}
func (f *fakeGen) UnmarshalReference(b []byte) (any, error) { return string(b), nil }
func (f *fakeGen) kindList() []GenKind {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]GenKind(nil), f.kinds...)
}

func makeClipBytes(t *testing.T, o synth.Options, frames int) []byte {
	t.Helper()
	g, err := synth.New(o, 0)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := media.NewFLVWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range g.Headers() {
		if err := w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < frames+1; i++ {
		for _, m := range g.Next() {
			if err := w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func genHarness(t *testing.T, f *fakeGen) (*harness, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clips")
	f.t = t
	if f.opts.GOP == 0 {
		f.opts = testOptions(1, 1)
	}
	if f.learnAt == 0 {
		f.learnAt = 20
	}
	h := newHarness(t, Config{ClipDir: dir, MinClipSeconds: 1, Generator: f, AutoBlackDelay: time.Millisecond})
	return h, dir
}

func waitGen(h *harness, what string, cond func(Status) bool) Status {
	h.t.Helper()
	var st Status
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, _ = h.ch.Status()
		if cond(st) {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	h.t.Fatalf("timeout waiting for %s; generation=%+v fallback=%+v", what, st.Generation, st.Fallback)
	return st
}

func TestTheRelayLearnsTheStreamAndPreparesBlackWhenThereIsNoFallback(t *testing.T) {
	t.Parallel()
	f := &fakeGen{}
	h, dir := genHarness(t, f)
	if st, _ := h.ch.Status(); st.Generation.Available || st.Generation.Reason != "needs_obs" || st.Fallback.Loaded {
		t.Fatalf("before OBS: %+v", st.Generation)
	}
	if err := h.ch.StartGeneration(GenBlack, nil); !errors.Is(err, ErrGenerationNeedsOBS) {
		t.Fatalf("before OBS: %v", err)
	}
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	st := waitGen(h, "the automatic black screen", func(s Status) bool { return s.Fallback.Loaded })
	if st.Fallback.Source != "black" || st.Generation.State != GenIdle || !st.Generation.Available {
		t.Fatalf("after: %+v %+v", st.Fallback, st.Generation)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("generator called %d times", f.calls.Load())
	}
	for _, name := range []string{referenceFileName, clipFileName, sourceFileName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s not saved: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, genTempName)); !os.IsNotExist(err) {
		t.Fatal("temporary file left behind")
	}
	// The relay's own gate accepts the prepared clip and the stream starts on it.
	if err := h.ch.Start(h.target()); err != nil {
		t.Fatalf("start with the prepared fallback: %v", err)
	}
}

func TestAnExistingFallbackIsNeverReplacedAutomatically(t *testing.T) {
	t.Parallel()
	f := &fakeGen{}
	h, _ := genHarness(t, f)
	if err := h.ch.SetClip(makeClip(t, testOptions(1, 1), 90)); err != nil {
		t.Fatal(err)
	}
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(1500 * time.Millisecond)
	if f.calls.Load() != 0 {
		t.Fatal("a configured fallback was replaced")
	}
	if st, _ := h.ch.Status(); !st.Generation.Available {
		t.Fatalf("the settings were not learned: %+v", st.Generation)
	}
}

func TestAFailedPreparationKeepsThePreviousClipAndSaysWhy(t *testing.T) {
	t.Parallel()
	f := &fakeGen{genErr: errors.New("x265 refused the picture")}
	h, dir := genHarness(t, f)
	prev := makeClip(t, testOptions(1, 1), 90)
	prev.Source = "recorded"
	if err := h.ch.SetClip(prev); err != nil {
		t.Fatal(err)
	}
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the reference", func(s Status) bool { return s.Generation.Available })
	if err := h.ch.StartGeneration(GenBlack, nil); err != nil {
		t.Fatal(err)
	}
	st := waitGen(h, "the failure", func(s Status) bool { return s.Generation.Error != "" })
	if st.Generation.State != GenIdle || st.Fallback.Source != "recorded" {
		t.Fatalf("after a failure: %+v %+v", st.Generation, st.Fallback)
	}
	if _, err := os.Stat(filepath.Join(dir, clipFileName)); !os.IsNotExist(err) {
		t.Fatal("a failed preparation wrote a clip")
	}
	// A later success clears the error.
	f.mu.Lock()
	f.genErr = nil
	f.mu.Unlock()
	if err := h.ch.StartGeneration(GenBlack, nil); err != nil {
		t.Fatal(err)
	}
	st = waitGen(h, "the success", func(s Status) bool { return s.Fallback.Source == "black" })
	if st.Generation.Error != "" {
		t.Fatalf("the old error stayed: %q", st.Generation.Error)
	}
}

func TestOnlyOnePreparationRunsAtATimeAndPicturesAreChecked(t *testing.T) {
	t.Parallel()
	f := &fakeGen{block: make(chan struct{})}
	h, _ := genHarness(t, f)
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the reference", func(s Status) bool { return s.Generation.Available || s.Generation.State == GenWorking })
	if err := h.ch.StartGeneration(GenImage, []byte("nope")); !errors.Is(err, ErrGenerationBadRequest) {
		t.Fatalf("a bad picture: %v", err)
	}
	// The automatic black screen may already be running; either way a second
	// request is refused while one is in progress.
	if err := h.ch.StartGeneration(GenBlack, nil); err != nil && !errors.Is(err, ErrGenerationBusy) {
		t.Fatal(err)
	}
	waitGen(h, "a job to be running", func(s Status) bool { return s.Generation.State == GenWorking })
	if err := h.ch.StartGeneration(GenImage, []byte("IMG-two")); !errors.Is(err, ErrGenerationBusy) {
		t.Fatalf("a second job: %v", err)
	}
	close(f.block)
	waitGen(h, "the job to finish", func(s Status) bool { return s.Generation.State == GenIdle && s.Fallback.Loaded })
}

func TestWhyAPreparationIsNotAvailable(t *testing.T) {
	t.Parallel()
	// No generator, or no data directory: disabled.
	h := newHarness(t, Config{})
	if st, _ := h.ch.Status(); st.Generation.Available || st.Generation.Reason != "disabled" {
		t.Fatalf("disabled: %+v", st.Generation)
	}
	if err := h.ch.StartGeneration(GenBlack, nil); !errors.Is(err, ErrGenerationDisabled) {
		t.Fatalf("disabled: %v", err)
	}
	// FFmpeg missing.
	f := &fakeGen{availErr: errors.New("no ffmpeg")}
	h2, _ := genHarness(t, f)
	if st, _ := h2.ch.Status(); st.Generation.Reason != "no_ffmpeg" {
		t.Fatalf("no ffmpeg: %+v", st.Generation)
	}
	if err := h2.ch.StartGeneration(GenBlack, nil); !errors.Is(err, ErrGenerationNoFFmpeg) {
		t.Fatalf("no ffmpeg: %v", err)
	}
	// A stream the generator cannot reproduce.
	f3 := &fakeGen{refErr: errors.New("the stream uses scaling lists")}
	h3, _ := genHarness(t, f3)
	startFeeder(t, h3.ch, testOptions(1, 1), h3.log)
	st := waitGen(h3, "the unsupported reason", func(s Status) bool { return s.Generation.Reason == "unsupported_stream" })
	if st.Generation.Available || st.Generation.Error == "" {
		t.Fatalf("unsupported: %+v", st.Generation)
	}
}

func TestPreparedClipAndSettingsComeBackAfterARestart(t *testing.T) {
	t.Parallel()
	f := &fakeGen{}
	h, dir := genHarness(t, f)
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the black screen", func(s Status) bool { return s.Fallback.Source == "black" })
	h.ch.Close()
	f2 := &fakeGen{t: t, opts: testOptions(1, 1)}
	ch2 := NewChannel("restarted", Config{ClipDir: dir, MinClipSeconds: 1, Generator: f2, AutoBlackDelay: time.Millisecond})
	defer ch2.Close()
	st, _ := ch2.Status()
	if !st.Fallback.Loaded || st.Fallback.Source != "black" {
		t.Fatalf("the saved clip did not come back: %+v", st.Fallback)
	}
	if !st.Generation.Available {
		t.Fatalf("the saved settings did not come back: %+v", st.Generation)
	}
	// Preparing a picture works with OBS not connected.
	if err := ch2.StartGeneration(GenImage, []byte("IMG-restart")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if s, _ := ch2.Status(); s.Fallback.Source == "image" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the picture was not prepared after a restart")
}

func TestNewEncoderSettingsPrepareTheGeneratedClipAgain(t *testing.T) {
	t.Parallel()
	f := &fakeGen{refName: "settings-A"}
	// A fixed padding: what is under test here is the encoder settings, not the measured bitrate.
	dir := filepath.Join(t.TempDir(), "clips")
	f.t, f.opts, f.learnAt = t, testOptions(1, 1), 20
	h := newHarness(t, Config{ClipDir: dir, MinClipSeconds: 1, Generator: f, AutoBlackDelay: time.Millisecond, PadKbps: 4000})
	feed := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the black screen", func(s Status) bool { return s.Fallback.Source == "black" })
	if err := h.ch.StartGeneration(GenImage, []byte("IMG-logo")); err != nil {
		t.Fatal(err)
	}
	waitGen(h, "the picture", func(s Status) bool { return s.Fallback.Source == "image" && s.Generation.State == GenIdle })
	before := len(f.kindList())
	// OBS reconnects with other encoder settings: the picture is prepared again,
	// from the saved copy, for the new settings.
	feed.disconnect()
	f.mu.Lock()
	f.refName = "settings-B"
	f.mu.Unlock()
	feed2 := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the second preparation", func(s Status) bool { return len(f.kindList()) > before && s.Generation.State == GenIdle })
	kinds := f.kindList()
	if kinds[len(kinds)-1] != GenImage {
		t.Fatalf("kinds = %v", kinds)
	}
	f.mu.Lock()
	last := f.images[len(f.images)-1]
	f.mu.Unlock()
	if string(last) != "IMG-logo" {
		t.Fatalf("regenerated from %q", last)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, referenceFileName)); string(b) != "settings-B" {
		t.Fatalf("the saved settings are %q", b)
	}
	// The same settings again prepare nothing.
	feed2.disconnect()
	n := len(f.kindList())
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	time.Sleep(1200 * time.Millisecond)
	if len(f.kindList()) != n {
		t.Fatal("unchanged settings caused another preparation")
	}
}

func TestSavedClipSourceFollowsTheLatestChange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeClipSource(dir, string(GenBlack))
	_ = os.WriteFile(filepath.Join(dir, clipFileName), makeClipBytes(t, testOptions(1, 1), 90), 0o600)
	c, err := LoadSavedClip(dir, DefaultClipLimits)
	if err != nil || c.Source != "black" {
		t.Fatalf("black: %v %+v", err, c)
	}
	writeClipSource(dir, "recorded")
	if c, _ = LoadSavedClip(dir, DefaultClipLimits); c.Source != "recorded" {
		t.Fatalf("recorded: %+v", c)
	}
	// An unknown or missing marker falls back to "recorded".
	_ = os.WriteFile(filepath.Join(dir, sourceFileName), []byte(`{"source":"../etc"}`), 0o600)
	if c, _ = LoadSavedClip(dir, DefaultClipLimits); c.Source != "recorded" {
		t.Fatalf("unknown marker: %+v", c)
	}
	_ = os.Remove(filepath.Join(dir, sourceFileName))
	if c, _ = LoadSavedClip(dir, DefaultClipLimits); c.Source != "recorded" {
		t.Fatalf("no marker: %+v", c)
	}
}

func TestPaddingFollowsTheMeasuredBitrateUnlessConfigured(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		cfg      int
		measured int
		want     func(int) bool
	}{
		{"follows the measurement", 0, 0, func(p int) bool { return p > 100 && p <= maxPadKbps }},
		{"turned off", -1, 0, func(p int) bool { return p == 0 }},
		{"fixed", 4500, 0, func(p int) bool { return p == 4500 }},
		{"fixed is capped", 99999, 0, func(p int) bool { return p == maxPadKbps }},
	} {
		f := &fakeGen{}
		dir := filepath.Join(t.TempDir(), "clips")
		f.t = t
		f.opts = testOptions(1, 1)
		f.learnAt = 20
		h := newHarness(t, Config{ClipDir: dir, MinClipSeconds: 1, Generator: f, AutoBlackDelay: time.Hour, PadKbps: c.cfg,
			PadMeasureDelay: 150 * time.Millisecond, PadMeasureWindow: 700 * time.Millisecond})
		startFeeder(t, h.ch, testOptions(1, 1), h.log)
		// Prepare once the input bitrate has been measured, as in real use.
		waitGen(h, c.name+": a measured bitrate", func(s Status) bool { return s.Generation.Available && s.InputBitrate > 0 })
		if err := h.ch.StartGeneration(GenBlack, nil); err != nil {
			t.Fatal(err)
		}
		waitGen(h, c.name+": the black screen", func(s Status) bool { return s.Fallback.Loaded })
		f.mu.Lock()
		pad := f.pads[len(f.pads)-1]
		f.mu.Unlock()
		if !c.want(pad) {
			t.Errorf("%s: padded to %d kbps", c.name, pad)
		}
		if c.cfg == 0 {
			// The average over the measuring window is saved once it has run.
			deadline := time.Now().Add(10 * time.Second)
			for {
				b, err := os.ReadFile(filepath.Join(dir, rateFileName))
				if err == nil && len(b) > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the measured rate was not saved: %v", err)
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
}

func TestAVideoFallbackIsPreparedSavedAndPreparedAgainForNewSettings(t *testing.T) {
	t.Parallel()
	f := &fakeGen{refName: "settings-A"}
	h, dir := genHarness(t, f)
	feed := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the black screen", func(s Status) bool { return s.Fallback.Source == "black" })

	// What is wrong with an upload is said in the error.
	err := h.ch.StartGeneration(GenVideo, []byte("not a video"))
	if !errors.Is(err, ErrGenerationBadRequest) || BadRequestReason(err) != "This is not a supported video file" {
		t.Fatalf("a bad video: %v (%q)", err, BadRequestReason(err))
	}

	if err := h.ch.StartGeneration(GenVideo, []byte("VID-holiday")); err != nil {
		t.Fatal(err)
	}
	st := waitGen(h, "the video", func(s Status) bool { return s.Fallback.Source == "video" && s.Generation.State == GenIdle })
	if st.Generation.Error != "" {
		t.Fatalf("error: %q", st.Generation.Error)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, videoFileName)); string(b) != "VID-holiday" {
		t.Fatalf("the upload was not saved: %q", b)
	}
	before := len(f.kindList())

	// OBS comes back with other encoder settings: the video is prepared again from
	// the saved copy.
	feed.disconnect()
	f.mu.Lock()
	f.refName = "settings-B"
	f.mu.Unlock()
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the second preparation", func(s Status) bool { return len(f.kindList()) > before && s.Generation.State == GenIdle })
	kinds := f.kindList()
	f.mu.Lock()
	last := string(f.images[len(f.images)-1])
	f.mu.Unlock()
	if kinds[len(kinds)-1] != GenVideo || last != "VID-holiday" {
		t.Fatalf("regenerated %v from %q", kinds, last)
	}

	// After a restart the saved video clip is the fallback, with its source.
	h.ch.Close()
	ch2 := NewChannel("restarted", Config{ClipDir: dir, MinClipSeconds: 1, Generator: &fakeGen{t: t, opts: testOptions(1, 1)}, AutoBlackDelay: time.Hour})
	defer ch2.Close()
	if s, _ := ch2.Status(); !s.Fallback.Loaded || s.Fallback.Source != "video" {
		t.Fatalf("the saved video did not come back: %+v", s.Fallback)
	}

	// A black screen takes its place, but the uploaded video stays saved.
	if err := ch2.StartGeneration(GenBlack, nil); err != nil {
		t.Fatal(err)
	}
	waitSource := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if s, _ := ch2.Status(); s.Fallback.Source == want && s.Generation.State == GenIdle {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		s, _ := ch2.Status()
		t.Fatalf("waiting for %s: %+v", want, s.Fallback)
	}
	waitSource("black")
	if s, _ := ch2.Status(); !s.Fallback.SavedVideo || s.Fallback.SavedImage {
		t.Fatalf("the saved video was not kept (or an image appeared): %+v", s.Fallback)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, videoFileName)); string(b) != "VID-holiday" {
		t.Fatalf("the saved video changed: %q", b)
	}

	// Choosing the video again needs no new upload: it is made from the saved copy.
	if err := ch2.StartGeneration(GenImage, nil); !errors.Is(err, ErrGenerationNoSaved) {
		t.Fatalf("an image nobody uploaded: %v", err)
	}
	if err := ch2.StartGeneration(GenVideo, nil); err != nil {
		t.Fatal(err)
	}
	waitSource("video")

	// Deleting the saved video deletes the upload, and the clip made from it.
	if err := ch2.DeleteFallback(GenVideo); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, videoFileName)); !os.IsNotExist(err) {
		t.Fatalf("the deleted video's upload is still saved: %v", err)
	}
	if s, _ := ch2.Status(); s.Fallback.SavedVideo || s.Fallback.Source == "video" {
		t.Fatalf("after deleting the video: %+v", s.Fallback)
	}
	waitSource("black") // the black screen takes over from the deleted video
	if err := ch2.StartGeneration(GenVideo, nil); !errors.Is(err, ErrGenerationNoSaved) {
		t.Fatalf("a deleted video: %v", err)
	}
}

func TestSavedUploadsStayWhateverFallbackIsInUse(t *testing.T) {
	t.Parallel()
	f := &fakeGen{refName: "settings-A"}
	h, dir := genHarness(t, f)
	startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the black screen", func(s Status) bool { return s.Fallback.Source == "black" })
	for _, c := range []struct {
		kind GenKind
		body string
	}{{GenImage, "IMG-one"}, {GenVideo, "VID-one"}} {
		if err := h.ch.StartGeneration(c.kind, []byte(c.body)); err != nil {
			t.Fatal(err)
		}
		waitGen(h, string(c.kind), func(s Status) bool { return s.Fallback.Source == string(c.kind) && s.Generation.State == GenIdle })
	}
	st, _ := h.ch.Status()
	if !st.Fallback.SavedImage || !st.Fallback.SavedVideo {
		t.Fatalf("both uploads should be kept: %+v", st.Fallback)
	}
	// Deleting the picture while the video is in use leaves the video alone.
	if err := h.ch.DeleteFallback(GenImage); err != nil {
		t.Fatal(err)
	}
	st, _ = h.ch.Status()
	if st.Fallback.SavedImage || !st.Fallback.SavedVideo || st.Fallback.Source != "video" {
		t.Fatalf("after deleting the picture: %+v", st.Fallback)
	}
	// Dropping the clip in use keeps the upload: only the black screen takes over.
	if err := h.ch.DeleteFallback(""); err != nil {
		t.Fatal(err)
	}
	st = waitGen(h, "the black screen again", func(s Status) bool { return s.Fallback.Source == "black" && s.Generation.State == GenIdle })
	if !st.Fallback.SavedVideo {
		t.Fatalf("the video upload went with the clip: %+v", st.Fallback)
	}
	if _, err := os.Stat(filepath.Join(dir, videoFileName)); err != nil {
		t.Fatal(err)
	}
}

// A prepared picture or video is kept: choosing it again after something else was in use loads it
// at once instead of preparing it again (a long video takes many minutes). It is prepared again
// only when the encoder settings or the upload changed.
func TestAPreparedVideoIsNotPreparedAgainWhenChosenAgain(t *testing.T) {
	t.Parallel()
	f := &fakeGen{refName: "settings-A"}
	h, dir := genHarness(t, f)
	feed := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	waitGen(h, "the black screen", func(s Status) bool { return s.Fallback.Source == "black" })
	generated := func() int { return len(f.kindList()) }
	onVideo := func() Status {
		return waitGen(h, "the video", func(s Status) bool { return s.Fallback.Source == "video" && s.Generation.State == GenIdle })
	}

	if err := h.ch.StartGeneration(GenVideo, []byte("VID-one")); err != nil {
		t.Fatal(err)
	}
	onVideo()
	afterUpload := generated()
	if _, err := os.Stat(filepath.Join(dir, "prepared-video.flv")); err != nil {
		t.Fatalf("the prepared clip was not kept: %v", err)
	}

	// Black screen, then the video again: no new preparation.
	if err := h.ch.StartGeneration(GenBlack, nil); err != nil {
		t.Fatal(err)
	}
	waitGen(h, "black", func(s Status) bool { return s.Fallback.Source == "black" && s.Generation.State == GenIdle })
	blackDone := generated()
	if err := h.ch.StartGeneration(GenVideo, nil); err != nil {
		t.Fatal(err)
	}
	onVideo()
	if generated() != blackDone {
		t.Fatalf("the video was prepared again: %d generator calls after the black screen, %d now", blackDone, generated())
	}
	if blackDone != afterUpload {
		t.Fatalf("the black screen was prepared again: %d calls after the upload, %d after the black screen", afterUpload, blackDone)
	}

	// Other encoder settings: the kept clip no longer fits, so it is prepared again.
	feed.disconnect()
	f.mu.Lock()
	f.refName = "settings-B"
	f.mu.Unlock()
	feed2 := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer feed2.disconnect()
	waitGen(h, "the second preparation", func(s Status) bool { return generated() > blackDone && s.Generation.State == GenIdle })
	if k := f.kindList(); k[len(k)-1] != GenVideo {
		t.Fatalf("regenerated %v", k)
	}

	// A new upload replaces the kept clip, and deleting the video removes it.
	if err := h.ch.StartGeneration(GenVideo, []byte("VID-two")); err != nil {
		t.Fatal(err)
	}
	waitGen(h, "the second upload", func(s Status) bool { return s.Fallback.Source == "video" && s.Generation.State == GenIdle })
	if err := h.ch.DeleteFallback(GenVideo); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"prepared-video.flv", "prepared-video.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s survived deleting the video: %v", name, err)
		}
	}
	waitGen(h, "the black screen after the delete", func(s Status) bool { return s.Fallback.Source == "black" && s.Generation.State == GenIdle })
}

// An upload is prepared and kept, and the fallback in use does not change until the streamer
// switches to it, which then takes no preparing.
func TestAnUploadIsPreparedWithoutSwitchingAndSwitchingToItIsInstant(t *testing.T) {
	t.Parallel()
	f := &fakeGen{refName: "settings-A"}
	h, dir := genHarness(t, f)
	feed := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer feed.disconnect()
	st := waitGen(h, "the black screen", func(s Status) bool { return s.Fallback.Source == "black" && s.Generation.State == GenIdle })
	if st.Fallback.ReadyVideo || !st.Fallback.ReadyBlack {
		t.Fatalf("before the upload: %+v", st.Fallback)
	}

	if err := h.ch.PrepareGeneration(GenVideo, []byte("VID-trip")); err != nil {
		t.Fatal(err)
	}
	st = waitGen(h, "the video to be ready", func(s Status) bool { return s.Fallback.ReadyVideo && s.Generation.State == GenIdle })
	if st.Fallback.Source != "black" || !st.Fallback.SavedVideo {
		t.Fatalf("an upload switched the fallback, or was not kept: %+v", st.Fallback)
	}
	if err := h.ch.PrepareGeneration(GenBlack, []byte("x")); err == nil {
		t.Fatal("a black screen can be prepared with an upload")
	}
	before := len(f.kindList())

	// Switching to it loads the kept clip: the generator is not called, and the status says so.
	if err := h.ch.StartGeneration(GenVideo, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := h.ch.Status(); s.Generation.State == GenWorking && !s.Generation.Cached {
		t.Fatalf("a kept clip is being prepared again: %+v", s.Generation)
	}
	waitGen(h, "the video in use", func(s Status) bool { return s.Fallback.Source == "video" && s.Generation.State == GenIdle })
	if len(f.kindList()) != before {
		t.Fatalf("the generator was called for a kept clip: %v", f.kindList())
	}
	if _, err := os.Stat(filepath.Join(dir, "prepared-black.flv")); err != nil {
		t.Fatalf("the black screen is not kept: %v", err)
	}
}

// When a clip is prepared the preview maker is told, a missing preview of the clip in use is asked
// for, and deleting the upload takes its kept preview away.
func TestThePreviewMakerIsToldWhenAClipIsPrepared(t *testing.T) {
	t.Parallel()
	f := &fakeGen{refName: "settings-A"}
	f.t = t
	f.opts = testOptions(1, 1)
	f.learnAt = 20
	dir := filepath.Join(t.TempDir(), "clips")
	var mu sync.Mutex
	var told []string
	h := newHarness(t, Config{ClipDir: dir, MinClipSeconds: 1, Generator: f, AutoBlackDelay: time.Millisecond, ClipReady: func(d, source string) {
		mu.Lock()
		told = append(told, source)
		mu.Unlock()
	}})
	feed := startFeeder(t, h.ch, testOptions(1, 1), h.log)
	defer feed.disconnect()
	waitGen(h, "the black screen", func(s Status) bool { return s.Fallback.Source == "black" && s.Generation.State == GenIdle })
	has := func(source string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range told {
			if s == source {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(2 * time.Second)
	for !has("black") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !has("black") {
		t.Fatalf("not told about the black screen: %v", told)
	}
	if err := h.ch.PrepareGeneration(GenVideo, []byte("VID-p")); err != nil {
		t.Fatal(err)
	}
	waitGen(h, "the video", func(s Status) bool { return s.Fallback.ReadyVideo && s.Generation.State == GenIdle })
	deadline = time.Now().Add(2 * time.Second)
	for !has("video") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !has("video") {
		t.Fatalf("not told about the video: %v", told)
	}
	// A kept preview is found for the clip in use; a stale one is removed with the clip.
	if p, ok := h.ch.FallbackPreviewPath(); ok {
		t.Fatalf("a preview that was never made: %s", p)
	}
	if err := os.WriteFile(filepath.Join(dir, "preview-black.mp4"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, ok := h.ch.FallbackPreviewPath(); !ok || filepath.Base(p) != "preview-black.mp4" {
		t.Fatalf("the preview of the black screen in use: %q %v", p, ok)
	}
	if err := os.WriteFile(filepath.Join(dir, "preview-video.mp4"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.ch.DeleteFallback(GenVideo); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "preview-video.mp4")); !os.IsNotExist(err) {
		t.Fatalf("the preview of a deleted video was kept: %v", err)
	}
	waitGen(h, "the black screen again", func(s Status) bool { return s.Fallback.Source == "black" && s.Generation.State == GenIdle })
}
