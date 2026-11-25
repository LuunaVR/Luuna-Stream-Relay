package fallbackgen

import (
	"fmt"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// skipPicture builds "repeat the previous picture" P pictures: one slice whose
// coding units are all cu_skip with the single merge candidate (zero motion
// vector, reference index 0). Deblocking sees identical motion on both sides of
// every edge and no residual, so nothing is filtered; SAO is switched off in the
// slice header. The decoded picture therefore equals the previous one exactly.
//
// Everything is written against the reference stream's own SPS and PPS, so the
// pictures decode correctly under those parameter sets (and only those).
type skipPicture struct {
	sps  *media.HEVCSPS
	pps  *media.HEVCPPS
	data []byte // CABAC slice data, byte aligned, with trailing bits
}

const (
	nalTrailR   = 1
	nalHeaderB1 = 0x01 // nuh_layer_id low bits 0, nuh_temporal_id_plus1 = 1
)

// newSkipPicture validates that the reference parameter sets are within what
// the writer supports and pre-computes the (picture-order independent) slice
// data.
func newSkipPicture(sps *media.HEVCSPS, pps *media.HEVCPPS) (*skipPicture, error) {
	switch {
	case sps.ChromaFormatIdc == 0 || sps.SeparateColourPlane:
		return nil, fmt.Errorf("%w: monochrome or separate colour planes", ErrUnsupported)
	case pps.TransquantBypass:
		return nil, fmt.Errorf("%w: cu_transquant_bypass is enabled", ErrUnsupported)
	case pps.WeightedPred:
		return nil, fmt.Errorf("%w: weighted prediction is enabled", ErrUnsupported)
	case pps.Tiles || pps.EntropyCodingSync:
		return nil, fmt.Errorf("%w: tiles or entropy coding sync are enabled", ErrUnsupported)
	case sps.Log2CtbSize < 4 || sps.Log2CtbSize > 6 || sps.Log2MinCb < 3 || sps.Log2MinCb > sps.Log2CtbSize:
		return nil, fmt.Errorf("%w: unusual coding block sizes", ErrUnsupported)
	case sps.Width%(1<<sps.Log2MinCb) != 0 || sps.Height%(1<<sps.Log2MinCb) != 0:
		return nil, fmt.Errorf("%w: picture size is not a multiple of the minimum coding block", ErrUnsupported)
	}
	sp := &skipPicture{sps: sps, pps: pps}
	sp.data = sp.sliceData()
	return sp, nil
}

// sliceQP is SliceQpY: the slice header below uses slice_qp_delta = 0.
func (sp *skipPicture) sliceQP() int { return sp.pps.InitQP }

// sliceData codes every CTU of the picture as skipped coding units.
func (sp *skipPicture) sliceData() []byte {
	sps := sp.sps
	enc := newCabacEncoder()
	// initType 1: P slice with cabac_init_flag = 0.
	qp := sp.sliceQP()
	var split, skip [3]ctx
	for i, v := range [3]int{107, 139, 126} {
		split[i] = initCtx(v, qp)
	}
	for i, v := range [3]int{197, 185, 201} {
		skip[i] = initCtx(v, qp)
	}

	minCb := 1 << sps.Log2MinCb
	mw, mh := sps.Width/minCb, sps.Height/minCb
	depth := make([]uint8, mw*mh)
	skipped := make([]bool, mw*mh)
	ctb := 1 << sps.Log2CtbSize

	var quadtree func(x0, y0, log2 int, d int)
	quadtree = func(x0, y0, log2 int, d int) {
		size := 1 << log2
		isSplit := false
		if x0+size <= sps.Width && y0+size <= sps.Height && log2 > sps.Log2MinCb {
			// split_cu_flag, coded as 0.
			inc := 0
			if x0 > 0 && int(depth[(y0/minCb)*mw+(x0-1)/minCb]) > d {
				inc++
			}
			if y0 > 0 && int(depth[((y0-1)/minCb)*mw+x0/minCb]) > d {
				inc++
			}
			enc.encodeBin(&split[inc], 0)
		} else if log2 > sps.Log2MinCb {
			isSplit = true // inferred at the picture boundary
		}
		if isSplit {
			half := size / 2
			for _, o := range [4][2]int{{0, 0}, {half, 0}, {0, half}, {half, half}} {
				x1, y1 := x0+o[0], y0+o[1]
				if x1 < sps.Width && y1 < sps.Height {
					quadtree(x1, y1, log2-1, d+1)
				}
			}
			return
		}
		// coding_unit: cu_skip_flag = 1. MaxNumMergeCand is 1, so merge_idx is
		// not coded.
		inc := 0
		if x0 > 0 && skipped[(y0/minCb)*mw+(x0-1)/minCb] {
			inc++
		}
		if y0 > 0 && skipped[((y0-1)/minCb)*mw+x0/minCb] {
			inc++
		}
		enc.encodeBin(&skip[inc], 1)
		for y := y0 / minCb; y < (y0+size)/minCb && y < mh; y++ {
			for x := x0 / minCb; x < (x0+size)/minCb && x < mw; x++ {
				depth[y*mw+x] = uint8(d)
				skipped[y*mw+x] = true
			}
		}
	}

	nx := (sps.Width + ctb - 1) / ctb
	ny := (sps.Height + ctb - 1) / ctb
	total := nx * ny
	for i := 0; i < total; i++ {
		quadtree((i%nx)*ctb, (i/nx)*ctb, sps.Log2CtbSize, 0)
		last := uint8(0)
		if i == total-1 {
			last = 1
		}
		enc.encodeTerminate(last) // end_of_slice_segment_flag
	}
	return enc.finish()
}

// NAL returns the escaped NAL unit (without start code or length) of the
// picture whose slice_pic_order_cnt_lsb is pocLSB.
func (sp *skipPicture) NAL(pocLSB uint32) []byte {
	sps, pps := sp.sps, sp.pps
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
	// st_ref_pic_set(num_short_term_ref_pic_sets): the previous picture only.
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
		w.writeBit(false) // slice_temporal_mvp_enabled_flag
	}
	if sps.SAO {
		w.writeBit(false) // slice_sao_luma_flag
		w.writeBit(false) // slice_sao_chroma_flag
	}
	w.writeBit(true) // num_ref_idx_active_override_flag
	w.ue(0)          // num_ref_idx_l0_active_minus1: one reference
	if pps.CabacInitPresent {
		w.writeBit(false) // cabac_init_flag
	}
	w.ue(4) // five_minus_max_num_merge_cand: MaxNumMergeCand = 1
	w.se(0) // slice_qp_delta
	if pps.SliceChromaQPOffsets {
		w.se(0)
		w.se(0)
	}
	if pps.DeblockOverride {
		w.writeBit(false) // deblocking_filter_override_flag
	}
	if pps.LoopFilterAcrossSl && !pps.DeblockDisabled { // SAO is off in this slice
		w.writeBit(true) // slice_loop_filter_across_slices_enabled_flag
	}
	if pps.SliceHeaderExt {
		w.ue(0) // slice_segment_header_extension_length
	}
	w.byteAlignment()

	rbsp := append(w.out, sp.data...)
	nal := []byte{nalTrailR << 1, nalHeaderB1}
	return append(nal, escapeRBSP(rbsp)...)
}
