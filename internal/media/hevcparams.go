package media

import (
	"errors"
	"fmt"
)

// HEVCSPS holds the sequence parameter set fields that decide how slice data
// is parsed and decoded (the SPS syntax of ITU-T H.265). VUI is not parsed: it does not
// influence decoding of coded pictures.
type HEVCSPS struct {
	ProfileIdc, LevelIdc int

	ChromaFormatIdc     int
	SeparateColourPlane bool
	Width, Height       int // coded size in luma samples
	// ConfWin is the conformance (cropping) window in chroma units:
	// left, right, top, bottom.
	ConfWin [4]int

	BitDepthLuma, BitDepthChroma int
	Log2MaxPOCLsb                int
	MaxDecPicBuffering           int // sps_max_dec_pic_buffering_minus1 + 1 (highest sub-layer)
	MaxNumReorder                int

	Log2MinCb, Log2CtbSize int
	Log2MinTb, Log2MaxTb   int
	MaxTHDepthInter        int
	MaxTHDepthIntra        int

	ScalingListEnabled bool
	AMP, SAO, PCM      bool

	NumShortTermRPS   int
	numDeltaPocs      []int // per short-term RPS in the SPS
	LongTermRefPics   bool
	NumLongTermRefSPS int
	TemporalMVP       bool
	StrongIntraSmooth bool
	ExtensionsPresent bool // sps_range_extension etc. follow the VUI; not parsed
	VUIPresent        bool
}

// CropWidth and CropHeight give the displayed size after the conformance window.
func (s *HEVCSPS) CropWidth() int {
	sub := 1
	if s.ChromaFormatIdc == 1 || s.ChromaFormatIdc == 2 {
		sub = 2
	}
	return s.Width - sub*(s.ConfWin[0]+s.ConfWin[1])
}

func (s *HEVCSPS) CropHeight() int {
	sub := 1
	if s.ChromaFormatIdc == 1 {
		sub = 2
	}
	return s.Height - sub*(s.ConfWin[2]+s.ConfWin[3])
}

// se reads a signed Exp-Golomb code.
func (r *bitReader) se() int {
	v := r.ue()
	if v&1 == 1 {
		return int((v + 1) / 2)
	}
	return -int(v / 2)
}

