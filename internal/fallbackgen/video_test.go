package fallbackgen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// makeVideo has FFmpeg write a synthetic test video (a moving test pattern and a
// tone) and returns the file's bytes. container is the file extension. The video
// is tagged BT.709, limited range, so the expected colours are plain scaling.
func makeVideo(t *testing.T, size string, fps int, seconds float64, codec, container string, extra ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "v."+container)
	args := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%s:rate=%d:duration=%g", size, fps, seconds),
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=%g", seconds), "-c:v", codec, "-pix_fmt", "yuv420p",
		"-colorspace", "bt709", "-color_primaries", "bt709", "-color_trc", "bt709", "-color_range", "tv", "-c:a", "aac", "-shortest"}
	args = append(args, extra...)
	args = append(args, out)
	if b, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
		t.Skipf("cannot make a test video with %s: %v %s", codec, err, strings.TrimSpace(string(b)))
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProbeTextIsParsed(t *testing.T) {
	cases := []struct {
		name, text string
		want       VideoInfo
		known      bool
		bad        bool
	}{
		{"h264 tagged", `Input #0, mov,mp4,m4a,3gp,3g2,mj2, from 'x':
  Duration: 00:00:10.04, start: 0.000000, bitrate: 1234 kb/s
  Stream #0:0[0x1](und): Video: h264 (High) (avc1 / 0x31637661), yuv420p(tv, bt709/bt709/bt709, progressive), 1920x1080 [SAR 1:1 DAR 16:9], 1100 kb/s, 29.97 fps, 29.97 tbr, 30k tbn (default)
  Stream #0:1[0x2](und): Audio: aac (LC) (mp4a / 0x6134706D), 48000 Hz, stereo, fltp, 128 kb/s (default)`,
			VideoInfo{Seconds: 10.04, Width: 1920, Height: 1080, FPS: 29.97, Codec: "h264", Matrix: "bt709", HasAudio: true}, true, false},
		{"untagged full range, tbr only", `  Duration: 00:01:02.50, start: 0.0, bitrate: 900 kb/s
  Stream #0:0: Video: mjpeg (Baseline) (MJPG / 0x47504A4D), yuvj420p(pc, bt470bg/unknown/unknown), 640x480, 25 tbr, 25 tbn`,
			VideoInfo{Seconds: 62.5, Width: 640, Height: 480, FPS: 25, Codec: "mjpeg", Matrix: "bt601", FullRange: true}, true, false},
		{"no colour, no duration", `  Duration: N/A, start: 0.000000, bitrate: N/A
  Stream #0:0: Video: vp9 (Profile 0), yuv420p(progressive), 1280x720, 30 fps, 30 tbr, 1k tbn`,
			VideoInfo{Width: 1280, Height: 720, FPS: 30, Codec: "vp9"}, false, false},
		{"cover art is not the video", `  Duration: 00:00:05.00, start: 0.0, bitrate: 100 kb/s
  Stream #0:0: Audio: mp3, 44100 Hz, stereo, fltp, 128 kb/s
  Stream #0:1: Video: mjpeg (Baseline), yuvj420p(pc), 500x500, 90k tbr, 90k tbn (attached pic)`, VideoInfo{}, false, true},
		{"nothing readable", `x: Invalid data found when processing input`, VideoInfo{}, false, true},
	}
	for _, c := range cases {
		got, known, err := parseProbe(c.text)
		if c.bad {
			if err == nil || !errors.Is(err, ErrVideo) {
				t.Errorf("%s: want a video error, got %v", c.name, err)
			}
			continue
		}
		if err != nil || *got != c.want || known != c.known {
			t.Errorf("%s: got %+v known=%v err=%v, want %+v known=%v", c.name, got, known, err, c.want, c.known)
		}
	}
}

