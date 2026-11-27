package fallbackgen

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Limits for uploaded videos. They are the one place the numbers live: the HTTP
// layer, the dashboard text and the tests all use these.
const (
	// MaxVideoBytes is the largest file accepted.
	MaxVideoBytes = 100 << 20
	// MaxVideoSeconds is the longest video accepted. A longer video is refused,
	// never cut short quietly.
	MaxVideoSeconds = 60
	// MaxVideoWidth and MaxVideoHeight bound the source picture (4K).
	MaxVideoWidth  = 4096
	MaxVideoHeight = 2304
	// MaxVideoFPS bounds the source frame rate.
	MaxVideoFPS = 120
	// VideoTimeout bounds the whole preparation: reading, encoding, the decode
	// check. A 60 second 1440p60 video is 3600 pictures, which a server with two shared
	// cores encodes at well under 10 a second, so it needs the better part of ten minutes.
	VideoTimeout = 20 * time.Minute
	// maxClipBytes bounds the prepared clip (the encoder's peak rate is capped,
	// so a minute of video stays far below this).
	maxVideoClipBytes = 200 << 20
	// maxVideoEncoderOutput bounds what is read back from the encoder.
	maxVideoEncoderOutput = 160 << 20
)

// ErrVideo: the uploaded video was rejected. The messages of errors wrapping it
// are written for the person who uploaded the file.
var ErrVideo = errors.New("fallbackgen: video rejected")

// videoError is an error for the uploader: its text is shown as is.
type videoError struct{ msg string }

func (e *videoError) Error() string        { return e.msg }
func (e *videoError) Is(target error) bool { return target == ErrVideo }

func videoRejected(format string, a ...any) error { return &videoError{msg: fmt.Sprintf(format, a...)} }

var errShortSlice = errors.New("fallbackgen: the encoder's slice header is cut short")

// VideoInfo is what is learned about an uploaded video without decoding it.
type VideoInfo struct {
	Seconds       float64
	Width, Height int
	FPS           float64
	Codec         string
	// Matrix is the colour matrix the file says it uses for FFmpeg's scaler
	// (bt709, bt601, smpte170m, smpte240m or bt2020); empty when it says nothing.
	Matrix string
	// FullRange is true for full-range (JPEG-style) video; most video is limited range.
	FullRange bool
	// HasAudio is true when the file has a sound track (its first one is used).
	HasAudio bool
}

// Containers and codecs that are accepted. The demuxer list is also handed to
// FFmpeg, which then refuses any other format even if the file claims to be one
// (playlists, concat scripts and the like are never read).
const videoDemuxers = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi"

var videoCodecs = map[string]bool{
	"h264": true, "hevc": true, "vp8": true, "vp9": true, "av1": true,
	"mpeg4": true, "mpeg2video": true, "prores": true,
}

// sniffVideo says whether data starts like a supported container: MP4/MOV,
// Matroska/WebM or AVI.
func sniffVideo(b []byte) bool {
	if len(b) < 12 {
		return false
	}
	if string(b[:4]) == "\x1a\x45\xdf\xa3" { // EBML: Matroska, WebM
		return true
	}
	if string(b[:4]) == "RIFF" && string(b[8:12]) == "AVI " {
		return true
	}
	switch string(b[4:8]) { // an MP4/MOV starts with a box
	case "ftyp", "moov", "mdat", "free", "skip", "wide", "pnot":
		return true
	}
	return false
}

var (
	reDuration = regexp.MustCompile(`Duration: (\d+):(\d\d):(\d\d(?:\.\d+)?)`)
	reVideo    = regexp.MustCompile(`Stream #\d+:\d+[^\n]*?: Video: (\w+)[^\n]*`)
	reAudio    = regexp.MustCompile(`Stream #\d+:\d+[^\n]*?: Audio: `)
	reSize     = regexp.MustCompile(`, (\d{2,5})x(\d{2,5})`)
	reFPS      = regexp.MustCompile(`(\d+(?:\.\d+)?) fps`)
	reTBR      = regexp.MustCompile(`(\d+(?:\.\d+)?) tbr`)
	reTime     = regexp.MustCompile(`time=(\d+):(\d\d):(\d\d(?:\.\d+)?)`)
	rePixFmt   = regexp.MustCompile(`, (yuvj?\w*|gbr\w*|rgb\w*|pal8|gray\w*)(?:\(([^)]*)\))?`)
)

