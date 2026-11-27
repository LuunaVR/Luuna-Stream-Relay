package fallbackgen

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// x265Params derives x265 settings from the reference stream's own parameter
// sets, so the encoder's decode-relevant parameter set fields come out equal to
// the reference's. (Compatibility is then verified on what x265 actually wrote,
// see compatible.)
func x265Params(sps *media.HEVCSPS, pps *media.HEVCPPS) string {
	p := []string{"keyint=1", "min-keyint=1", "rc-lookahead=0", "frame-threads=1"}
	return strings.Join(append(p, x265Base(sps, pps)...), ":")
}

// x265Base is the part of the parameters that follows the reference stream and
// does not depend on whether a single picture or a video is encoded: coding
// tools, one slice per picture, no B-frames, no scene cuts.
func x265Base(sps *media.HEVCSPS, pps *media.HEVCPPS) []string {
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	ctu := 1 << sps.Log2CtbSize
	p := []string{
		"scenecut=0", "bframes=0", "open-gop=0",
		"wpp=0", "slices=1", "repeat-headers=1", "aud=0", "info=0", "hrd=0",
		"profile=main", "range=limited", "colorprim=bt709", "transfer=bt709", "colormatrix=bt709",
		fmt.Sprintf("ctu=%d", ctu),
		fmt.Sprintf("min-cu-size=%d", 1<<sps.Log2MinCb),
		fmt.Sprintf("max-tu-size=%d", 1<<sps.Log2MaxTb),
		fmt.Sprintf("tu-intra-depth=%d", sps.MaxTHDepthIntra+1),
		fmt.Sprintf("tu-inter-depth=%d", sps.MaxTHDepthInter+1),
		fmt.Sprintf("rect=%d", b(sps.AMP)), fmt.Sprintf("amp=%d", b(sps.AMP)),
		fmt.Sprintf("sao=%d", b(sps.SAO)),
		fmt.Sprintf("strong-intra-smoothing=%d", b(sps.StrongIntraSmooth)),
		fmt.Sprintf("temporal-mvp=%d", b(sps.TemporalMVP)),
		fmt.Sprintf("tskip=%d", b(pps.TransformSkip)),
		fmt.Sprintf("signhide=%d", b(pps.SignDataHiding)),
		fmt.Sprintf("constrained-intra=%d", b(pps.ConstrainedIntra)),
		fmt.Sprintf("cbqpoffset=%d", pps.CbQPOffset),
		fmt.Sprintf("crqpoffset=%d", pps.CrQPOffset),
		"log-level=error",
	}
	// x265 enables cu_qp_delta when adaptive quantisation is on; the quantisation
	// group size sets diff_cu_qp_delta_depth.
	if pps.CuQPDelta {
		qg := ctu >> pps.DiffCuQPDeltaDepth
		if qg < 16 {
			qg = 16
		}
		p = append(p, "aq-mode=2", fmt.Sprintf("qg-size=%d", qg))
	} else {
		p = append(p, "aq-mode=0")
	}
	switch {
	case pps.DeblockDisabled:
		p = append(p, "deblock=0", "no-deblock=1")
	case pps.TcOffsetDiv2 != 0 || pps.BetaOffsetDiv2 != 0:
		// A comma: a colon would end the parameter (the list is colon separated).
		p = append(p, fmt.Sprintf("deblock=%d,%d", pps.TcOffsetDiv2, pps.BetaOffsetDiv2))
	}
	return p
}

// checkSupported rejects reference streams the generator cannot reproduce.
func checkSupported(sps *media.HEVCSPS, pps *media.HEVCPPS) error {
	switch {
	case sps.ChromaFormatIdc != 1 || sps.SeparateColourPlane:
		return fmt.Errorf("%w: only 4:2:0 is supported", ErrUnsupported)
	case sps.BitDepthLuma != 8 || sps.BitDepthChroma != 8:
		return fmt.Errorf("%w: only 8-bit video is supported", ErrUnsupported)
	case sps.ScalingListEnabled || pps.ScalingListData:
		return fmt.Errorf("%w: scaling lists are enabled", ErrUnsupported)
	case sps.PCM:
		return fmt.Errorf("%w: PCM coding is enabled", ErrUnsupported)
	case pps.TransquantBypass || pps.Tiles || pps.EntropyCodingSync || pps.WeightedPred:
		return fmt.Errorf("%w: tiles, WPP, lossless or weighted prediction are enabled", ErrUnsupported)
	case pps.ExtensionPresent:
		return fmt.Errorf("%w: PPS extensions are present", ErrUnsupported)
	}
	return nil
}