func TestVideoLimitsAreChecked(t *testing.T) {
	needFFmpeg(t)
	good := makeVideo(t, "320x240", 25, 3, "libx264", "mp4", "-movflags", "+faststart")
	info, err := CheckVideo("", "", good)
	if err != nil {
		t.Fatalf("a normal video: %v", err)
	}
	if info.Width != 320 || info.Height != 240 || info.Codec != "h264" || info.FPS < 24.9 || info.FPS > 25.1 || info.Seconds < 2.9 || info.Seconds > 3.2 || info.Matrix != "bt709" {
		t.Fatalf("what the probe says: %+v", info)
	}
	// Other containers and codecs that are fine.
	for _, c := range []struct{ codec, ext string }{{"libx264", "mkv"}, {"libx264", "mov"}, {"mpeg4", "avi"}, {"libvpx", "webm"}, {"libx265", "mp4"}} {
		b := makeVideo(t, "160x120", 10, 1, c.codec, c.ext, func() []string {
			if c.ext == "webm" {
				return []string{"-c:a", "libvorbis"}
			}
			return nil
		}()...)
		if _, err := CheckVideo("", "", b); err != nil {
			t.Errorf("%s in %s: %v", c.codec, c.ext, err)
		}
	}
	reject := func(name string, data []byte, want string) {
		t.Helper()
		_, err := CheckVideo("", "", data)
		if err == nil || !errors.Is(err, ErrVideo) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want a video error mentioning %q", name, err, want)
		}
	}
	reject("empty", nil, "empty")
	reject("a picture", testPNG(64, 64), "not a supported video")
	reject("text", []byte("ffconcat version 1.0\nfile '/etc/passwd'\n"), "not a supported video")
	// A file cut off before its index (the default for MP4) cannot be read; one with the
	// index first (faststart) can be, as far as it goes.
	plain := makeVideo(t, "320x240", 25, 3, "libx264", "mp4")
	reject("a cut-off file", plain[:len(plain)/3], "")
	reject("garbage in an MP4 wrapper", append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"), bytes.Repeat([]byte{0x55}, 4000)...), "")
	reject("too many bytes", make([]byte, MaxVideoBytes+1), "larger than")
	reject("too long", makeVideo(t, "64x48", 5, MaxVideoSeconds+5, "libx264", "mp4", "-preset", "ultrafast"), "longer than")
	reject("too fast", makeVideo(t, "64x48", MaxVideoFPS+24, 1, "libx264", "mp4"), "frames per second")
	reject("too big a picture", makeVideo(t, "4200x2400", 1, 1, "libx264", "mp4", "-preset", "ultrafast"), "larger than")
	reject("a codec that is not accepted", makeVideo(t, "64x48", 10, 1, "mjpeg", "avi", "-pix_fmt", "yuvj420p"), "not supported")
	// Exactly at the length limit is fine.
	if _, err := CheckVideo("", "", makeVideo(t, "64x48", 5, MaxVideoSeconds, "libx264", "mp4", "-preset", "ultrafast")); err != nil {
		t.Errorf("a video of exactly %d s: %v", MaxVideoSeconds, err)
	}
}

// decodeClipFrames decodes a whole generated clip (one loop and the closing
// keyframe) and returns each picture's checksum.
func decodeClipFrames(t *testing.T, ref *Reference, flv []byte) []string {
	t.Helper()
	stream, frames := clipVideoStream(t, ref, flv)
	sums := frameMD5s(t, stream)
	if len(sums) != frames {
		t.Fatalf("decoded %d of %d pictures", len(sums), frames)
	}
	return sums
}