// ParseHEVCSPS parses an SPS NAL unit (with its two-byte NAL header).
func ParseHEVCSPS(nal []byte) (*HEVCSPS, error) {
	if len(nal) < 4 || HEVCNalType(nal) != HEVCNalSPS {
		return nil, errors.New("media: not an SPS NAL unit")
	}
	r := &bitReader{b: unescapeRBSP(nal[2:])}
	s := &HEVCSPS{}
	r.skip(4) // sps_video_parameter_set_id
	maxSub := int(r.bits(3))
	r.skip(1) // temporal id nesting
	// profile_tier_level(1, maxSub)
	r.skip(3) // profile space, tier
	s.ProfileIdc = int(r.bits(5))
	r.skip(32 + 4 + 43 + 1)
	s.LevelIdc = int(r.bits(8))
	subProfile := make([]bool, maxSub)
	subLevel := make([]bool, maxSub)
	for i := 0; i < maxSub; i++ {
		subProfile[i] = r.bit() == 1
		subLevel[i] = r.bit() == 1
	}
	if maxSub > 0 {
		for i := maxSub; i < 8; i++ {
			r.skip(2)
		}
	}
	for i := 0; i < maxSub; i++ {
		if subProfile[i] {
			r.skip(88)
		}
		if subLevel[i] {
			r.skip(8)
		}
	}
	r.ue() // sps_seq_parameter_set_id
	s.ChromaFormatIdc = int(r.ue())
	if s.ChromaFormatIdc == 3 {
		s.SeparateColourPlane = r.bit() == 1
	}
	s.Width, s.Height = int(r.ue()), int(r.ue())
	if r.bit() == 1 {
		for i := range s.ConfWin {
			s.ConfWin[i] = int(r.ue())
		}
	}
	s.BitDepthLuma = int(r.ue()) + 8
	s.BitDepthChroma = int(r.ue()) + 8
	s.Log2MaxPOCLsb = int(r.ue()) + 4
	subOrdering := r.bit() == 1
	first := maxSub
	if subOrdering {
		first = 0
	}
	for i := first; i <= maxSub; i++ {
		s.MaxDecPicBuffering = int(r.ue()) + 1
		s.MaxNumReorder = int(r.ue())
		r.ue() // max latency increase plus 1
	}
	s.Log2MinCb = int(r.ue()) + 3
	s.Log2CtbSize = s.Log2MinCb + int(r.ue())
	s.Log2MinTb = int(r.ue()) + 2
	s.Log2MaxTb = s.Log2MinTb + int(r.ue())
	s.MaxTHDepthInter = int(r.ue())
	s.MaxTHDepthIntra = int(r.ue())
	s.ScalingListEnabled = r.bit() == 1
	if s.ScalingListEnabled {
		if r.bit() == 1 { // sps_scaling_list_data_present_flag
			parseScalingListData(r)
		}
	}
	s.AMP = r.bit() == 1
	s.SAO = r.bit() == 1
	s.PCM = r.bit() == 1
	if s.PCM {
		r.skip(4 + 4)
		r.ue()
		r.ue()
		r.skip(1)
	}
	s.NumShortTermRPS = int(r.ue())
	if s.NumShortTermRPS > 64 {
		return nil, errors.New("media: too many short-term reference picture sets")
	}
	for i := 0; i < s.NumShortTermRPS; i++ {
		n, err := parseSTRefPicSet(r, i, s.NumShortTermRPS, s.numDeltaPocs, false)
		if err != nil {
			return nil, err
		}
		s.numDeltaPocs = append(s.numDeltaPocs, n)
	}
	s.LongTermRefPics = r.bit() == 1
	if s.LongTermRefPics {
		s.NumLongTermRefSPS = int(r.ue())
		if s.NumLongTermRefSPS > 32 {
			return nil, errors.New("media: too many long-term reference pictures")
		}
		for i := 0; i < s.NumLongTermRefSPS; i++ {
			r.skip(s.Log2MaxPOCLsb + 1)
		}
	}
	s.TemporalMVP = r.bit() == 1
	s.StrongIntraSmooth = r.bit() == 1
	s.VUIPresent = r.bit() == 1
	if r.err != nil {
		return nil, r.err
	}
	if s.Width <= 0 || s.Height <= 0 || s.Width > 16384 || s.Height > 16384 {
		return nil, errors.New("media: implausible picture size in SPS")
	}
	if s.Log2CtbSize < 4 || s.Log2CtbSize > 6 {
		return nil, fmt.Errorf("media: unsupported CTB size 2^%d", s.Log2CtbSize)
	}
	return s, nil
}

func parseScalingListData(r *bitReader) {
	for sizeID := 0; sizeID < 4; sizeID++ {
		step := 1
		if sizeID == 3 {
			step = 3
		}
		for matrixID := 0; matrixID < 6; matrixID += step {
			if r.bit() == 0 {
				r.ue() // scaling_list_pred_matrix_id_delta
				continue
			}
			coefNum := 64
			if c := 1 << (4 + (sizeID << 1)); c < coefNum {
				coefNum = c
			}
			if sizeID > 1 {
				r.se()
			}
			for i := 0; i < coefNum; i++ {
				r.se()
				if r.err != nil {
					return
				}
			}
		}
	}
}

// parseSTRefPicSet parses st_ref_pic_set(idx) and returns NumDeltaPocs.
func parseSTRefPicSet(r *bitReader, idx, numSets int, numDelta []int, inSlice bool) (int, error) {
	inter := false
	if idx != 0 {
		inter = r.bit() == 1
	}
	if inter {
		deltaIdx := 1
		if inSlice {
			deltaIdx = int(r.ue()) + 1
		}
		ref := idx - deltaIdx
		if ref < 0 || ref >= len(numDelta) {
			return 0, errors.New("media: bad reference RPS index")
		}
		r.skip(1) // delta_rps_sign
		r.ue()    // abs_delta_rps_minus1
		n := 0
		for j := 0; j <= numDelta[ref]; j++ {
			used := r.bit() == 1
			use := true
			if !used {
				use = r.bit() == 1
			}
			if used || use {
				n++
			}
			if r.err != nil {
				return 0, r.err
			}
		}
		return n, r.err
	}
	neg, pos := int(r.ue()), int(r.ue())
	if neg > 16 || pos > 16 {
		return 0, errors.New("media: too many pictures in a reference picture set")
	}
	for i := 0; i < neg+pos; i++ {
		r.ue()
		r.skip(1)
	}
	return neg + pos, r.err
}

