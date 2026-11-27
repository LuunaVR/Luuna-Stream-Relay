package fallbackgen

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Options tune generation. The zero value is usable.
type Options struct {
	// Seconds is the clip length (default 8). It is rounded to whole keyframe
	// intervals, at least one.
	Seconds float64
	// MaxIDRBytes bounds the size of the one real picture per keyframe
	// interval (default 250 KiB); the quality is lowered until it fits.
	MaxIDRBytes int
	// PadKbps, when > 0, pads every access unit with filler data (NAL type 38)
	// up to this average bitrate. Zero leaves the clip as small as it is.
	PadKbps int
	// FFmpeg is the path of the ffmpeg binary (default: LSR_FFMPEG or PATH).
	FFmpeg string
	// Timeout bounds each FFmpeg run (default 30 s).
	Timeout time.Duration
	// SkipVerify turns off the decode self-check (not recommended).
	SkipVerify bool
	// VideoPreset is the x265 preset used for uploaded videos (default
	// superfast: a minute of 1440p60 has to be ready within VideoTimeout).
	VideoPreset string
	// Threads is how many threads the video encoder and decoder may use
	// (default 2), so preparing a video leaves the relay its CPU.
	Threads int
	// TempDir is where an uploaded video is written for FFmpeg to read (default:
	// the system's temporary directory).
	TempDir string

	// x265Extra is appended to the derived x265 parameters (tests only).
	x265Extra string
}

// Info describes a generated clip.
type Info struct {
	Frames     int // video frames in one loop (the closing keyframe is not counted)
	GOPs       int
	DurationMs int64
	IDRBytes   int     // size of the real picture's NAL units
	CRF        int     // quality setting that was used
	AvgKbps    float64 // average video bitrate of the loop
	ClipBytes  int
	EncodeTime time.Duration
	Verified   bool
	VideoSound bool // an uploaded video's own sound is in the clip (otherwise the clip is silent)
}

// Result is a generated clip in FLV form, loadable by relay.LoadClipFLV.
type Result struct {
	FLV  []byte
	Info Info
}

// GenerateBlack makes a clip of a black picture.
func GenerateBlack(ctx context.Context, ref *Reference, opt Options) (*Result, error) {
	return GenerateSolid(ctx, ref, [3]uint8{0, 0, 0}, opt)
}

// GenerateSolid makes a clip of one solid colour (sRGB).
func GenerateSolid(ctx context.Context, ref *Reference, rgb [3]uint8, opt Options) (*Result, error) {
	if err := ref.prepare(); err != nil {
		return nil, err
	}
	cs := ref.canvas()
	c := newRGB(cs.W, cs.H)
	for i := 0; i < len(c.pix); i += 3 {
		c.pix[i], c.pix[i+1], c.pix[i+2] = rgb[0], rgb[1], rgb[2]
	}
	return generate(ctx, ref, c, opt)
}

// GenerateImage makes a clip of a still image (PNG or JPEG), letterboxed on
// black inside the visible picture (never cropped or stretched).
func GenerateImage(ctx context.Context, ref *Reference, data []byte, opt Options) (*Result, error) {
	if err := ref.prepare(); err != nil {
		return nil, err
	}
	img, err := decodeImage(data)
	if err != nil {
		return nil, err
	}
	c := renderContain(toRGB(img), ref.canvas(), [3]uint8{})
	return generate(ctx, ref, c, opt)
}