func TestVideoClipEndToEnd(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	src := makeVideo(t, "640x480", 30, 4, "libx264", "mp4", "-movflags", "+faststart")
	res, err := GenerateVideo(context.Background(), ref, src, Options{PadKbps: 9000})
	if err != nil {
		t.Fatalf("GenerateVideo: %v", err)
	}
	t.Logf("video: %+v", res.Info)
	in := res.Info
	if !in.Verified || in.Frames != 240 || in.GOPs != 2 || in.DurationMs != 4000 {
		t.Fatalf("info %+v", in)
	}
	if in.AvgKbps < 8800 || in.AvgKbps > 9200 {
		t.Fatalf("average video bitrate %.0f kbps, want the stream's 9000 (padded)", in.AvgKbps)
	}

	// The relay's own loader accepts it, the compatibility gate passes, and the
	// decoder configuration is OBS's own, byte for byte.
	clip, err := relay.LoadClipFLV("video", bytes.NewReader(res.FLV), relay.DefaultClipLimits)
	if err != nil {
		t.Fatalf("relay.LoadClipFLV: %v", err)
	}
	if err := realLayout(t).CheckCompatible(clip.Layout); err != nil {
		t.Fatalf("the clip is not compatible with the live stream: %v", err)
	}
	vk, _ := clip.Layout.PrimaryVideo()
	if !bytes.Equal(clip.Layout.Tracks[vk].Config, ref.HVCC) {
		t.Fatal("the clip's hvcC is not byte-identical to the reference")
	}
	if clip.Duration != 4000 {
		t.Fatalf("clip duration %d ms, want 4000", clip.Duration)
	}
	keys := 0
	for _, p := range clip.Packets {
		if p.IsVideoFrame() && p.RA == media.ClosedRandomAccess {
			keys++
		}
	}
	if keys != 2 {
		t.Fatalf("%d keyframes in the loop, want 2", keys)
	}

	// An independent decode of the whole clip: every picture decodes, they are not
	// all one picture (it is a video), and the closing keyframe is the first
	// picture again (so the loop has no jump other than the cut from last to first).
	sums := decodeClipFrames(t, ref, res.FLV)
	if len(sums) != 241 {
		t.Fatalf("%d pictures, want 241 (two keyframe intervals and the closing keyframe)", len(sums))
	}
	distinct := map[string]bool{}
	for _, s := range sums {
		distinct[s] = true
	}
	if len(distinct) < 100 {
		t.Fatalf("only %d distinct pictures in a moving video", len(distinct))
	}
	if sums[240] != sums[0] {
		t.Fatal("the closing keyframe is not the first picture")
	}
	checkAudioDecodes(t, ref, res.FLV)
}