// colorOf reads the range and colour matrix FFmpeg prints with the pixel format,
// like yuv420p(tv, bt709/bt709/bt709, progressive).
func colorOf(line string) (matrix string, full bool) {
	m := rePixFmt.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	full = strings.HasPrefix(m[1], "yuvj")
	for _, tok := range strings.Split(m[2], ",") {
		tok = strings.TrimSpace(tok)
		switch tok {
		case "tv":
			full = false
		case "pc":
			full = true
		}
		name, _, _ := strings.Cut(tok, "/")
		switch name {
		case "bt709":
			matrix = "bt709"
		case "bt470bg":
			matrix = "bt601"
		case "smpte170m", "smpte240m":
			matrix = name
		case "bt2020nc", "bt2020c":
			matrix = "bt2020"
		}
	}
	return matrix, full
}

func clockSeconds(h, m, s string) float64 {
	hh, _ := strconv.Atoi(h)
	mm, _ := strconv.Atoi(m)
	ss, _ := strconv.ParseFloat(s, 64)
	return float64(hh*3600+mm*60) + ss
}

// parseProbe reads what `ffmpeg -i file` prints about a file.
func parseProbe(text string) (*VideoInfo, bool, error) {
	info := &VideoInfo{HasAudio: reAudio.MatchString(text)}
	durationKnown := false
	if m := reDuration.FindStringSubmatch(text); m != nil {
		info.Seconds = clockSeconds(m[1], m[2], m[3])
		durationKnown = true
	}
	found := false
	for _, line := range reVideo.FindAllString(text, -1) {
		if strings.Contains(line, "attached pic") {
			continue
		}
		m := reVideo.FindStringSubmatch(line)
		info.Codec = m[1]
		sz := reSize.FindStringSubmatch(line)
		if sz == nil {
			continue
		}
		info.Width, _ = strconv.Atoi(sz[1])
		info.Height, _ = strconv.Atoi(sz[2])
		info.Matrix, info.FullRange = colorOf(line)
		if f := reFPS.FindStringSubmatch(line); f != nil {
			info.FPS, _ = strconv.ParseFloat(f[1], 64)
		} else if f := reTBR.FindStringSubmatch(line); f != nil {
			info.FPS, _ = strconv.ParseFloat(f[1], 64)
		}
		found = true
		break
	}
	if !found {
		return nil, false, videoRejected("No video found in the file")
	}
	return info, durationKnown, nil
}

// checkVideoInfo applies the limits to what was learned.
func checkVideoInfo(info *VideoInfo) error {
	switch {
	case !videoCodecs[info.Codec]:
		return videoRejected("This video format is not supported, use H.264, HEVC, VP9, AV1 or similar in an MP4, MOV, WebM, MKV or AVI file")
	case info.Width < 16 || info.Height < 16:
		return videoRejected("The video picture is too small")
	case info.Width > MaxVideoWidth || info.Height > MaxVideoHeight:
		return videoRejected("The video picture is larger than %d x %d", MaxVideoWidth, MaxVideoHeight)
	case info.FPS > MaxVideoFPS:
		return videoRejected("The video runs at more than %d frames per second", MaxVideoFPS)
	case info.Seconds <= 0:
		return videoRejected("The video has no length")
	case info.Seconds > MaxVideoSeconds+0.5:
		return videoRejected("The video is longer than %d seconds", MaxVideoSeconds)
	}
	return nil
}

// withVideoFile writes the upload to a private temporary file for FFmpeg (a
// container such as MP4 may need to be read non-sequentially) and removes it
// afterwards. tempDir is where (default: the system's temporary directory; the
// relay passes a directory on its data volume, because a container's /tmp is
// small and in memory).
func withVideoFile(tempDir string, data []byte, fn func(path string) error) error {
	if tempDir != "" {
		if err := os.MkdirAll(tempDir, 0o700); err != nil {
			return errors.New("fallbackgen: cannot make a temporary file")
		}
		sweepTemp(tempDir)
	}
	dir, err := os.MkdirTemp(tempDir, "lsr-video-")
	if err != nil {
		return errors.New("fallbackgen: cannot make a temporary file")
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "upload.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return errors.New("fallbackgen: cannot make a temporary file")
	}
	return fn(path)
}