func generate(ctx context.Context, ref *Reference, canvas *rgbImage, opt Options) (*Result, error) {
	start := time.Now()
	if opt.Seconds <= 0 {
		opt.Seconds = 8
	}
	if opt.MaxIDRBytes <= 0 {
		opt.MaxIDRBytes = 250 << 10
	}
	ffmpeg, err := ffmpegPath(opt.FFmpeg)
	if err != nil {
		return nil, err
	}
	sps, pps := ref.SPS, ref.PPS
	yuv := rgbToYUV420(canvas)
	params := x265Params(sps, pps)
	if opt.x265Extra != "" {
		params += ":" + opt.x265Extra
	}

	// 1. The one real picture: x265 intra, with parameters derived from the
	// reference, checked against what x265 actually wrote.
	var idrNALs [][]byte
	var crf int
	for crf = 18; crf <= 50; crf += 4 {
		vcl, ps, err := encodeIDR(ctx, ffmpeg, opt.Timeout, yuv, sps.Width, sps.Height, params, crf)
		if err != nil {
			return nil, err
		}
		if crf == 18 {
			if err := checkEncoderSets(sps, pps, ps); err != nil {
				return nil, err
			}
		}
		size := 0
		for _, n := range vcl {
			size += len(n)
		}
		idrNALs = vcl
		if size <= opt.MaxIDRBytes {
			break
		}
	}
	idrBytes := 0
	for _, n := range idrNALs {
		// Match the stream's own IDR type; the slice data is identical.
		n[0] = byte(ref.IDRType)<<1 | n[0]&1
		idrBytes += len(n)
	}

	// 2. The repeat-previous-picture P slices, written against the reference's
	// own parameter sets.
	skip, err := newSkipPicture(sps, pps)
	if err != nil {
		return nil, err
	}

	// 3. Assemble the clip: sequence headers, then video and silent audio.
	gop := ref.GOPFrames
	gopMs := ref.FrameMs * float64(gop)
	nGOPs := int(math.Round(opt.Seconds * 1000 / gopMs))
	if nGOPs < 1 {
		nGOPs = 1
	}
	total := nGOPs * gop // frames in one loop; one more IDR closes the clip
	dts := func(i int) int64 { return int64(math.Round(float64(i) * ref.FrameMs)) }
	durationMs := dts(total)

	padTarget := 0
	if opt.PadKbps > 0 {
		padTarget = int(float64(opt.PadKbps) * 1000 / 8 * ref.FrameMs / 1000)
	}
	flv, videoBytes, err := writeClip(ref, total, func(i int) (bool, [][]byte) {
		var au [][]byte
		if i%gop == 0 {
			au = append(au, ref.IDRPrefix...)
			au = append(au, idrNALs...)
			au = append(au, ref.IDRSuffix...)
			return true, au
		}
		au = append(au, ref.PPrefix...)
		au = append(au, skip.NAL(uint32(i%gop)))
		au = append(au, ref.PSuffix...)
		return false, au
	}, func(_, n int) int { return padTarget }, nil)
	if err != nil {
		return nil, err
	}

	res := &Result{FLV: flv, Info: Info{
		Frames: total, GOPs: nGOPs, DurationMs: durationMs, IDRBytes: idrBytes, CRF: crf,
		AvgKbps:   float64(videoBytes) * 8 / (float64(durationMs) / 1000) / 1000,
		ClipBytes: len(flv),
	}}

	// 4. Self-check: decode a stream made of this clip's own pictures under the
	// reference parameter sets and require identical pixels in every frame.
	if !opt.SkipVerify {
		if err := verifyDecode(ctx, ffmpeg, opt.Timeout, ref, idrNALs, skip); err != nil {
			return nil, err
		}
		res.Info.Verified = true
	}
	res.Info.EncodeTime = time.Since(start)
	return res, nil
}

// lengthPrefixed joins NAL units with length prefixes. Extra pre-built
// payloads are appended unchanged.
func lengthPrefixed(nals [][]byte, lengthSize int, tail ...[]byte) []byte {
	var out []byte
	for _, n := range nals {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(n)))
		out = append(out, l[4-lengthSize:]...)
		out = append(out, n...)
	}
	for _, t := range tail {
		out = append(out, t...)
	}
	return out
}

// checkEncoderSets parses the SPS and PPS x265 wrote and compares them with the
// reference's.
func checkEncoderSets(ref *media.HEVCSPS, refPPS *media.HEVCPPS, ps [][]byte) error {
	var gs *media.HEVCSPS
	var gp *media.HEVCPPS
	for _, n := range ps {
		var err error
		switch media.HEVCNalType(n) {
		case media.HEVCNalSPS:
			if gs, err = media.ParseHEVCSPS(n); err != nil {
				return fmt.Errorf("%w: the encoder's SPS is unreadable", ErrIncompatible)
			}
		case media.HEVCNalPPS:
			if gp, err = media.ParseHEVCPPS(n); err != nil {
				return fmt.Errorf("%w: the encoder's PPS is unreadable", ErrIncompatible)
			}
		}
	}
	if gs == nil || gp == nil {
		return fmt.Errorf("%w: the encoder wrote no parameter sets", ErrIncompatible)
	}
	return compatible(ref, refPPS, gs, gp)
}