func TestVideoIsLetterboxedAndKeepsItsColours(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	// 4:3 into 16:9: bars at the sides, the picture scaled by 3 (640x480 -> 1920x1440).
	src := makeVideo(t, "640x480", 30, 2, "libx264", "mp4")
	res, err := GenerateVideo(context.Background(), ref, src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	stream, _ := clipVideoStream(t, ref, res.FLV)
	got := decodeFirstFrameYUV(t, stream, ref)
	w, h := ref.SPS.Width, ref.SPS.Height
	for _, x := range []int{5, 100, 300, w - 5, w - 100, w - 300} {
		if y := got[(h/2)*w+x]; y < 15 || y > 17 {
			t.Fatalf("pixel at x=%d in a bar has luma %d, want 16", x, y)
		}
	}
	// Our expected picture: the first source frame scaled by FFmpeg on its own.
	out, hadErr, err := runFFmpeg(context.Background(), "ffmpeg", 60*time.Second, nil, 64<<20, "-i", writeTemp(t, src), "-frames:v", "1",
		"-vf", "scale=1920:1440:flags=bicubic,pad=2560:1440:320:0:black,format=yuv420p", "-f", "rawvideo", "-")
	if err != nil || hadErr || len(out) != w*h*3/2 {
		t.Fatalf("expected picture: %v %v %d", err, hadErr, len(out))
	}
	n := w * h
	if p := psnr(got[:n], out[:n]); p < 28 {
		t.Fatalf("luma PSNR %.1f dB against the scaled source", p)
	}
	if p := psnr(got[n:], out[n:]); p < 28 {
		t.Fatalf("chroma PSNR %.1f dB against the scaled source (colour matrix or range wrong?)", p)
	}
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "in.bin")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestShortVideoIsHeldToWholeKeyframeIntervals(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	// Half a second of video: one keyframe interval (2 s), the last picture held.
	src := makeVideo(t, "320x180", 30, 0.5, "libx264", "mp4")
	res, err := GenerateVideo(context.Background(), ref, src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Info.Frames != 120 || res.Info.GOPs != 1 {
		t.Fatalf("info %+v", res.Info)
	}
	stream, frames := clipVideoStream(t, ref, res.FLV)
	if frames != 121 {
		t.Fatalf("%d pictures, want 121", frames)
	}
	// Pictures 5 and 20 are inside the half second of video, 60 and 119 after it:
	// the video moves, and what follows it is the last picture held (not
	// bit-identical, as the encoder refines a held picture, but the same picture).
	w, h := ref.SPS.Width, ref.SPS.Height
	pics := decodePictures(t, stream, w, h, 5, 20, 60, 119)
	if p := psnr(pics[0][:w*h], pics[1][:w*h]); p > 35 {
		t.Fatalf("pictures 5 and 20 are alike (%.1f dB): the video does not move", p)
	}
	if p := psnr(pics[2][:w*h], pics[3][:w*h]); p < 45 {
		t.Fatalf("pictures 60 and 119 differ (%.1f dB): the last picture is not held", p)
	}
}

// decodePictures decodes an Annex B stream and returns the raw yuv420p pictures
// with the given indexes.
func decodePictures(t *testing.T, annexB []byte, w, h int, idx ...int) [][]byte {
	t.Helper()
	var sel []string
	for _, i := range idx {
		sel = append(sel, fmt.Sprintf("eq(n\\,%d)", i))
	}
	out, hadErr, err := runFFmpeg(context.Background(), "ffmpeg", 120*time.Second, annexB, 256<<20,
		"-f", "hevc", "-i", "pipe:0", "-vf", "select="+strings.Join(sel, "+"), "-fps_mode", "passthrough", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-")
	if err != nil || hadErr {
		t.Fatalf("decode: %v %v", err, hadErr)
	}
	size := w * h * 3 / 2
	if len(out) != size*len(idx) {
		t.Fatalf("decoded %d bytes, want %d", len(out), size*len(idx))
	}
	var pics [][]byte
	for i := range idx {
		pics = append(pics, out[i*size:(i+1)*size])
	}
	return pics
}

func TestVideoWithoutPaddingStaysAsSmallAsItIs(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	src := makeVideo(t, "320x180", 30, 2, "libx264", "mp4")
	res, err := GenerateVideo(context.Background(), ref, src, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Info.AvgKbps > 6000 {
		t.Fatalf("average %.0f kbps without padding: the encoder's rate cap was not applied", res.Info.AvgKbps)
	}
}

func TestVideoOtherEncoderConfigurations(t *testing.T) {
	needFFmpeg(t)
	base := realRef(t)
	// The same alternative reference streams the picture generator is checked
	// against: other coding block sizes, partial CTUs at both edges, a cropped
	// 1080p picture, temporal motion vector prediction as x265 writes it, and
	// parameter sets without the reference picture sets and cabac_init_flag that
	// the NVENC reference has.
	cases := map[string]struct {
		w, h int
		x265 string
	}{
		"ctb64 mincb8 no tskip signhide fixed qp": {1280, 720, "ctu=64:min-cu-size=8:tskip=0:signhide=1:aq-mode=0:strong-intra-smoothing=1:sao=0:no-amp=1:rect=0:tu-intra-depth=1:tu-inter-depth=1:cbqpoffset=2:crqpoffset=-1:wpp=0:bframes=0:temporal-mvp=0"},
		"ctb64 partial CTUs both edges, tmvp":     {1160, 680, "ctu=64:min-cu-size=8:aq-mode=0:tskip=0:signhide=0:wpp=0:bframes=0"},
		"1080p cropped, deblock offsets, tmvp":    {1920, 1080, "ctu=32:min-cu-size=16:aq-mode=2:qg-size=16:wpp=0:bframes=0:deblock=1,-1:b-intra=0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ref := altReference(t, base, c.w, c.h, c.x265)
			ref.GOPFrames = 30
			t.Logf("coded %dx%d, visible %dx%d, ctb %d, mincb %d, tmvp %v, rps in SPS %d, cabac_init_present %v", ref.SPS.Width, ref.SPS.Height, ref.SPS.CropWidth(), ref.SPS.CropHeight(),
				1<<ref.SPS.Log2CtbSize, 1<<ref.SPS.Log2MinCb, ref.SPS.TemporalMVP, ref.SPS.NumShortTermRPS, ref.PPS.CabacInitPresent)
			src := makeVideo(t, "480x270", 30, 2, "libx264", "mp4")
			res, err := GenerateVideo(context.Background(), ref, src, Options{PadKbps: 3000})
			if err != nil {
				t.Fatalf("generation: %v", err)
			}
			if !res.Info.Verified || res.Info.Frames != 120 {
				t.Fatalf("info %+v", res.Info)
			}
			sums := decodeClipFrames(t, ref, res.FLV)
			if sums[len(sums)-1] != sums[0] {
				t.Fatal("the closing keyframe is not the first picture")
			}
		})
	}
}

func TestBadVideosAreRefusedByTheGenerator(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	good := makeVideo(t, "160x90", 10, 1, "libx264", "mp4")
	for name, data := range map[string][]byte{
		"a picture":   testPNG(64, 64),
		"cut off":     good[:len(good)/2],
		"mp4 garbage": append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"), bytes.Repeat([]byte{7}, 3000)...),
	} {
		if _, err := GenerateVideo(context.Background(), ref, data, Options{}); err == nil || !errors.Is(err, ErrVideo) {
			t.Errorf("%s: want a video error, got %v", name, err)
		}
	}
}

func TestSlowPreparationIsReportedAsTooLong(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	src := makeVideo(t, "320x180", 30, 2, "libx264", "mp4")
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	_, err := GenerateVideo(ctx, ref, src, Options{})
	if err == nil || !errors.Is(err, ErrVideo) || !strings.Contains(err.Error(), "took more than") {
		t.Fatalf("got %v", err)
	}
}

// TestRelayFailsOverOntoAGeneratedVideo is the video counterpart of the black
// clip's failover test: OBS's real capture flows through a relay channel into a
// fake Twitch sink, OBS is cut off, and the relay plays the prepared video on the
// same outgoing session, looping it. The sink enforces the IVS-style rules; the
// whole outgoing stream, splice included, is decoded by FFmpeg, and the pictures
// after the splice are the video's own, in order, loop included.
func TestRelayFailsOverOntoAGeneratedVideo(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	src := makeVideo(t, "640x360", 30, 4, "libx264", "mp4", "-movflags", "+faststart")
	gen, err := GenerateVideo(context.Background(), ref, src, Options{PadKbps: 9000})
	if err != nil {
		t.Fatal(err)
	}
	clip, err := relay.LoadClipFLV("generated-video", bytes.NewReader(gen.FLV), relay.DefaultClipLimits)
	if err != nil {
		t.Fatal(err)
	}
	clipSums := decodeClipFrames(t, ref, gen.FLV)[:240] // one loop

	sink, err := fakesink.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ch := relay.NewChannel("generated-video", relay.Config{
		Delay: 400 * time.Millisecond, StallTimeout: 250 * time.Millisecond, ReturnStable: 600 * time.Millisecond, RequireFallback: true,
	})
	defer ch.Close()
	if err := ch.SetClip(clip); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(capturePath)
	if err != nil {
		t.Skip("no capture")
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
	const mediaMs = 6500
	pushed := make(chan struct{})
	go func() {
		defer close(pushed)
		start := time.Now()
		for {
			tag, err := fr.ReadTag()
			if err != nil || tag.Timestamp > mediaMs {
				return
			}
			if tag.Type != 18 {
				time.Sleep(time.Until(start.Add(time.Duration(tag.Timestamp) * time.Millisecond)))
			}
			if h.Push(tag.Type, tag.Timestamp, tag.Body) != nil {
				return
			}
		}
	}()
	time.Sleep(1500 * time.Millisecond)
	if err := ch.Start(publish.Target{ServerURL: sink.URL(), Key: "synthetic-test-key", Mode: publish.ModeLocal}); err != nil {
		t.Fatalf("the relay refused to start with the generated video as fallback: %v", err)
	}
	waitSource := func(want relay.SourceKind, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for time.Now().Before(deadline) {
			if st, err := ch.Status(); err == nil && st.Source == want && st.Output == relay.OutputLive {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		st, _ := ch.Status()
		t.Fatalf("timeout waiting for source %s; status %+v", want, st)
	}
	waitSource(relay.SourceIngest, 4*time.Second)
	<-pushed
	h.Close() // OBS is gone
	waitSource(relay.SourceFallback, 3*time.Second)
	time.Sleep(5 * time.Second) // longer than the 4 s clip: it loops once
	if err := ch.Stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	sessions := sink.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("%d outgoing sessions, want exactly 1", len(sessions))
	}
	recs, violations, _ := sessions[0].Snapshot()
	if len(violations) > 0 {
		t.Fatalf("sink violations: %v", violations)
	}
	nals, _ := media.HEVCParameterSets(ref.HVCC)
	var stream [][]byte
	for _, n := range nals {
		if tp := media.HEVCNalType(n); tp >= 32 && tp <= 34 {
			stream = append(stream, n)
		}
	}
	var videoTS, keyTS []int64
	var base, lastTS int64
	first := true
	for _, r := range recs {
		if r.Type == 18 {
			continue
		}
		if first {
			base, lastTS, first = int64(r.TS), int64(r.TS), false
		} else {
			base += int64(int32(uint32(int64(r.TS)) - uint32(lastTS)))
			lastTS = int64(r.TS)
		}
		if r.Info.Kind == media.KindVideo && r.Info.Type == media.TypeCodedFrames && r.Info.Track == 0 {
			videoTS = append(videoTS, base)
			if r.Info.Key {
				keyTS = append(keyTS, base)
			}
			_ = media.ForEachNAL(r.Info.Payload, ref.LengthSize, func(n []byte) bool {
				if media.HEVCNalType(n) < 32 {
					stream = append(stream, n)
				}
				return true
			})
		}
	}
	if len(videoTS) < 600 {
		t.Fatalf("only %d video frames reached the sink", len(videoTS))
	}
	endTS := videoTS[len(videoTS)-1]
	var late []int64
	for _, k := range keyTS {
		if k > endTS-5000 {
			late = append(late, k)
		}
	}
	if len(late) < 2 {
		t.Fatalf("keyframes in the last 5 s: %v", late)
	}
	for i := 1; i < len(late); i++ {
		if d := late[i] - late[i-1]; d < 1990 || d > 2010 {
			t.Fatalf("keyframe spacing %d ms in the fallback part, want 2000", d)
		}
	}

	// FFmpeg decodes the whole outgoing stream without a complaint, and after the
	// splice the pictures are the clip's own, in order, first loop and the start
	// of the second.
	sums := frameMD5s(t, annexBJoin(stream...))
	if len(sums) < len(videoTS)-5 {
		t.Fatalf("decoded %d of %d frames", len(sums), len(videoTS))
	}
	start := -1
	for i := 100; i+len(clipSums) <= len(sums); i++ {
		if sums[i] == clipSums[0] && sums[i+1] == clipSums[1] && sums[i+2] == clipSums[2] {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatal("the clip's first picture does not appear after the OBS part")
	}
	for k := 0; k < len(clipSums) && start+k < len(sums); k++ {
		if sums[start+k] != clipSums[k] {
			t.Fatalf("outgoing picture %d after the splice differs from the clip's picture %d", start+k, k)
		}
	}
	if rest := len(sums) - start - len(clipSums); rest > 20 {
		for k := 0; k < min(rest, 100); k++ {
			if sums[start+len(clipSums)+k] != clipSums[k] {
				t.Fatalf("the second loop's picture %d differs from the clip's", k)
			}
		}
	}
	t.Logf("decoded %d frames; the clip starts at %d and plays %d pictures (one loop is %d)", len(sums), start, len(sums)-start, len(clipSums))
}

func TestTheUploadIsWrittenWhereTheRelayAsksAndRemoved(t *testing.T) {
	needFFmpeg(t)
	tmp := filepath.Join(t.TempDir(), "tmp")
	// Old leftovers of ours (from a stopped run) are swept; anything else stays.
	_ = os.MkdirAll(filepath.Join(tmp, "lsr-video-old"), 0o700)
	_ = os.MkdirAll(filepath.Join(tmp, "somebody-else"), 0o700)
	old := time.Now().Add(-3 * time.Hour)
	_ = os.Chtimes(filepath.Join(tmp, "lsr-video-old"), old, old)
	_ = os.Chtimes(filepath.Join(tmp, "somebody-else"), old, old)
	if _, err := CheckVideo("", tmp, makeVideo(t, "160x90", 10, 1, "libx264", "mp4")); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(tmp)
	if len(left) != 1 || left[0].Name() != "somebody-else" {
		t.Fatalf("after a check the directory holds %v, want only what is not ours", left)
	}
}
