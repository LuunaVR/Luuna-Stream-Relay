package fallbackgen

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

const capturePath = "../../testdata/obs-nvenc-8s.flv"

var (
	refOnce sync.Once
	refVal  *Reference
	refErr  error
)

// realRef learns the Reference from a real OBS NVENC capture (2560x1440,
// 60 fps, HEVC with B-frames, live and VOD AAC tracks), feeding the Observer
// the same messages the relay's ingest would.
func realRef(t *testing.T) *Reference {
	t.Helper()
	f, err := os.Open(capturePath)
	if err != nil {
		t.Skipf("the real OBS capture %s is not available: %v", capturePath, err)
	}
	defer f.Close()
	refOnce.Do(func() {
		fr, err := media.NewFLVReader(f)
		if err != nil {
			refErr = err
			return
		}
		o := NewObserver()
		var unwrap int64
		for {
			tag, err := fr.ReadTag()
			if err != nil {
				break
			}
			unwrap = int64(tag.Timestamp)
			o.Add(tag.Type, unwrap, tag.Body)
		}
		refVal, refErr = o.Reference()
	})
	if refErr != nil {
		t.Fatalf("learning the reference from the real capture: %v", refErr)
	}
	r := *refVal
	return &r
}

func needFFmpeg(t *testing.T) {
	t.Helper()
	if err := Available(""); err != nil {
		t.Skipf("FFmpeg with libx265 is not available: %v", err)
	}
}

func TestObserverLearnsTheRealStream(t *testing.T) {
	r := realRef(t)
	s := r.SPS
	if s.Width != 2560 || s.Height != 1440 || s.Log2CtbSize != 5 || s.Log2MinCb != 4 {
		t.Fatalf("SPS %+v", *s)
	}
	if r.GOPFrames != 120 {
		t.Fatalf("GOPFrames %d, want 120", r.GOPFrames)
	}
	if math.Abs(r.FrameMs-1000.0/60) > 0.05 {
		t.Fatalf("FrameMs %v, want about 16.667", r.FrameMs)
	}
	if r.IDRType != media.HEVCNalIDRWRADL || r.IDRCTS < 16 || r.IDRCTS > 50 {
		t.Fatalf("IDR type %d cts %d", r.IDRType, r.IDRCTS)
	}
	if len(r.Audio) != 2 || r.Audio[0].SampleRate != 48000 || len(r.Audio[0].Silent) == 0 {
		t.Fatalf("audio %+v", r.Audio)
	}
	if len(r.Headers) != 3 || r.Metadata == nil || len(r.IDRPrefix) != 2 || len(r.IDRSuffix) < 3 || len(r.PPrefix) != 1 {
		t.Fatalf("headers %d metadata %v idr prefix %d suffix %d p prefix %d", len(r.Headers), r.Metadata != nil, len(r.IDRPrefix), len(r.IDRSuffix), len(r.PPrefix))
	}
	for _, n := range append(append(slices.Clone(r.IDRPrefix), r.IDRSuffix...), r.PPrefix...) {
		if tp := media.HEVCNalType(n); tp != media.HEVCNalPrefixSEI && tp != media.HEVCNalSuffixSEI {
			t.Fatalf("unexpected NAL type %d in the copied structure", tp)
		}
	}
}

func TestObserverNeedsEnoughOfTheStream(t *testing.T) {
	if _, err := NewObserver().Reference(); !errors.Is(err, ErrNeedMoreInput) {
		t.Fatalf("empty observer: %v", err)
	}
	f, err := os.Open(capturePath)
	if err != nil {
		t.Skip("no capture")
	}
	defer f.Close()
	fr, _ := media.NewFLVReader(f)
	o := NewObserver()
	frames := 0
	for frames < 60 { // half a keyframe interval: one keyframe only
		tag, err := fr.ReadTag()
		if err != nil {
			break
		}
		o.Add(tag.Type, int64(tag.Timestamp), tag.Body)
		if tag.Type == 9 {
			frames++
		}
	}
	if _, err := o.Reference(); !errors.Is(err, ErrNeedMoreInput) {
		t.Fatalf("one keyframe is not enough: %v", err)
	}
}