// verifyDecode builds a bitstream of the clip's own pictures under the
// reference parameter sets (a keyframe, repeat pictures, a second keyframe and
// more repeats, to cover the POC reset) and has FFmpeg decode it: no decoder
// complaints, every frame byte-identical.
func verifyDecode(ctx context.Context, ffmpeg string, timeout time.Duration, ref *Reference, idr [][]byte, skip *skipPicture) error {
	nals, err := media.HEVCParameterSets(ref.HVCC)
	if err != nil {
		return err
	}
	var ps [][]byte
	for _, n := range nals {
		if t := media.HEVCNalType(n); t >= 32 && t <= 34 {
			ps = append(ps, n)
		}
	}
	var stream [][]byte
	stream = append(stream, ps...)
	frames := 0
	n1 := min(ref.GOPFrames-1, 12)
	stream = append(stream, idr...)
	frames++
	for i := 1; i <= n1; i++ {
		stream = append(stream, skip.NAL(uint32(i)))
		frames++
	}
	stream = append(stream, idr...)
	frames++
	for i := 1; i <= 3 && i < ref.GOPFrames; i++ {
		stream = append(stream, skip.NAL(uint32(i)))
		frames++
	}
	out, hadErr, err := runFFmpeg(ctx, ffmpeg, timeout, annexBJoin(stream...), 1<<20,
		"-f", "hevc", "-i", "pipe:0", "-f", "framemd5", "-")
	if err != nil {
		return fmt.Errorf("%w: the self-check could not run", ErrFFmpeg)
	}
	if hadErr {
		return fmt.Errorf("%w: FFmpeg reported decoding problems in the generated pictures", ErrIncompatible)
	}
	var sums []string
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) < 6 {
			return errors.New("fallbackgen: unreadable self-check output")
		}
		sums = append(sums, strings.TrimSpace(f[5]))
	}
	if len(sums) != frames {
		return fmt.Errorf("%w: decoded %d of %d frames", ErrIncompatible, len(sums), frames)
	}
	for i, s := range sums {
		if s != sums[0] {
			return fmt.Errorf("%w: frame %d differs from the keyframe", ErrIncompatible, i)
		}
	}
	return nil
}

// writeClip assembles the clip's FLV: the metadata and sequence headers copied
// from the reference, total video access units plus one closing keyframe (the
// loader ends the loop just before it), and silent audio for every audio track.
// au returns access unit i as NAL units and whether it is a keyframe; padTo
// returns the size an access unit of n bytes is padded to (0 or less than n:
// not padded). It reports the bytes of the loop's video (padding included).
// audio, when not nil, holds the AAC frames to use for each audio track of the reference instead
// of silence (a track with nil frames stays silent).
func writeClip(ref *Reference, total int, au func(i int) (key bool, nals [][]byte), padTo func(i, n int) int, audio [][][]byte) (flv []byte, videoBytes int, err error) {
	dts := func(i int) int64 { return int64(math.Round(float64(i) * ref.FrameMs)) }
	durationMs := dts(total)

	var buf bytes.Buffer
	w, err := media.NewFLVWriter(&buf)
	if err != nil {
		return nil, 0, err
	}
	if len(ref.Metadata) > 0 {
		if err := w.WriteTag(media.Tag{Type: 18, Body: ref.Metadata}); err != nil {
			return nil, 0, err
		}
	}
	for _, h := range ref.Headers {
		if err := w.WriteTag(media.Tag{Type: h.Type, Body: h.Body}); err != nil {
			return nil, 0, err
		}
	}

	type tagAt struct {
		ts   int64
		kind int // video first at equal times
		tag  media.Tag
	}
	var tags []tagAt
	for i := 0; i <= total; i++ {
		key, nals := au(i)
		payload := lengthPrefixed(nals, ref.LengthSize)
		if target := padTo(i, len(payload)); target > len(payload)+ref.LengthSize+3 {
			filler := make([]byte, target-len(payload)-ref.LengthSize)
			filler[0], filler[1] = 38<<1, 1 // filler data NAL header
			for k := 2; k < len(filler)-1; k++ {
				filler[k] = 0xff
			}
			filler[len(filler)-1] = 0x80
			payload = lengthPrefixed([][]byte{filler}, ref.LengthSize, payload)
		}
		body, err := media.BuildVideo(ref.VideoKey.ID, media.FourCCHEVC, media.TypeCodedFrames, key, ref.IDRCTS, payload)
		if err != nil {
			return nil, 0, err
		}
		if i < total {
			videoBytes += len(payload)
		}
		tags = append(tags, tagAt{ts: dts(i), kind: 0, tag: media.Tag{Type: 9, Timestamp: uint32(dts(i)), Body: body}})
	}
	for ai, a := range ref.Audio {
		for k := 0; float64(k)*a.FrameMs < float64(durationMs); k++ {
			ts := int64(math.Round(float64(k) * a.FrameMs))
			frame := a.Silent
			if ai < len(audio) && k < len(audio[ai]) {
				frame = audio[ai][k]
			}
			body, err := media.BuildAudio(a.Key.ID, media.FourCCAAC, media.TypeCodedFrames, frame)
			if err != nil {
				return nil, 0, err
			}
			tags = append(tags, tagAt{ts: ts, kind: 1, tag: media.Tag{Type: 8, Timestamp: uint32(ts), Body: body}})
		}
	}
	slices.SortStableFunc(tags, func(a, b tagAt) int {
		if a.ts != b.ts {
			return int(a.ts - b.ts)
		}
		return a.kind - b.kind
	})
	for _, t := range tags {
		if err := w.WriteTag(t.tag); err != nil {
			return nil, 0, err
		}
	}
	if err := w.Flush(); err != nil {
		return nil, 0, err
	}
	return buf.Bytes(), videoBytes, nil
}
