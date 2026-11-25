package media

import (
	"encoding/hex"
	"testing"
)

func TestParseHEVCParameterSetsRealNVENC(t *testing.T) {
	cfg, err := hex.DecodeString(realHVCC)
	if err != nil {
		t.Fatal(err)
	}
	nals, err := HEVCParameterSets(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var sps *HEVCSPS
	var pps *HEVCPPS
	for _, n := range nals {
		switch HEVCNalType(n) {
		case HEVCNalSPS:
			if sps, err = ParseHEVCSPS(n); err != nil {
				t.Fatal(err)
			}
		case HEVCNalPPS:
			if pps, err = ParseHEVCPPS(n); err != nil {
				t.Fatal(err)
			}
		}
	}
	if sps == nil || pps == nil {
		t.Fatal("missing SPS or PPS in the real hvcC")
	}
	// Values read independently with FFmpeg's trace_headers from the same stream.
	wantSPS := HEVCSPS{
		ProfileIdc: 1, ChromaFormatIdc: 1, Width: 2560, Height: 1440, BitDepthLuma: 8, BitDepthChroma: 8,
		Log2MaxPOCLsb: 8, Log2MinCb: 4, Log2CtbSize: 5, Log2MinTb: 2, Log2MaxTb: 5,
		MaxTHDepthInter: 3, MaxTHDepthIntra: 3, AMP: true, SAO: true, NumShortTermRPS: 1,
	}
	got := *sps
	if got.ProfileIdc != wantSPS.ProfileIdc || got.ChromaFormatIdc != 1 || got.Width != 2560 || got.Height != 1440 ||
		got.BitDepthLuma != 8 || got.BitDepthChroma != 8 || got.Log2MaxPOCLsb != 8 || got.Log2MinCb != 4 || got.Log2CtbSize != 5 ||
		got.Log2MinTb != 2 || got.Log2MaxTb != 5 || got.MaxTHDepthInter != 3 || got.MaxTHDepthIntra != 3 ||
		!got.AMP || !got.SAO || got.PCM || got.ScalingListEnabled || got.NumShortTermRPS != 1 ||
		got.LongTermRefPics || got.TemporalMVP || got.StrongIntraSmooth || got.SeparateColourPlane {
		t.Fatalf("SPS parsed as %+v", got)
	}
	if got.LevelIdc != 150 {
		t.Fatalf("level_idc %d, want 150", got.LevelIdc)
	}
	if sps.CropWidth() != 2560 || sps.CropHeight() != 1440 {
		t.Fatalf("crop %dx%d", sps.CropWidth(), sps.CropHeight())
	}
	if pps.SignDataHiding || !pps.CabacInitPresent || pps.NumRefIdxL0Default != 4 || pps.InitQP != 26 || pps.ConstrainedIntra ||
		!pps.TransformSkip || !pps.CuQPDelta || pps.DiffCuQPDeltaDepth != 0 || pps.CbQPOffset != 0 || pps.CrQPOffset != 0 ||
		pps.SliceChromaQPOffsets || pps.WeightedPred || pps.WeightedBipred || pps.TransquantBypass || pps.Tiles || pps.EntropyCodingSync ||
		!pps.LoopFilterAcrossSl || !pps.DeblockControl || pps.DeblockOverride || pps.DeblockDisabled || pps.BetaOffsetDiv2 != 0 ||
		pps.TcOffsetDiv2 != 0 || pps.ScalingListData || pps.ListsModification || pps.SliceHeaderExt || pps.ExtensionPresent ||
		pps.DependentSlices || pps.OutputFlagPresent || pps.NumExtraSliceBits != 0 || pps.Log2ParMrgLevel != 2 {
		t.Fatalf("PPS parsed as %+v", *pps)
	}
}

func TestParseHEVCParamsRejectGarbage(t *testing.T) {
	for _, bad := range [][]byte{nil, {0x42, 0x01}, {0x42, 0x01, 0xff, 0xff}, {0x44, 0x01}, {0x40, 0x01, 1, 2, 3, 4}} {
		if _, err := ParseHEVCSPS(bad); err == nil {
			t.Errorf("SPS accepted % x", bad)
		}
		if _, err := ParseHEVCPPS(bad); err == nil {
			t.Errorf("PPS accepted % x", bad)
		}
	}
}

func FuzzParseHEVCSPSPPS(f *testing.F) {
	cfg, _ := hex.DecodeString(realHVCC)
	nals, _ := HEVCParameterSets(cfg)
	for _, n := range nals {
		f.Add(n)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = ParseHEVCSPS(b)
		_, _ = ParseHEVCPPS(b)
	})
}
