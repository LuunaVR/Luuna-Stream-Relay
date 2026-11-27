package preview

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// capturePath is the real OBS capture the tests play (LSR_TEST_CAPTURE to try another).
var capturePath = func() string {
	if p := os.Getenv("LSR_TEST_CAPTURE"); p != "" {
		return p
	}
	return "../../testdata/obs-nvenc-8s.flv"
}()

type tagRec struct {
	typ  uint8
	ts   uint32
	body []byte
}

func readCapture(t *testing.T) []tagRec {
	t.Helper()
	f, err := os.Open(capturePath)
	if err != nil {
		t.Skipf("the real OBS capture is not available: %v", err)
	}
	defer f.Close()
	fr, err := media.NewFLVReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var tags []tagRec
	for {
		tag, err := fr.ReadTag()
		if err != nil {
			break
		}
		tags = append(tags, tagRec{tag.Type, tag.Timestamp, tag.Body})
	}
	return tags
}

func ffmpegPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is not available")
	}
	return p
}

// ------------------------------------------------------------- conversion --

func TestParameterSetsFromTheRealHEVCConfig(t *testing.T) {
	for _, tg := range readCapture(t) {
		if tg.typ != 9 {
			continue
		}
		info, err := media.ParseVideo(tg.body)
		if err != nil || info.Type != media.TypeSequenceStart {
			continue
		}
		sets, err := parameterSets(info.Codec, info.Payload)
		if err != nil {
			t.Fatal(err)
		}
		var types []int
		for i := 0; i+4 < len(sets); i++ {
			if bytes.Equal(sets[i:i+4], startCode) {
				types = append(types, media.HEVCNalType(sets[i+4:]))
			}
		}
		if len(types) < 3 || types[0] != media.HEVCNalVPS || types[1] != media.HEVCNalSPS || types[2] != media.HEVCNalPPS {
			t.Fatalf("parameter set NAL types %v, want VPS SPS PPS", types)
		}
		return
	}
	t.Fatal("no video sequence header in the capture")
}

func TestParameterSetsFromAnAVCConfig(t *testing.T) {
	sps, pps := []byte{0x67, 1, 2, 3}, []byte{0x68, 9}
	cfg := []byte{1, 0x64, 0, 0x28, 0xFF, 0xE1, 0, byte(len(sps))}
	cfg = append(cfg, sps...)
	cfg = append(cfg, 1, 0, byte(len(pps)))
	cfg = append(cfg, pps...)
	got, err := parameterSets(media.FourCCAVC, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append(append(append([]byte{}, startCode...), sps...), startCode...), pps...)
	if !bytes.Equal(got, want) {
		t.Fatalf("avc parameter sets % x, want % x", got, want)
	}
	if _, err := parameterSets(media.FourCCAVC, cfg[:9]); err == nil {
		t.Fatal("a truncated avcC was accepted")
	}
	if _, err := parameterSets("av01", cfg); err == nil {
		t.Fatal("an unsupported codec was accepted")
	}
}

func TestAnAccessUnitIsAnnexBWithSetsOnKeyframesAndADelimiterAfter(t *testing.T) {
	sets := []byte{0, 0, 0, 1, 0x40, 1, 0xAA}
	payload := []byte{0, 0, 0, 3, 0x26, 1, 0xBB, 0, 0, 0, 2, 0x28, 1}
	key := accessUnit(media.FourCCHEVC, sets, 4, relay.PreviewFrame{Key: true, Payload: payload})
	want := append(append(append([]byte{}, sets...), 0, 0, 0, 1, 0x26, 1, 0xBB, 0, 0, 0, 1, 0x28, 1), audHEVC...)
	if !bytes.Equal(key, want) {
		t.Fatalf("keyframe access unit % x, want % x", key, want)
	}
	delta := accessUnit(media.FourCCAVC, sets, 4, relay.PreviewFrame{Key: false, Payload: payload})
	if bytes.HasPrefix(delta, sets) || !bytes.HasSuffix(delta, audAVC) {
		t.Fatalf("a delta frame should carry no parameter sets and end with an AVC delimiter: % x", delta)
	}
}

func TestAVCCodecString(t *testing.T) {
	if got, err := AVCCodec([]byte{1, 0x42, 0xC0, 0x1F, 0xFF}); err != nil || got != "avc1.42C01F" {
		t.Fatalf("avc codec %q %v", got, err)
	}
	if _, err := AVCCodec([]byte{1, 2}); err == nil {
		t.Fatal("a short record was accepted")
	}
}

// ------------------------------------------------------------ end to end --