// compatible compares the decode-relevant fields of the encoder's parameter
// sets with the reference's and names every difference. Only fields that
// influence how an intra (IDR) picture's slice header and slice data are parsed
// or reconstructed are compared; fields that only matter for inter pictures are
// handled by the P slice writer, which is written against the reference itself.
func compatible(ref *media.HEVCSPS, refPPS *media.HEVCPPS, got *media.HEVCSPS, gotPPS *media.HEVCPPS) error {
	var diffs []string
	cmp := func(name string, a, b any) {
		if a != b {
			diffs = append(diffs, fmt.Sprintf("%s (reference %v, encoder %v)", name, a, b))
		}
	}
	cmp("pps_pic_parameter_set_id", refPPS.ID, gotPPS.ID)
	cmp("chroma_format_idc", ref.ChromaFormatIdc, got.ChromaFormatIdc)
	cmp("pic_width_in_luma_samples", ref.Width, got.Width)
	cmp("pic_height_in_luma_samples", ref.Height, got.Height)
	cmp("bit_depth", ref.BitDepthLuma, got.BitDepthLuma)
	cmp("log2_min_luma_coding_block_size", ref.Log2MinCb, got.Log2MinCb)
	cmp("ctb_log2_size", ref.Log2CtbSize, got.Log2CtbSize)
	cmp("log2_min_luma_transform_block_size", ref.Log2MinTb, got.Log2MinTb)
	cmp("log2_max_luma_transform_block_size", ref.Log2MaxTb, got.Log2MaxTb)
	cmp("max_transform_hierarchy_depth_intra", ref.MaxTHDepthIntra, got.MaxTHDepthIntra)
	cmp("scaling_list_enabled_flag", ref.ScalingListEnabled, got.ScalingListEnabled)
	cmp("sample_adaptive_offset_enabled_flag", ref.SAO, got.SAO)
	cmp("pcm_enabled_flag", ref.PCM, got.PCM)
	cmp("strong_intra_smoothing_enabled_flag", ref.StrongIntraSmooth, got.StrongIntraSmooth)

	cmp("sign_data_hiding_enabled_flag", refPPS.SignDataHiding, gotPPS.SignDataHiding)
	cmp("init_qp", refPPS.InitQP, gotPPS.InitQP)
	cmp("constrained_intra_pred_flag", refPPS.ConstrainedIntra, gotPPS.ConstrainedIntra)
	cmp("transform_skip_enabled_flag", refPPS.TransformSkip, gotPPS.TransformSkip)
	cmp("cu_qp_delta_enabled_flag", refPPS.CuQPDelta, gotPPS.CuQPDelta)
	if refPPS.CuQPDelta && gotPPS.CuQPDelta {
		cmp("diff_cu_qp_delta_depth", refPPS.DiffCuQPDeltaDepth, gotPPS.DiffCuQPDeltaDepth)
	}
	cmp("pps_cb_qp_offset", refPPS.CbQPOffset, gotPPS.CbQPOffset)
	cmp("pps_cr_qp_offset", refPPS.CrQPOffset, gotPPS.CrQPOffset)
	cmp("pps_slice_chroma_qp_offsets_present_flag", refPPS.SliceChromaQPOffsets, gotPPS.SliceChromaQPOffsets)
	cmp("transquant_bypass_enabled_flag", refPPS.TransquantBypass, gotPPS.TransquantBypass)
	cmp("tiles_enabled_flag", refPPS.Tiles, gotPPS.Tiles)
	cmp("entropy_coding_sync_enabled_flag", refPPS.EntropyCodingSync, gotPPS.EntropyCodingSync)
	cmp("pps_loop_filter_across_slices_enabled_flag", refPPS.LoopFilterAcrossSl, gotPPS.LoopFilterAcrossSl)
	cmp("deblocking_filter_override_enabled_flag", refPPS.DeblockOverride, gotPPS.DeblockOverride)
	cmp("pps_deblocking_filter_disabled_flag", refPPS.DeblockDisabled, gotPPS.DeblockDisabled)
	cmp("pps_beta_offset_div2", refPPS.BetaOffsetDiv2, gotPPS.BetaOffsetDiv2)
	cmp("pps_tc_offset_div2", refPPS.TcOffsetDiv2, gotPPS.TcOffsetDiv2)
	cmp("output_flag_present_flag", refPPS.OutputFlagPresent, gotPPS.OutputFlagPresent)
	cmp("num_extra_slice_header_bits", refPPS.NumExtraSliceBits, gotPPS.NumExtraSliceBits)
	cmp("dependent_slice_segments_enabled_flag", refPPS.DependentSlices, gotPPS.DependentSlices)
	cmp("slice_segment_header_extension_present_flag", refPPS.SliceHeaderExt, gotPPS.SliceHeaderExt)
	cmp("pps_scaling_list_data_present_flag", refPPS.ScalingListData, gotPPS.ScalingListData)
	if len(diffs) > 0 {
		return fmt.Errorf("%w: %s", ErrIncompatible, strings.Join(diffs, "; "))
	}
	return nil
}

// encodeIDR encodes one 8-bit 4:2:0 frame as an IDR with x265 through FFmpeg.
// The raw frame is fed on stdin (never an untrusted container) and the Annex B
// result is read from stdout.
func encodeIDR(ctx context.Context, ffmpeg string, timeout time.Duration, yuv []byte, w, h int, params string, crf int) (vcl, ps [][]byte, err error) {
	args := []string{
		"-f", "rawvideo", "-pix_fmt", "yuv420p", "-video_size", fmt.Sprintf("%dx%d", w, h), "-framerate", "60", "-i", "pipe:0",
		"-frames:v", "1", "-an", "-sn", "-c:v", "libx265", "-preset", "slow",
		"-x265-params", fmt.Sprintf("%s:crf=%d", params, crf),
		"-f", "hevc", "pipe:1",
	}
	out, _, err := runFFmpeg(ctx, ffmpeg, timeout, yuv, 64<<20, args...)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range annexBSplit(out) {
		switch t := media.HEVCNalType(n); {
		case t >= 32 && t <= 34:
			ps = append(ps, n)
		case t == media.HEVCNalIDRWRADL || t == media.HEVCNalIDRNLP:
			vcl = append(vcl, n)
		case t < 32:
			return nil, nil, fmt.Errorf("%w: the encoder produced a non-IDR picture", ErrIncompatible)
		}
	}
	if len(vcl) == 0 {
		return nil, nil, fmt.Errorf("%w: the encoder produced no picture", ErrFFmpeg)
	}
	return vcl, ps, nil
}