// sweepTemp removes what an earlier run left behind (it was stopped while a video
// was being looked at): temporary directories of ours that are old.
func sweepTemp(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "lsr-video-") {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 2*time.Hour {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

// readerArgs are the FFmpeg input options for an untrusted upload: only the
// local file protocol, only the listed container formats.
func readerArgs(path string) []string {
	return []string{"-protocol_whitelist", "file", "-format_whitelist", videoDemuxers, "-i", path}
}

// probeVideo learns the length and size of the file at path.
func probeVideo(ctx context.Context, ffmpeg, path string) (*VideoInfo, error) {
	text, err := runFFmpegText(ctx, ffmpeg, 30*time.Second, readerArgs(path)...)
	if err != nil {
		return nil, err
	}
	info, known, err := parseProbe(text)
	if err != nil {
		return nil, err
	}
	if !known {
		// Some containers do not say how long they are: measure it by reading
		// the file (at most a little over the limit), without keeping anything.
		text, err = runFFmpegText(ctx, ffmpeg, 120*time.Second, append([]string{"-t", strconv.Itoa(MaxVideoSeconds + 2), "-stats"}, append(readerArgs(path), "-map", "0:v:0", "-f", "null", "-")...)...)
		if err != nil {
			return nil, err
		}
		ms := reTime.FindAllStringSubmatch(text, -1)
		if len(ms) == 0 {
			return nil, videoRejected("The video has no length")
		}
		last := ms[len(ms)-1]
		info.Seconds = clockSeconds(last[1], last[2], last[3])
	}
	return info, nil
}

// CheckVideo validates an upload cheaply: size, container, and what FFmpeg says
// about the file (codec, picture size, frame rate, length) without decoding the
// pictures. The returned errors wrap ErrVideo and read as messages for the
// person who chose the file.
func CheckVideo(ffmpeg, tempDir string, data []byte) (*VideoInfo, error) {
	switch {
	case len(data) == 0:
		return nil, videoRejected("The file is empty")
	case len(data) > MaxVideoBytes:
		return nil, videoRejected("The video is larger than %d MB", MaxVideoBytes>>20)
	case !sniffVideo(data):
		return nil, videoRejected("This is not a supported video file, use MP4, MOV, WebM, MKV or AVI")
	}
	path, err := ffmpegPath(ffmpeg)
	if err != nil {
		return nil, err
	}
	var info *VideoInfo
	err = withVideoFile(tempDir, data, func(file string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		var perr error
		info, perr = probeVideo(ctx, path, file)
		return perr
	})
	if err != nil {
		return nil, err
	}
	if err := checkVideoInfo(info); err != nil {
		return nil, err
	}
	return info, nil
}

// ------------------------------------------------------ the picture sets --

// parseEncoderSets reads the SPS and PPS x265 wrote.
func parseEncoderSets(ps [][]byte) (*media.HEVCSPS, *media.HEVCPPS, error) {
	var gs *media.HEVCSPS
	var gp *media.HEVCPPS
	for _, n := range ps {
		var err error
		switch media.HEVCNalType(n) {
		case media.HEVCNalSPS:
			if gs == nil {
				if gs, err = media.ParseHEVCSPS(n); err != nil {
					return nil, nil, fmt.Errorf("%w: the encoder's SPS is unreadable", ErrIncompatible)
				}
			}
		case media.HEVCNalPPS:
			if gp == nil {
				if gp, err = media.ParseHEVCPPS(n); err != nil {
					return nil, nil, fmt.Errorf("%w: the encoder's PPS is unreadable", ErrIncompatible)
				}
			}
		}
	}
	if gs == nil || gp == nil {
		return nil, nil, fmt.Errorf("%w: the encoder wrote no parameter sets", ErrIncompatible)
	}
	return gs, gp, nil
}

// compatibleInter compares the fields that only matter to inter pictures
// (those compatible leaves out, because a still picture never uses them).
func compatibleInter(ref *media.HEVCSPS, refPPS *media.HEVCPPS, got *media.HEVCSPS, gotPPS *media.HEVCPPS) error {
	var diffs []string
	cmp := func(name string, a, b any) {
		if a != b {
			diffs = append(diffs, fmt.Sprintf("%s (reference %v, encoder %v)", name, a, b))
		}
	}
	cmp("amp_enabled_flag", ref.AMP, got.AMP)
	cmp("max_transform_hierarchy_depth_inter", ref.MaxTHDepthInter, got.MaxTHDepthInter)
	cmp("sps_temporal_mvp_enabled_flag", ref.TemporalMVP, got.TemporalMVP)
	cmp("long_term_ref_pics_present_flag", ref.LongTermRefPics, got.LongTermRefPics)
	cmp("log2_parallel_merge_level", refPPS.Log2ParMrgLevel, gotPPS.Log2ParMrgLevel)
	cmp("weighted_pred_flag", refPPS.WeightedPred, gotPPS.WeightedPred)
	cmp("weighted_bipred_flag", refPPS.WeightedBipred, gotPPS.WeightedBipred)
	if len(diffs) > 0 {
		return fmt.Errorf("%w: %s", ErrIncompatible, strings.Join(diffs, "; "))
	}
	return nil
}

// ------------------------------------------------------------ P slices --

// pSlice holds the choices in an encoder's P slice header that change how the
// slice data is decoded; everything else in the header (which pictures to refer
// to, the picture order count, the parameter set layout) is written again for
// the reference stream's parameter sets.
type pSlice struct {
	tmvp                bool
	saoLuma, saoChroma  bool
	cabacInit           bool
	fiveMinusMerge      uint
	qpDelta             int
	cbOffset, crOffset  int
	deblockOverride     bool
	deblockDisabled     bool // effective (the PPS value unless overridden)
	beta, tc            int
	loopFilterAcross    bool
	hasLoopFilterAcross bool
}

func unexpectedSlice(what string) error {
	return fmt.Errorf("%w: the encoder wrote %s", ErrIncompatible, what)
}

// parsePSlice reads the header of one P slice (a NAL unit with its two-byte
// header) written by x265 under sps and pps, and returns the choices and the
// slice data that follows the header.
func parsePSlice(nal []byte, sps *media.HEVCSPS, pps *media.HEVCPPS) (*pSlice, []byte, error) {
	if len(nal) < 4 {
		return nil, nil, errShortSlice
	}
	rbsp := unescapeRBSP(nal[2:])
	r := &bitReader{b: rbsp}
	h := &pSlice{}
	if r.bit() != 1 {
		return nil, nil, unexpectedSlice("a picture in several slices")
	}
	if int(r.ue()) != pps.ID {
		return nil, nil, unexpectedSlice("a slice for another picture parameter set")
	}
	for i := 0; i < pps.NumExtraSliceBits; i++ {
		r.bit()
	}
	if r.ue() != 1 {
		return nil, nil, unexpectedSlice("a picture that is not a P picture")
	}
	if pps.OutputFlagPresent {
		r.bit()
	}
	r.bits(sps.Log2MaxPOCLsb) // slice_pic_order_cnt_lsb
	if r.bit() != 0 {
		return nil, nil, unexpectedSlice("a reference picture set that refers to the parameter sets")
	}
	if sps.NumShortTermRPS != 0 && r.bit() != 0 {
		return nil, nil, unexpectedSlice("a predicted reference picture set")
	}
	// The reference picture set may keep older pictures around (x265 does), but the
	// picture it predicts from, the first in the list, must be the one just before.
	neg, pos := r.ue(), r.ue()
	if neg < 1 || neg > 16 || pos != 0 {
		return nil, nil, unexpectedSlice("a picture that does not refer to a picture before it")
	}
	for i := uint(0); i < neg; i++ {
		delta, used := r.ue(), r.bit()
		if i == 0 && (delta != 0 || used != 1) {
			return nil, nil, unexpectedSlice("a picture that does not refer to the picture just before it")
		}
	}
	if sps.LongTermRefPics {
		return nil, nil, unexpectedSlice("long-term references")
	}
	if sps.TemporalMVP {
		h.tmvp = r.bit() == 1
	}
	if sps.SAO {
		h.saoLuma = r.bit() == 1
		if sps.ChromaFormatIdc != 0 {
			h.saoChroma = r.bit() == 1
		}
	}
	refs := pps.NumRefIdxL0Default
	if r.bit() == 1 {
		refs = int(r.ue()) + 1
	}
	if refs != 1 {
		return nil, nil, unexpectedSlice("more than one reference picture")
	}
	if pps.CabacInitPresent {
		h.cabacInit = r.bit() == 1
	}
	h.fiveMinusMerge = r.ue()
	h.qpDelta = r.se()
	if pps.SliceChromaQPOffsets {
		h.cbOffset, h.crOffset = r.se(), r.se()
	}
	h.deblockDisabled = pps.DeblockDisabled
	if pps.DeblockOverride && r.bit() == 1 {
		h.deblockOverride = true
		h.deblockDisabled = r.bit() == 1
		if !h.deblockDisabled {
			h.beta, h.tc = r.se(), r.se()
		}
	}
	if pps.LoopFilterAcrossSl && (h.saoLuma || h.saoChroma || !h.deblockDisabled) {
		h.hasLoopFilterAcross = true
		h.loopFilterAcross = r.bit() == 1
	}
	if pps.SliceHeaderExt {
		for n := r.ue(); n > 0 && r.err == nil; n-- {
			r.bits(8)
		}
	}
	// byte_alignment()
	if r.bit() != 1 {
		return nil, nil, unexpectedSlice("an unreadable slice header")
	}
	for r.pos%8 != 0 {
		if r.bit() != 0 {
			return nil, nil, unexpectedSlice("an unreadable slice header")
		}
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	return h, rbsp[r.pos/8:], nil
}

// nal writes the slice as a NAL unit under the reference's parameter sets, as
// the picture whose slice_pic_order_cnt_lsb is pocLSB, referring to the picture
// before it. The slice data is the encoder's, unchanged.
func (h *pSlice) nal(ref *Reference, pocLSB uint32, data []byte) ([]byte, error) {
	sps, pps := ref.SPS, ref.PPS
	if h.cabacInit && !pps.CabacInitPresent {
		return nil, unexpectedSlice("a slice type the reference stream's settings cannot express")
	}
	var w bitWriter
	w.writeBit(true)     // first_slice_segment_in_pic_flag
	w.ue(uint32(pps.ID)) // slice_pic_parameter_set_id
	for i := 0; i < pps.NumExtraSliceBits; i++ {
		w.writeBits(0, 1) // slice_reserved_flag
	}
	w.ue(1) // slice_type = P
	if pps.OutputFlagPresent {
		w.writeBit(true) // pic_output_flag
	}
	w.writeBits(pocLSB&(1<<uint(sps.Log2MaxPOCLsb)-1), sps.Log2MaxPOCLsb)
	w.writeBit(false) // short_term_ref_pic_set_sps_flag = 0: explicit set
	if sps.NumShortTermRPS != 0 {
		w.writeBit(false) // inter_ref_pic_set_prediction_flag
	}
	w.ue(1)          // num_negative_pics
	w.ue(0)          // num_positive_pics
	w.ue(0)          // delta_poc_s0_minus1: one picture back
	w.writeBit(true) // used_by_curr_pic_s0_flag
	if sps.LongTermRefPics {
		if sps.NumLongTermRefSPS > 0 {
			w.ue(0) // num_long_term_sps
		}
		w.ue(0) // num_long_term_pics
	}
	if sps.TemporalMVP {
		w.writeBit(h.tmvp) // slice_temporal_mvp_enabled_flag
	}
	if sps.SAO {
		w.writeBit(h.saoLuma)
		w.writeBit(h.saoChroma)
	}
	w.writeBit(true) // num_ref_idx_active_override_flag
	w.ue(0)          // num_ref_idx_l0_active_minus1: one reference
	if pps.CabacInitPresent {
		w.writeBit(h.cabacInit)
	}
	w.ue(uint32(h.fiveMinusMerge))
	w.se(h.qpDelta)
	if pps.SliceChromaQPOffsets {
		w.se(h.cbOffset)
		w.se(h.crOffset)
	}
	disabled := pps.DeblockDisabled
	if pps.DeblockOverride {
		w.writeBit(h.deblockOverride)
		if h.deblockOverride {
			disabled = h.deblockDisabled
			w.writeBit(disabled)
			if !disabled {
				w.se(h.beta)
				w.se(h.tc)
			}
		}
	}
	if pps.LoopFilterAcrossSl && (h.saoLuma || h.saoChroma || !disabled) {
		w.writeBit(h.loopFilterAcross)
	}
	if pps.SliceHeaderExt {
		w.ue(0) // slice_segment_header_extension_length
	}
	w.byteAlignment()
	rbsp := append(w.out, data...)
	nal := []byte{nalTrailR << 1, nalHeaderB1}
	return append(nal, escapeRBSP(rbsp)...), nil
}

// ------------------------------------------------------------ the video --

// videoFilter scales the source to fit inside the reference's visible picture
// (never cropped or stretched), centres it on black inside the coded picture,
// converts to the stream's colour (BT.709, limited range), 4:2:0 and frame rate,
// and holds the last picture for up to a keyframe interval so the clip is a
// whole number of keyframe intervals.
func videoFilter(cs canvasSpec, fps float64, src *VideoInfo, holdSeconds float64) string {
	// A file that does not name its colour matrix is read the way players read it:
	// HD as BT.709, the rest as BT.601.
	matrix := src.Matrix
	if matrix == "" {
		matrix = "smpte170m"
		if src.Height >= 720 || src.Width >= 1280 {
			matrix = "bt709"
		}
	}
	inRange := "tv"
	if src.FullRange {
		inRange = "pc"
	}
	scale := fmt.Sprintf("scale=w=%d:h=%d:force_original_aspect_ratio=decrease:force_divisible_by=2:flags=bicubic:in_color_matrix=%s:in_range=%s:out_color_matrix=bt709:out_range=tv,format=yuv420p", cs.VisW, cs.VisH, matrix, inRange)
	pad := fmt.Sprintf("pad=w=%d:h=%d:x=trunc((%d+(%d-iw)/2)/2)*2:y=trunc((%d+(%d-ih)/2)/2)*2:color=black", cs.W, cs.H, cs.VisX, cs.VisW, cs.VisY, cs.VisH)
	rate := fmt.Sprintf("fps=fps=%.6f:round=near", fps)
	hold := fmt.Sprintf("tpad=stop_mode=clone:stop_duration=%.3f", holdSeconds)
	chain := []string{rate, scale, pad, hold}
	if src.FPS > 0 && src.FPS <= fps { // fewer pictures to scale when scaling first
		chain = []string{scale, pad, rate, hold}
	}
	return strings.Join(append(chain, "setsar=1"), ",")
}

// GenerateVideo makes a looping clip from an uploaded video (MP4, MOV, WebM,
// MKV or AVI, see the Max... limits). The video is scaled and letterboxed to
// the reference's picture, encoded with x265 (one reference picture, no
// B-frames, a keyframe every GOP) and each P slice header is written again for
// the reference stream's parameter sets, which is what makes the clip carry
// OBS's exact decoder configuration. The sound of the upload is not used: the
// clip carries silence, as the other generated clips do.
//
// Before a clip is returned, FFmpeg decodes the finished access units under the
// reference's parameter sets and every picture must equal the one decoded from
// the encoder's own stream.
func GenerateVideo(ctx context.Context, ref *Reference, data []byte, opt Options) (*Result, error) {
	start := time.Now()
	if err := ref.prepare(); err != nil {
		return nil, err
	}
	ffmpeg, err := ffmpegPath(opt.FFmpeg)
	if err != nil {
		return nil, err
	}
	switch {
	case len(data) == 0:
		return nil, videoRejected("The file is empty")
	case len(data) > MaxVideoBytes:
		return nil, videoRejected("The video is larger than %d MB", MaxVideoBytes>>20)
	case !sniffVideo(data):
		return nil, videoRejected("This is not a supported video file, use MP4, MOV, WebM, MKV or AVI")
	}
	ctx, cancel := context.WithTimeout(ctx, VideoTimeout)
	defer cancel()
	tooLong := func(err error) error {
		if errors.Is(err, ErrFFmpeg) && ctx.Err() != nil {
			return videoRejected("Preparing the video took more than %d minutes, try a shorter or smaller video", int(VideoTimeout/time.Minute))
		}
		return err
	}

	sps, pps := ref.SPS, ref.PPS
	gop := ref.GOPFrames
	gopMs := ref.FrameMs * float64(gop)
	fps := 1000 / ref.FrameMs
	preset := opt.VideoPreset
	if preset == "" {
		preset = "superfast"
	}
	threads := opt.Threads
	if threads <= 0 {
		threads = 2
	}
	kbps := opt.PadKbps
	if kbps <= 0 {
		kbps = 6000
	}
	kbps = min(max(kbps, 1500), 12000)

	var out []byte
	var info *VideoInfo
	var total, nGOPs int
	var audio [][][]byte // the video's sound, per audio track of the reference (nil: silence)
	err = withVideoFile(opt.TempDir, data, func(file string) error {
		var perr error
		if info, perr = probeVideo(ctx, ffmpeg, file); perr != nil {
			return tooLong(perr)
		}
		if perr = checkVideoInfo(info); perr != nil {
			return perr
		}
		// The sound is converted to the stream's own audio format. Refuse a video whose sound
		// cannot be made in that format now, not after minutes of encoding.
		if info.HasAudio {
			for _, a := range ref.Audio {
				if !audioSupported(a) {
					return videoRejected("This stream's audio (%s) cannot be made from a video's sound, so a video with sound cannot be used. Remove the sound from the video and upload it again", audioDescription(a))
				}
			}
		}
		nGOPs = max(1, int(math.Round(info.Seconds*1000/gopMs)))
		total = nGOPs * gop
		base := x265Base(sps, pps)
		if pps.TransformSkip {
			// x265 only writes transform skip with the RD level that can choose it.
			base = append(base, "rd=3", "tskip-fast=1")
		}
		// Rate control. With a peak rate cap (VBV) x265 changes the quantiser inside
		// a picture, which needs cu_qp_delta in the parameter sets; a stream without
		// it gets the average rate only (and no look-ahead quantiser changes).
		rate := []string{"crf=21", fmt.Sprintf("vbv-maxrate=%d", kbps), fmt.Sprintf("vbv-bufsize=%d", 2*kbps)}
		if !pps.CuQPDelta {
			rate = []string{fmt.Sprintf("bitrate=%d", kbps), "cutree=0"}
		}
		params := strings.Join(append(append(base, rate...),
			fmt.Sprintf("keyint=%d", gop), fmt.Sprintf("min-keyint=%d", gop), "ref=1", "weightp=0", "weightb=0",
			"limit-tu=4", "rc-lookahead=10",
			fmt.Sprintf("frame-threads=%d", threads), fmt.Sprintf("pools=%d", threads)), ":")
		if opt.x265Extra != "" {
			params += ":" + opt.x265Extra
		}
		args := append([]string{"-threads", strconv.Itoa(threads)}, readerArgs(file)...)
		args = append(args, "-map", "0:v:0", "-an", "-sn", "-dn",
			"-vf", videoFilter(ref.canvas(), fps, info, gopMs/1000+1),
			"-frames:v", strconv.Itoa(total), "-c:v", "libx265", "-preset", preset, "-x265-params", params,
			"-f", "hevc", "pipe:1")
		out, _, perr = runFFmpeg(ctx, ffmpeg, VideoTimeout, nil, maxVideoEncoderOutput, args...)
		if perr != nil {
			return tooLong(perr)
		}
		// The sound: converted to each audio track of the stream (a video with no sound keeps silence).
		if info.HasAudio {
			durationMs := int64(math.Round(float64(total) * ref.FrameMs))
			audio = make([][][]byte, len(ref.Audio))
			for i, a := range ref.Audio {
				fr, aerr := videoAudio(ctx, ffmpeg, file, a, durationMs, threads)
				if aerr != nil {
					if errors.Is(aerr, ErrFFmpeg) && ctx.Err() != nil {
						return tooLong(aerr)
					}
					return videoRejected("The sound of this video could not be converted to the stream's audio format")
				}
				audio[i] = fr
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Sort the encoder's output into parameter sets and one slice per picture.
	var ps, vcl [][]byte
	for _, n := range annexBSplit(out) {
		switch t := media.HEVCNalType(n); {
		case t >= 32 && t <= 34:
			if len(vcl) == 0 {
				ps = append(ps, n)
			}
		case t < 32:
			vcl = append(vcl, n)
		}
	}
	if len(vcl) != total {
		return nil, fmt.Errorf("%w: the encoder wrote %d pictures instead of %d", ErrFFmpeg, len(vcl), total)
	}
	gs, gp, err := parseEncoderSets(ps)
	if err != nil {
		return nil, err
	}
	if err := checkEncoderSets(sps, pps, ps); err != nil {
		return nil, err
	}
	if err := compatibleInter(sps, pps, gs, gp); err != nil {
		return nil, err
	}

	// One slice NAL per picture under the reference's parameter sets: the
	// encoder's keyframes unchanged (but for the NAL type OBS uses), the P slices
	// with their headers written again.
	nal := make([][]byte, total+1)
	for i, n := range vcl {
		t := media.HEVCNalType(n)
		if i%gop == 0 {
			if t != media.HEVCNalIDRWRADL && t != media.HEVCNalIDRNLP {
				var at []int
				for j, v := range vcl {
					if vt := media.HEVCNalType(v); vt == media.HEVCNalIDRWRADL || vt == media.HEVCNalIDRNLP {
						at = append(at, j)
					}
				}
				return nil, fmt.Errorf("%w: the encoder did not start a keyframe interval with a keyframe (picture %d is NAL type %d, keyframes at %v)", ErrIncompatible, i, t, at)
			}
			k := slices.Clone(n)
			k[0] = byte(ref.IDRType)<<1 | k[0]&1
			nal[i] = k
			continue
		}
		if t != nalTrailR {
			return nil, unexpectedSlice("a picture that is not a reference picture")
		}
		h, sliceData, err := parsePSlice(n, gs, gp)
		if err != nil {
			return nil, err
		}
		if nal[i], err = h.nal(ref, uint32(i%gop), sliceData); err != nil {
			return nil, err
		}
	}
	nal[total] = nal[0] // the closing keyframe: the loop restarts from the first picture

	// Self-check before anything is offered.
	if !opt.SkipVerify {
		if err := verifyVideo(ctx, ffmpeg, ref, out, nal); err != nil {
			return nil, tooLong(err)
		}
	}

	// Padding: the encoder's peak rate is capped at the stream's rate, so what is
	// missing from each keyframe interval to the stream's average is made up with
	// filler data, spread evenly over its pictures.
	padTo := func(int, int) int { return 0 }
	if opt.PadKbps > 0 {
		perFrame := float64(opt.PadKbps) * 1000 / 8 * ref.FrameMs / 1000
		size := make([]int, total+1)
		for i := range size {
			size[i] = len(lengthPrefixed(auNALs(ref, i%gop == 0 || i == total, nal[i]), ref.LengthSize))
		}
		target := make([]int, total+1)
		for g := 0; g < nGOPs; g++ {
			sum := 0
			for i := g * gop; i < (g+1)*gop; i++ {
				sum += size[i]
			}
			add := max(0, int(perFrame*float64(gop))-sum) / gop
			for i := g * gop; i < (g+1)*gop; i++ {
				target[i] = size[i] + add
			}
		}
		target[total] = target[0]
		padTo = func(i, _ int) int { return target[i] }
	}
	flv, videoBytes, err := writeClip(ref, total, func(i int) (bool, [][]byte) {
		key := i%gop == 0 || i == total
		return key, auNALs(ref, key, nal[i])
	}, padTo, audio)
	if err != nil {
		return nil, err
	}
	if len(flv) > maxVideoClipBytes {
		return nil, videoRejected("The prepared clip came out too large, try a shorter or smaller video")
	}
	durationMs := int64(math.Round(float64(total) * ref.FrameMs))
	idrBytes := len(nal[0])
	return &Result{FLV: flv, Info: Info{
		Frames: total, GOPs: nGOPs, DurationMs: durationMs, IDRBytes: idrBytes, CRF: 21,
		AvgKbps:   float64(videoBytes) * 8 / (float64(durationMs) / 1000) / 1000,
		ClipBytes: len(flv), EncodeTime: time.Since(start), Verified: !opt.SkipVerify, VideoSound: slices.ContainsFunc(audio, func(f [][]byte) bool { return f != nil }),
	}}, nil
}

// auNALs is an access unit: the reference's own NAL units around the slice.
func auNALs(ref *Reference, key bool, slice []byte) [][]byte {
	var au [][]byte
	if key {
		au = append(au, ref.IDRPrefix...)
		au = append(au, slice)
		return append(au, ref.IDRSuffix...)
	}
	au = append(au, ref.PPrefix...)
	au = append(au, slice)
	return append(au, ref.PSuffix...)
}

// verifyVideo decodes the encoder's own stream and the finished pictures under
// the reference's parameter sets and requires every picture to be identical.
func verifyVideo(ctx context.Context, ffmpeg string, ref *Reference, encoderStream []byte, nal [][]byte) error {
	nals, err := media.HEVCParameterSets(ref.HVCC)
	if err != nil {
		return err
	}
	var stream [][]byte
	for _, n := range nals {
		if t := media.HEVCNalType(n); t >= 32 && t <= 34 {
			stream = append(stream, n)
		}
	}
	stream = append(stream, nal...)
	// The reference's pictures are cut to its conformance window by the decoder; the
	// encoder wrote the whole coded picture, so that is cut the same way here.
	var crop []string
	if cs := ref.canvas(); cs.VisW != cs.W || cs.VisH != cs.H {
		crop = []string{"-vf", fmt.Sprintf("crop=%d:%d:%d:%d", cs.VisW, cs.VisH, cs.VisX, cs.VisY)}
	}
	want, err := decodeSums(ctx, ffmpeg, encoderStream, crop...)
	if err != nil {
		return err
	}
	got, err := decodeSums(ctx, ffmpeg, annexBJoin(stream...))
	if err != nil {
		return err
	}
	if len(want) != len(nal)-1 || len(got) != len(nal) {
		return fmt.Errorf("%w: decoded %d of %d pictures", ErrIncompatible, len(got), len(nal))
	}
	for i := range want {
		if got[i] != want[i] {
			return fmt.Errorf("%w: picture %d differs from the encoder's", ErrIncompatible, i)
		}
	}
	if got[len(nal)-1] != want[0] {
		return fmt.Errorf("%w: the closing keyframe differs from the first picture", ErrIncompatible)
	}
	return nil
}

// decodeSums returns the checksum of every picture FFmpeg decodes from an
// Annex B HEVC stream; any complaint of the decoder is an error.
func decodeSums(ctx context.Context, ffmpeg string, annexB []byte, filter ...string) ([]string, error) {
	args := append([]string{"-f", "hevc", "-i", "pipe:0"}, filter...)
	out, hadErr, err := runFFmpeg(ctx, ffmpeg, VideoTimeout, annexB, 16<<20, append(args, "-f", "framemd5", "-")...)
	if err != nil {
		return nil, fmt.Errorf("%w: the self-check could not run", ErrFFmpeg)
	}
	if hadErr {
		return nil, fmt.Errorf("%w: FFmpeg reported decoding problems in the prepared video", ErrIncompatible)
	}
	var sums []string
	for _, line := range strings.Split(string(out), "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) < 6 {
			return nil, errors.New("fallbackgen: unreadable self-check output")
		}
		sums = append(sums, strings.TrimSpace(f[5]))
	}
	return sums, nil
}