// HEVCPPS holds the picture parameter set fields relevant to slice parsing and
// reconstruction (the PPS syntax of ITU-T H.265).
type HEVCPPS struct {
	ID                   int
	SPSID                int
	DependentSlices      bool
	OutputFlagPresent    bool
	NumExtraSliceBits    int
	SignDataHiding       bool
	CabacInitPresent     bool
	NumRefIdxL0Default   int
	NumRefIdxL1Default   int
	InitQP               int // 26 + init_qp_minus26
	ConstrainedIntra     bool
	TransformSkip        bool
	CuQPDelta            bool
	DiffCuQPDeltaDepth   int
	CbQPOffset           int
	CrQPOffset           int
	SliceChromaQPOffsets bool
	WeightedPred         bool
	WeightedBipred       bool
	TransquantBypass     bool
	Tiles                bool
	EntropyCodingSync    bool
	LoopFilterAcrossSl   bool
	DeblockControl       bool
	DeblockOverride      bool
	DeblockDisabled      bool // effective: false when no control syntax is present
	BetaOffsetDiv2       int  // effective
	TcOffsetDiv2         int  // effective
	ScalingListData      bool
	ListsModification    bool
	Log2ParMrgLevel      int
	SliceHeaderExt       bool
	ExtensionPresent     bool
}

// ParseHEVCPPS parses a PPS NAL unit (with its two-byte NAL header).
func ParseHEVCPPS(nal []byte) (*HEVCPPS, error) {
	if len(nal) < 4 || HEVCNalType(nal) != HEVCNalPPS {
		return nil, errors.New("media: not a PPS NAL unit")
	}
	r := &bitReader{b: unescapeRBSP(nal[2:])}
	p := &HEVCPPS{}
	p.ID = int(r.ue())
	p.SPSID = int(r.ue())
	p.DependentSlices = r.bit() == 1
	p.OutputFlagPresent = r.bit() == 1
	p.NumExtraSliceBits = int(r.bits(3))
	p.SignDataHiding = r.bit() == 1
	p.CabacInitPresent = r.bit() == 1
	p.NumRefIdxL0Default = int(r.ue()) + 1
	p.NumRefIdxL1Default = int(r.ue()) + 1
	p.InitQP = 26 + r.se()
	p.ConstrainedIntra = r.bit() == 1
	p.TransformSkip = r.bit() == 1
	p.CuQPDelta = r.bit() == 1
	if p.CuQPDelta {
		p.DiffCuQPDeltaDepth = int(r.ue())
	}
	p.CbQPOffset = r.se()
	p.CrQPOffset = r.se()
	p.SliceChromaQPOffsets = r.bit() == 1
	p.WeightedPred = r.bit() == 1
	p.WeightedBipred = r.bit() == 1
	p.TransquantBypass = r.bit() == 1
	p.Tiles = r.bit() == 1
	p.EntropyCodingSync = r.bit() == 1
	if p.Tiles {
		cols, rows := int(r.ue()), int(r.ue())
		if cols > 20 || rows > 22 {
			return nil, errors.New("media: too many tiles")
		}
		if r.bit() == 0 { // not uniform spacing
			for i := 0; i < cols+rows; i++ {
				r.ue()
			}
		}
		r.skip(1) // loop_filter_across_tiles_enabled_flag
	}
	p.LoopFilterAcrossSl = r.bit() == 1
	p.DeblockControl = r.bit() == 1
	if p.DeblockControl {
		p.DeblockOverride = r.bit() == 1
		p.DeblockDisabled = r.bit() == 1
		if !p.DeblockDisabled {
			p.BetaOffsetDiv2 = r.se()
			p.TcOffsetDiv2 = r.se()
		}
	}
	p.ScalingListData = r.bit() == 1
	if p.ScalingListData {
		parseScalingListData(r)
	}
	p.ListsModification = r.bit() == 1
	p.Log2ParMrgLevel = int(r.ue()) + 2
	p.SliceHeaderExt = r.bit() == 1
	p.ExtensionPresent = r.bit() == 1
	if r.err != nil {
		return nil, r.err
	}
	return p, nil
}