// --------------------------------------------------------------- decoding --

// clipVideoStream returns the clip's video access units as an Annex B stream
// (parameter sets from the reference's hvcC first) and the number of frames.
func clipVideoStream(t *testing.T, ref *Reference, flv []byte) ([]byte, int) {
	t.Helper()
	fr, err := media.NewFLVReader(bytes.NewReader(flv))
	if err != nil {
		t.Fatal(err)
	}
	nals, _ := media.HEVCParameterSets(ref.HVCC)
	var stream [][]byte
	for _, n := range nals {
		if tp := media.HEVCNalType(n); tp >= 32 && tp <= 34 {
			stream = append(stream, n)
		}
	}
	frames := 0
	for {
		tag, err := fr.ReadTag()
		if err != nil {
			break
		}
		if tag.Type != 9 {
			continue
		}
		info, err := media.ParseVideo(tag.Body)
		if err != nil {
			t.Fatal(err)
		}
		if info.Type != media.TypeCodedFrames {
			continue
		}
		frames++
		_ = media.ForEachNAL(info.Payload, ref.LengthSize, func(n []byte) bool {
			if tp := media.HEVCNalType(n); tp < 32 {
				stream = append(stream, n)
			}
			return true
		})
	}
	return annexBJoin(stream...), frames
}

func frameMD5s(t *testing.T, annexB []byte) []string {
	t.Helper()
	out, hadErr, err := runFFmpeg(context.Background(), "ffmpeg", 120*time.Second, annexB, 16<<20, "-f", "hevc", "-i", "pipe:0", "-f", "framemd5", "-")
	if err != nil {
		t.Fatal(err)
	}
	if hadErr {
		t.Fatal("FFmpeg reported decoding problems")
	}
	var sums []string
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		sums = append(sums, strings.TrimSpace(strings.Split(line, ",")[5]))
	}
	return sums
}

func allEqual(s []string) bool {
	for _, v := range s {
		if v != s[0] {
			return false
		}
	}
	return len(s) > 0
}

// adtsFrame wraps a raw AAC frame for FFmpeg's ADTS demuxer.
func adtsFrame(asc []byte, frame []byte) []byte {
	obj := int(asc[0] >> 3)
	idx := int((asc[0]&7)<<1 | asc[1]>>7)
	ch := int((asc[1] >> 3) & 0xf)
	l := len(frame) + 7
	h := []byte{
		0xff, 0xf1,
		byte((obj-1)<<6 | idx<<2 | ch>>2),
		byte((ch&3)<<6 | l>>11),
		byte(l >> 3 & 0xff),
		byte((l&7)<<5 | 0x1f),
		0xfc,
	}
	return append(h, frame...)
}

func checkAudioDecodes(t *testing.T, ref *Reference, flv []byte) {
	t.Helper()
	fr, _ := media.NewFLVReader(bytes.NewReader(flv))
	perTrack := map[media.TrackKey][]byte{}
	counts := map[media.TrackKey]int{}
	for {
		tag, err := fr.ReadTag()
		if err != nil {
			break
		}
		if tag.Type != 8 {
			continue
		}
		info, err := media.ParseAudio(tag.Body)
		if err != nil || info.Type != media.TypeCodedFrames {
			continue
		}
		k := info.TrackKey()
		for _, a := range ref.Audio {
			if a.Key == k {
				perTrack[k] = append(perTrack[k], adtsFrame(a.Config, info.Payload)...)
				counts[k]++
			}
		}
	}
	for _, a := range ref.Audio {
		if counts[a.Key] == 0 {
			t.Fatalf("no audio frames for %s", a.Key)
		}
		_, hadErr, err := runFFmpeg(context.Background(), "ffmpeg", 60*time.Second, perTrack[a.Key], 1<<20, "-f", "aac", "-i", "pipe:0", "-f", "null", "-")
		if err != nil || hadErr {
			t.Fatalf("audio track %s does not decode cleanly (err %v, stderr %v)", a.Key, err, hadErr)
		}
	}
}