// stream runs the real OBS capture through a channel to a local sink, at real time,
// over and over until the test ends.
func stream(t *testing.T, id string) *relay.Channel {
	t.Helper()
	tags := readCapture(t)
	sink, err := fakesink.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ch := relay.NewChannel(id, relay.Config{})
	h, err := ch.AttachIngest(nil)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	finished := make(chan struct{})
	firstFrame := 0
	for i, tg := range tags {
		if tg.typ == 9 {
			if info, err := media.ParseVideo(tg.body); err == nil && info.Type == media.TypeCodedFrames {
				firstFrame = i
				break
			}
		}
	}
	span := tags[len(tags)-1].ts + 34
	go func() {
		defer close(finished)
		start := time.Now()
		for loop := uint32(0); ; loop++ {
			from := 0
			if loop > 0 {
				from = firstFrame
			}
			for _, tg := range tags[from:] {
				ts := tg.ts + loop*span
				select {
				case <-stop:
					return
				case <-time.After(time.Until(start.Add(time.Duration(ts) * time.Millisecond))):
				}
				if h.Push(tg.typ, ts, tg.body) != nil {
					return
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-finished
		h.Close()
		ch.Close()
		sink.Close()
	})
	time.Sleep(800 * time.Millisecond)
	if err := ch.Start(publish.Target{ServerURL: sink.URL(), Key: "k", Mode: publish.ModeLocal}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st, err := ch.Status(); err == nil && st.Output == relay.OutputLive && st.Source == relay.SourceIngest {
			return ch
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the stream did not go live")
	return nil
}

// streamNotStarted is stream without pressing Start: OBS is sending, the stream is not running.
func streamNotStarted(t *testing.T, id string) *relay.Channel {
	t.Helper()
	tags := readCapture(t)
	ch := relay.NewChannel(id, relay.Config{})
	h, err := ch.AttachIngest(nil)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	finished := make(chan struct{})
	firstFrame := 0
	for i, tg := range tags {
		if tg.typ == 9 {
			if info, err := media.ParseVideo(tg.body); err == nil && info.Type == media.TypeCodedFrames {
				firstFrame = i
				break
			}
		}
	}
	span := tags[len(tags)-1].ts + 34
	go func() {
		defer close(finished)
		start := time.Now()
		for loop := uint32(0); ; loop++ {
			from := 0
			if loop > 0 {
				from = firstFrame
			}
			for _, tg := range tags[from:] {
				ts := tg.ts + loop*span
				select {
				case <-stop:
					return
				case <-time.After(time.Until(start.Add(time.Duration(ts) * time.Millisecond))):
				}
				if h.Push(tg.typ, ts, tg.body) != nil {
					return
				}
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-finished; h.Close(); ch.Close() })
	time.Sleep(1500 * time.Millisecond)
	return ch
}

// collect plays a preview for the given time and returns the MP4 bytes it made.
func collect(t *testing.T, st *Stream, d time.Duration) ([]byte, int) {
	t.Helper()
	out := append([]byte(nil), st.Init...)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	n := 0
	for {
		frag, err := st.Next(ctx)
		if err != nil {
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, io.EOF) {
				t.Fatalf("Next: %v", err)
			}
			return out, n
		}
		out = append(out, frag...)
		n++
	}
}

// decode runs FFmpeg over an MP4 file and returns what it says: size, codec and frames.
func decode(t *testing.T, mp4 []byte) (codec string, w, h, frames int, stderr string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "preview.mp4")
	if err := os.WriteFile(path, mp4, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ffmpegPath(t), "-nostdin", "-hide_banner", "-i", path, "-an", "-f", "null", "-")
	var buf bytes.Buffer
	cmd.Stderr = &buf
	if err := cmd.Run(); err != nil {
		t.Fatalf("FFmpeg could not decode the preview: %v\n%s", err, buf.String())
	}
	out := buf.String()
	m := regexp.MustCompile(`Video: (\w+).*?, (\d{3,5})x(\d{3,5})`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no video stream in FFmpeg's answer:\n%s", out)
	}
	codec, w, h = m[1], atoi(m[2]), atoi(m[3])
	if fm := regexp.MustCompile(`frame=\s*(\d+)`).FindAllStringSubmatch(out, -1); len(fm) > 0 {
		frames = atoi(fm[len(fm)-1][1])
	}
	return codec, w, h, frames, out
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func TestThePreviewIs480pH264WithTheStreamsSound(t *testing.T) {
	ffmpegPath(t)
	svc := New("")
	if err := svc.CanConvert(); err != nil {
		t.Skipf("no H.264 encoder: %v", err)
	}
	ch := stream(t, "conv")
	st, err := svc.Open(ch, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.Source != "output" || len(st.Codec) != 11+len(",mp4a.40.2") || st.Codec[:5] != "avc1." || !strings.HasSuffix(st.Codec, ",mp4a.40.2") {
		t.Fatalf("source %q codec %q", st.Source, st.Codec)
	}
	mp4, n := collect(t, st, 6*time.Second)
	t.Logf("%d fragments, %d bytes in 6 s", n, len(mp4))
	codec, w, h, frames, out := decode(t, mp4)
	if codec != "h264" || h != 480 || w < 840 || w > 860 {
		t.Fatalf("decoded as %s %dx%d, want h264 about 854x480", codec, w, h)
	}
	if frames < 60 { // 30 fps for a few seconds
		t.Fatalf("only %d frames", frames)
	}
	// The first seconds must be clean: -fflags nobuffer once made FFmpeg drop the first
	// keyframe while probing, and every frame after it complained about a missing reference.
	if w := st.Warnings(); strings.Contains(w, "Could not find ref") || strings.Contains(w, "error") {
		t.Fatalf("FFmpeg had decoding problems: %s", w)
	}
	// The sound of the stream is in the preview as AAC, copied, and about as long as the picture.
	if !regexp.MustCompile(`Audio: aac`).MatchString(out) {
		t.Fatalf("the preview has no sound: %s", out)
	}
	// The header must carry the sound's AudioSpecificConfig (an esds with a decoder specific
	// info, tag 5): a browser refuses an audio track without it, and FFmpeg itself does not mind.
	if i := bytes.Index(st.Init, []byte("esds")); i < 0 || !bytes.Contains(st.Init[i:min(i+80, len(st.Init))], []byte{5, 0x80, 0x80, 0x80}) {
		t.Fatal("the sound in the preview's header has no AudioSpecificConfig, a browser would refuse it")
	}
}

func TestAPreviewBeforeTheStreamShowsWhatOBSSends(t *testing.T) {
	ffmpegPath(t)
	svc := New("")
	if err := svc.CanConvert(); err != nil {
		t.Skipf("no H.264 encoder: %v", err)
	}
	ch := streamNotStarted(t, "input")
	st, err := svc.Open(ch, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if st.Source != "input" {
		t.Fatalf("source %q, want input", st.Source)
	}
	mp4, _ := collect(t, st, 4*time.Second)
	if _, _, h, frames, _ := decode(t, mp4); h != 480 || frames < 30 {
		t.Fatalf("%d frames at height %d", frames, h)
	}
}

func TestThePlacesAreGivenBackAndAnotherPreviewReplacesTheOpenOne(t *testing.T) {
	svc := New("")
	if err := svc.CanConvert(); err != nil {
		t.Skipf("no FFmpeg with H.264: %v", err)
	}
	svc.MaxOpen = 1
	idle := relay.NewChannel("idle", relay.Config{})
	defer idle.Close()
	if _, err := svc.Open(idle, false); !errors.Is(err, relay.ErrNoInput) {
		t.Fatalf("a preview with no OBS, no stream and no fallback: %v", err)
	}
	a := stream(t, "a")
	st, err := svc.Open(a, false)
	if err != nil {
		t.Fatal(err)
	}
	b := stream(t, "b")
	if _, err := svc.Open(b, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second preview over the limit: %v", err)
	}
	st.Close()
	st2, err := svc.Open(b, false)
	if err != nil {
		t.Fatalf("after closing: %v", err)
	}
	st2.Close()
	// Opening again on the same channel replaces the open one: never "busy".
	svc.MaxOpen = 5
	first, err := svc.Open(a, false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := svc.Open(a, false)
	if err != nil {
		t.Fatalf("a second preview of the same channel: %v", err)
	}
	defer second.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if _, err := first.Next(ctx); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("the replaced preview ended with %v, want EOF", err)
			}
			break
		}
	}
}

func TestClosingAPreviewLeavesTheStreamAlone(t *testing.T) {
	ffmpegPath(t)
	svc := New("")
	if err := svc.CanConvert(); err != nil {
		t.Skipf("no H.264 encoder: %v", err)
	}
	ch := stream(t, "close")
	st, err := svc.Open(ch, false)
	if err != nil {
		t.Fatal(err)
	}
	collect(t, st, 2*time.Second)
	st.Close()
	time.Sleep(500 * time.Millisecond)
	if s, _ := ch.Status(); s.Output != relay.OutputLive || s.Source != relay.SourceIngest {
		t.Fatalf("the stream was disturbed: %+v", s.Output)
	}
}

func TestPreviewingWithoutFFmpegSaysSo(t *testing.T) {
	svc := New("/definitely/not/here/ffmpeg")
	if err := svc.CanConvert(); err == nil {
		t.Fatal("a missing FFmpeg was reported as able to convert")
	}
	if _, err := svc.Open(relay.NewChannel("x", relay.Config{}), false); !errors.Is(err, ErrConvertUnavailable) {
		t.Fatalf("Open without FFmpeg: %v", err)
	}
}
