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
	h, dir := genHarness(t, f)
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
		h := newHarness(t, Config{ClipDir: dir, MinClipSeconds: 1, Generator: f, AutoBlackDelay: time.Hour, PadKbps: c.cfg})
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
			if b, err := os.ReadFile(filepath.Join(dir, rateFileName)); err != nil || len(b) == 0 {
				t.Errorf("the measured rate was not saved: %v", err)
			}
		}
	}
}