// loadReal loads the real capture through the relay's own clip loader to get
// the layout a live session would have.
func realLayout(t *testing.T) *relay.Layout {
	t.Helper()
	f, err := os.Open(capturePath)
	if err != nil {
		t.Skip("no capture")
	}
	defer f.Close()
	c, err := relay.LoadClipFLV("capture", f, relay.DefaultClipLimits)
	if err != nil {
		t.Fatal(err)
	}
	return c.Layout
}

// ------------------------------------------------------------------ tests --

func TestBlackClipEndToEnd(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	res, err := GenerateBlack(context.Background(), ref, Options{})
	if err != nil {
		t.Fatal(err)
	}
	in := res.Info
	t.Logf("black: %+v", in)
	if !in.Verified || in.GOPs != 4 || in.Frames != 480 || in.DurationMs != 8000 || in.CRF != 18 {
		t.Fatalf("info %+v", in)
	}
	if in.IDRBytes > 4096 || in.AvgKbps > 300 {
		t.Fatalf("a black picture should be tiny: %+v", in)
	}

	// The relay's own loader accepts it and the compatibility gate passes.
	clip, err := relay.LoadClipFLV("generated", bytes.NewReader(res.FLV), relay.DefaultClipLimits)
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
	if clip.Duration != 8000 || math.Abs(clip.FrameDuration-1000.0/60) > 0.01 {
		t.Fatalf("clip timing: duration %d, frame %.4f ms", clip.Duration, clip.FrameDuration)
	}
	keys := 0
	for _, p := range clip.Packets {
		if p.IsVideoFrame() && p.RA == media.ClosedRandomAccess {
			keys++
		}
	}
	if keys != 4 {
		t.Fatalf("%d keyframes in the loop, want 4", keys)
	}

	// Independent decode of every picture of the whole clip.
	stream, frames := clipVideoStream(t, ref, res.FLV)
	if frames != 481 {
		t.Fatalf("%d frames in the file, want 481 (4 GOPs and the closing keyframe)", frames)
	}
	sums := frameMD5s(t, stream)
	if len(sums) != frames || !allEqual(sums) {
		t.Fatalf("decoded %d frames, all identical: %v", len(sums), allEqual(sums))
	}
	checkAudioDecodes(t, ref, res.FLV)
}

func TestSolidColourClipDecodesToThatColour(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	res, err := GenerateSolid(context.Background(), ref, [3]uint8{200, 30, 40}, Options{Seconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	stream, frames := clipVideoStream(t, ref, res.FLV)
	sums := frameMD5s(t, stream)
	if len(sums) != frames || !allEqual(sums) {
		t.Fatalf("frames differ (%d decoded)", len(sums))
	}
	y := decodeFirstFrameYUV(t, stream, ref)
	want := rgbToYUV420(solidCanvas(ref, [3]uint8{200, 30, 40}))
	if p := psnr(y[:ref.SPS.Width*ref.SPS.Height], want[:ref.SPS.Width*ref.SPS.Height]); p < 40 {
		t.Fatalf("luma PSNR %.1f dB against the requested colour", p)
	}
}

func solidCanvas(ref *Reference, rgb [3]uint8) *rgbImage {
	c := newRGB(ref.SPS.Width, ref.SPS.Height)
	for i := 0; i < len(c.pix); i += 3 {
		c.pix[i], c.pix[i+1], c.pix[i+2] = rgb[0], rgb[1], rgb[2]
	}
	return c
}

// decodeFirstFrameYUV decodes the first picture of an Annex B stream to raw
// planar yuv420p.
func decodeFirstFrameYUV(t *testing.T, annexB []byte, ref *Reference) []byte {
	t.Helper()
	out, hadErr, err := runFFmpeg(context.Background(), "ffmpeg", 60*time.Second, annexB, 64<<20,
		"-f", "hevc", "-i", "pipe:0", "-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "yuv420p", "-")
	if err != nil || hadErr {
		t.Fatalf("decode: %v %v", err, hadErr)
	}
	return out
}

func psnr(a, b []byte) float64 {
	if len(a) != len(b) {
		return 0
	}
	var se float64
	for i := range a {
		d := float64(a[i]) - float64(b[i])
		se += d * d
	}
	if se == 0 {
		return 99
	}
	return 10 * math.Log10(255*255/(se/float64(len(a))))
}

// testPNG draws a picture with detail: a gradient, bars and a few shapes.
func testPNG(w, h int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.NRGBA{uint8(255 * x / w), uint8(255 * y / h), uint8(128 + 100*math.Sin(float64(x+y)/40)), 255}
			if (x/64+y/64)%2 == 0 {
				c.R /= 2
			}
			img.SetNRGBA(x, y, c)
		}
	}
	for y := h / 3; y < h/3+h/8; y++ {
		for x := w / 4; x < w*3/4; x++ {
			img.SetNRGBA(x, y, color.NRGBA{255, 255, 255, 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func TestImageClipEndToEnd(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	data := testPNG(1920, 1080)
	res, err := GenerateImage(context.Background(), ref, data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	in := res.Info
	t.Logf("image: %+v", in)
	if !in.Verified || in.IDRBytes > 250<<10 {
		t.Fatalf("info %+v", in)
	}
	if in.AvgKbps > 4000 {
		t.Fatalf("average video bitrate %.0f kbps is too high for a still", in.AvgKbps)
	}
	if _, err := relay.LoadClipFLV("generated", bytes.NewReader(res.FLV), relay.DefaultClipLimits); err != nil {
		t.Fatal(err)
	}
	stream, frames := clipVideoStream(t, ref, res.FLV)
	sums := frameMD5s(t, stream)
	if len(sums) != frames || !allEqual(sums) {
		t.Fatalf("frames differ (%d decoded)", len(sums))
	}
	// The picture looks like the source: compare with our own conversion.
	img, _ := decodeImage(data)
	want := rgbToYUV420(renderContain(toRGB(img), ref.canvas(), [3]uint8{}))
	got := decodeFirstFrameYUV(t, stream, ref)
	n := ref.SPS.Width * ref.SPS.Height
	if p := psnr(got[:n], want[:n]); p < 30 {
		t.Fatalf("luma PSNR %.1f dB against the source image", p)
	}
}

func TestPortraitImageIsLetterboxedNotStretchedOrCropped(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	res, err := GenerateImage(context.Background(), ref, testPNG(600, 1000), Options{Seconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	stream, _ := clipVideoStream(t, ref, res.FLV)
	got := decodeFirstFrameYUV(t, stream, ref)
	w, h := ref.SPS.Width, ref.SPS.Height
	// A 600x1000 picture scaled to height 1440 is 864 wide, centred: the bars are
	// 848 px each side and must be black (Y = 16), the middle must not.
	for _, x := range []int{5, 400, 800} {
		if y := got[(h/2)*w+x]; y < 15 || y > 17 {
			t.Fatalf("pixel at x=%d in the left bar has luma %d, want 16", x, y)
		}
	}
	for _, x := range []int{w - 5, w - 400, w - 800} {
		if y := got[(h/2)*w+x]; y < 15 || y > 17 {
			t.Fatalf("pixel at x=%d in the right bar has luma %d, want 16", x, y)
		}
	}
	var mid, dark int
	for x := 900; x < 1700; x += 7 {
		mid++
		if got[(h/3)*w+x] <= 17 {
			dark++
		}
	}
	if dark > mid/2 {
		t.Fatal("the picture area is black: the image was lost")
	}
}

func TestPOCWrapAroundAndLongGOP(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	ref.GOPFrames = 300 // slice_pic_order_cnt_lsb has 8 bits: it wraps inside the GOP
	res, err := GenerateBlack(context.Background(), ref, Options{Seconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Info.GOPs != 1 || res.Info.Frames != 300 {
		t.Fatalf("info %+v", res.Info)
	}
	stream, frames := clipVideoStream(t, ref, res.FLV)
	if frames != 301 {
		t.Fatalf("%d frames", frames)
	}
	sums := frameMD5s(t, stream)
	if len(sums) != frames || !allEqual(sums) {
		t.Fatalf("a frame differs from the keyframe after the POC wrapped (%d decoded of %d)", len(sums), frames)
	}
}

func TestPaddingToABitrate(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	res, err := GenerateBlack(context.Background(), ref, Options{Seconds: 2, PadKbps: 6000})
	if err != nil {
		t.Fatal(err)
	}
	if res.Info.AvgKbps < 5500 || res.Info.AvgKbps > 6600 {
		t.Fatalf("average %.0f kbps, want about 6000", res.Info.AvgKbps)
	}
	stream, frames := clipVideoStream(t, ref, res.FLV)
	sums := frameMD5s(t, stream)
	if len(sums) != frames || !allEqual(sums) {
		t.Fatal("filler data changed the decoded pictures")
	}
	if _, err := relay.LoadClipFLV("padded", bytes.NewReader(res.FLV), relay.DefaultClipLimits); err != nil {
		t.Fatal(err)
	}
}

func TestMismatchingEncoderSettingsAreRefused(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	// Force x265 to write a different intra-smoothing flag than the reference's.
	res, err := GenerateBlack(context.Background(), ref, Options{x265Extra: "strong-intra-smoothing=1"})
	if err == nil || res != nil {
		t.Fatalf("a clip was produced with mismatching parameter sets: %v", err)
	}
	if !errors.Is(err, ErrIncompatible) || !strings.Contains(err.Error(), "strong_intra_smoothing_enabled_flag") {
		t.Fatalf("the error should name the mismatching field: %v", err)
	}
	// And a CTB size change.
	_, err = GenerateBlack(context.Background(), ref, Options{x265Extra: "ctu=64"})
	if !errors.Is(err, ErrIncompatible) || !strings.Contains(err.Error(), "ctb_log2_size") {
		t.Fatalf("CTB size mismatch: %v", err)
	}
}

func TestUnsupportedReferencesAreRefused(t *testing.T) {
	ref := realRef(t)
	cases := map[string]func(r *Reference){
		"scaling lists": func(r *Reference) { r.SPS.ScalingListEnabled = true },
		"4:2:2":         func(r *Reference) { r.SPS.ChromaFormatIdc = 2 },
		"10-bit":        func(r *Reference) { r.SPS.BitDepthLuma, r.SPS.BitDepthChroma = 10, 10 },
		"tiles":         func(r *Reference) { r.PPS.Tiles = true },
		"lossless":      func(r *Reference) { r.PPS.TransquantBypass = true },
	}
	for name, mod := range cases {
		r := *ref
		sps, pps := *ref.SPS, *ref.PPS
		r.SPS, r.PPS = &sps, &pps
		mod(&r)
		if err := checkSupported(r.SPS, r.PPS); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
	empty := &Reference{}
	if _, err := GenerateBlack(context.Background(), empty, Options{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("empty reference: %v", err)
	}
}

// altReference builds a reference whose parameter sets were written by x265
// with other settings (and optionally another picture size), to prove the
// derivation, the compatibility check, the boundary handling of the P slice
// writer and the decode self-check work for streams other than the one NVENC
// configuration in the capture.
func altReference(t *testing.T, base *Reference, w, h int, x265 string) *Reference {
	t.Helper()
	cs := canvasSpec{W: w, H: h, VisW: w, VisH: h}
	yuv := rgbToYUV420(renderContain(nil, cs, [3]uint8{}))
	out, _, err := runFFmpeg(context.Background(), "ffmpeg", 60*time.Second, yuv, 16<<20,
		"-f", "rawvideo", "-pix_fmt", "yuv420p", "-video_size", fmt.Sprintf("%dx%d", w, h), "-framerate", "60", "-i", "pipe:0",
		"-frames:v", "1", "-c:v", "libx265", "-x265-params", "keyint=1:repeat-headers=1:log-level=error:"+x265, "-f", "hevc", "pipe:1")
	if err != nil {
		t.Fatal(err)
	}
	hvcc := slices.Clone(base.HVCC[:22])
	hvcc = append(hvcc, 3)
	for _, typ := range []int{32, 33, 34} {
		for _, n := range annexBSplit(out) {
			if media.HEVCNalType(n) == typ {
				hvcc = append(hvcc, 0x80|byte(typ), 0, 1)
				var l [2]byte
				binary.BigEndian.PutUint16(l[:], uint16(len(n)))
				hvcc = append(hvcc, l[:]...)
				hvcc = append(hvcc, n...)
				break
			}
		}
	}
	r := *base
	r.HVCC = hvcc
	if err := r.prepare(); err != nil {
		t.Fatalf("alt reference: %v", err)
	}
	return &r
}

func TestOtherEncoderConfigurationsAreDerivedAndVerified(t *testing.T) {
	needFFmpeg(t)
	base := realRef(t)
	cases := map[string]struct {
		w, h int
		x265 string
	}{
		// CTB 64: a 1440-line picture has partial CTUs on the bottom edge, which
		// the writer must split implicitly, exactly as a decoder expects.
		"ctb64 mincb8 no tskip signhide fixed qp": {2560, 1440, "ctu=64:min-cu-size=8:tskip=0:signhide=1:aq-mode=0:strong-intra-smoothing=1:sao=0:no-amp=1:rect=0:tu-intra-depth=1:tu-inter-depth=1:cbqpoffset=2:crqpoffset=-1:wpp=0:bframes=0"},
		// Partial CTUs on the right and bottom edges at the same time (1960 and 1080 are
		// not multiples of 64): blocks are forced to split to different depths, so the
		// split_cu_flag context depends on deeper neighbours.
		"ctb64 partial CTUs both edges": {1960, 1080, "ctu=64:min-cu-size=8:aq-mode=0:tskip=0:signhide=0:wpp=0:bframes=0"},
		// A picture whose height is not a CTB multiple and has a conformance window.
		"1080p cropped": {1920, 1080, "ctu=32:min-cu-size=16:aq-mode=2:qg-size=16:wpp=0:bframes=0:deblock=1:-1:b-intra=0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			ref := altReference(t, base, c.w, c.h, c.x265)
			t.Logf("coded %dx%d, visible %dx%d, ctb %d, mincb %d, cuqpdelta %v/%d", ref.SPS.Width, ref.SPS.Height, ref.SPS.CropWidth(), ref.SPS.CropHeight(),
				1<<ref.SPS.Log2CtbSize, 1<<ref.SPS.Log2MinCb, ref.PPS.CuQPDelta, ref.PPS.DiffCuQPDeltaDepth)
			res, err := GenerateImage(context.Background(), ref, testPNG(1280, 720), Options{Seconds: 2})
			if err != nil {
				t.Fatalf("generation: %v", err)
			}
			if !res.Info.Verified {
				t.Fatal("not verified")
			}
			stream, frames := clipVideoStream(t, ref, res.FLV)
			sums := frameMD5s(t, stream)
			if len(sums) != frames || !allEqual(sums) {
				t.Fatalf("frames differ (%d decoded of %d)", len(sums), frames)
			}
		})
	}
}

// ---------------------------------------------------------- image handling --

func TestImageUploadsAreValidatedBeforeDecoding(t *testing.T) {
	good := testPNG(64, 64)
	if _, err := decodeImage(good); err != nil {
		t.Fatal(err)
	}
	huge := make([]byte, MaxImageBytes+1)
	copy(huge, pngMagic)
	wide := testPNG(MaxImageDim+1, 2)
	bigArea := testPNG(7000, 7000) // 49 megapixels, over the 40 MP cap
	cases := map[string][]byte{
		"empty":            nil,
		"text":             []byte("hello"),
		"gif":              []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;"),
		"svg":              []byte("<svg xmlns='http://www.w3.org/2000/svg'/>"),
		"too many bytes":   huge,
		"truncated png":    good[:20],
		"too wide":         wide,
		"too many pixels":  bigArea,
		"jpeg magic only":  {0xff, 0xd8, 0xff, 0xe0, 0, 0},
		"png magic + junk": append(append([]byte{}, pngMagic...), make([]byte, 40)...),
	}
	for name, data := range cases {
		if _, err := decodeImage(data); !errors.Is(err, ErrImage) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRendering(t *testing.T) {
	// A solid black canvas converts to the limited-range black of BT.709.
	c := newRGB(32, 16)
	y := rgbToYUV420(c)
	if y[0] != 16 || y[32*16] != 128 || y[32*16+32*16/4] != 128 {
		t.Fatalf("black -> Y %d U %d V %d, want 16 128 128", y[0], y[32*16], y[32*16+32*16/4])
	}
	// White: Y 235, chroma neutral.
	for i := range c.pix {
		c.pix[i] = 255
	}
	y = rgbToYUV420(c)
	if y[0] != 235 || y[32*16] != 128 {
		t.Fatalf("white -> Y %d U %d", y[0], y[32*16])
	}
	// Letterbox geometry: a 2:1 image in a 100x100 window is 100x50, centred.
	src := newRGB(200, 100)
	for i := range src.pix {
		src.pix[i] = 255
	}
	out := renderContain(src, canvasSpec{W: 100, H: 100, VisW: 100, VisH: 100}, [3]uint8{})
	if out.pix[(10*100+50)*3] != 0 || out.pix[(50*100+50)*3] != 255 || out.pix[(90*100+50)*3] != 0 {
		t.Fatal("the image is not centred with bars above and below")
	}
	// Downscaling keeps flat areas flat (normalised kernel).
	flat := resize(src, 37, 19)
	for _, v := range flat.pix {
		if v != 255 {
			t.Fatalf("a flat image changed value while scaling: %d", v)
		}
	}
}

func TestAudioConfigurations(t *testing.T) {
	a, err := audioTrackFor(AudioTrack{Config: []byte{0x11, 0x90, 0x56, 0xe5, 0x00}})
	if err != nil || a.SampleRate != 48000 || math.Abs(a.FrameMs-21.3333) > 0.001 || !bytes.Equal(a.Silent, silentAACStereo) {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := audioTrackFor(AudioTrack{Config: []byte{0x12, 0x10}}); err != nil { // 44.1 kHz stereo
		t.Fatal(err)
	}
	for name, cfg := range map[string][]byte{"empty": nil, "HE-AAC": {0x2b, 0x92}, "5.1": {0x11, 0xb0}} {
		if _, err := audioTrackFor(AudioTrack{Config: cfg}); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestQualityIsLoweredToFitTheSizeBudget(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	data := testPNG(2560, 1440)
	loose, err := GenerateImage(context.Background(), ref, data, Options{Seconds: 2})
	if err != nil {
		t.Fatal(err)
	}
	budget := loose.Info.IDRBytes / 3
	tight, err := GenerateImage(context.Background(), ref, data, Options{Seconds: 2, MaxIDRBytes: budget})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("budget %d B: crf %d -> %d, picture %d B -> %d B", budget, loose.Info.CRF, tight.Info.CRF, loose.Info.IDRBytes, tight.Info.IDRBytes)
	if tight.Info.CRF <= loose.Info.CRF || tight.Info.IDRBytes > budget {
		t.Fatalf("the quality was not lowered to fit: %+v vs %+v", tight.Info, loose.Info)
	}
	if !tight.Info.Verified {
		t.Fatal("not verified")
	}
}

func TestMissingFFmpegIsReportedCleanly(t *testing.T) {
	bogus := "/definitely/not/here/ffmpeg"
	if err := Available(bogus); !errors.Is(err, ErrFFmpeg) {
		t.Fatalf("Available: %v", err)
	}
	ref := realRef(t)
	res, err := GenerateBlack(context.Background(), ref, Options{FFmpeg: bogus})
	if res != nil || !errors.Is(err, ErrFFmpeg) {
		t.Fatalf("GenerateBlack with no FFmpeg: %v", err)
	}
	if strings.Contains(err.Error(), "definitely") {
		t.Fatal("the error leaks the path")
	}
}
