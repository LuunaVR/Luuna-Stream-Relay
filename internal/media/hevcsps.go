package media

import (
	"errors"
	"fmt"
)

// VideoFormat describes a video track as declared by its own decoder
// configuration record: measured from the stream's headers, not from the
// encoder's metadata message and not guessed.
type VideoFormat struct {
	Codec    string
	Width    int // 0 when the codec's size is not parsed
	Height   int
	Profile  string // for example "Main"
	Level    string // for example "5.1"
	BitDepth int
}

// bitReader reads an RBSP bit by bit with bounds checking.
type bitReader struct {
	b   []byte
	pos int // bit position
	err error
}

func (r *bitReader) bit() uint {
	if r.pos >= len(r.b)*8 {
		r.err = errors.New("media: SPS ended early")
		return 0
	}
	v := uint(r.b[r.pos/8]>>(7-r.pos%8)) & 1
	r.pos++
	return v
}

func (r *bitReader) bits(n int) uint {
	var v uint
	for i := 0; i < n; i++ {
		v = v<<1 | r.bit()
	}
	return v
}

func (r *bitReader) skip(n int) {
	r.pos += n
	if r.pos > len(r.b)*8 {
		r.err = errors.New("media: SPS ended early")
	}
}

// ue reads an unsigned Exp-Golomb code.
func (r *bitReader) ue() uint {
	zeros := 0
	for r.bit() == 0 {
		zeros++
		if r.err != nil || zeros > 31 {
			if r.err == nil {
				r.err = errors.New("media: invalid Exp-Golomb code")
			}
			return 0
		}
	}
	return (1 << zeros) - 1 + r.bits(zeros)
}

// unescapeRBSP removes emulation prevention bytes (00 00 03 -> 00 00).
func unescapeRBSP(nal []byte) []byte {
	out := make([]byte, 0, len(nal))
	zeros := 0
	for _, c := range nal {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

// HEVCParameterSets returns the NAL units stored in an hvcC record.
func HEVCParameterSets(cfg []byte) ([][]byte, error) {
	if len(cfg) < 23 {
		return nil, errors.New("hvcC too short")
	}
	n := int(cfg[22])
	off := 23
	var out [][]byte
	for i := 0; i < n; i++ {
		if off+3 > len(cfg) {
			return nil, errors.New("hvcC truncated")
		}
		count := int(cfg[off+1])<<8 | int(cfg[off+2])
		off += 3
		for j := 0; j < count; j++ {
			if off+2 > len(cfg) {
				return nil, errors.New("hvcC truncated")
			}
			l := int(cfg[off])<<8 | int(cfg[off+1])
			off += 2
			if off+l > len(cfg) {
				return nil, errors.New("hvcC truncated")
			}
			out = append(out, cfg[off:off+l])
			off += l
		}
	}
	return out, nil
}

var hevcProfiles = map[byte]string{1: "Main", 2: "Main 10", 3: "Main Still Picture", 4: "Range Extensions", 5: "High Throughput", 9: "Screen Content"}

// ParseHEVCConfig reads profile, level, bit depth and the coded picture size
// (after cropping) from an hvcC record and the SPS inside it.
func ParseHEVCConfig(cfg []byte) (VideoFormat, error) {
	f := VideoFormat{Codec: FourCCHEVC}
	if len(cfg) < 23 || cfg[0] != 1 {
		return f, errors.New("media: malformed hvcC")
	}
	if p, ok := hevcProfiles[cfg[1]&0x1F]; ok {
		f.Profile = p
	} else {
		f.Profile = fmt.Sprintf("profile %d", cfg[1]&0x1F)
	}
	f.Level = fmt.Sprintf("%.1f", float64(cfg[12])/30)
	f.BitDepth = int(cfg[17]&7) + 8

	nals, err := HEVCParameterSets(cfg)
	if err != nil {
		return f, err
	}
	for _, nal := range nals {
		if HEVCNalType(nal) != HEVCNalSPS || len(nal) < 3 {
			continue
		}
		r := &bitReader{b: unescapeRBSP(nal[2:])}
		r.skip(4) // sps_video_parameter_set_id
		maxSub := int(r.bits(3))
		r.skip(1)  // sps_temporal_id_nesting_flag
		r.skip(88) // general profile space ... general_inbld/reserved (profile_tier_level)
		r.skip(8)  // general_level_idc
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
		chroma := r.ue()
		if chroma == 3 {
			r.skip(1)
		}
		w, h := int(r.ue()), int(r.ue())
		if r.bit() == 1 { // conformance_window_flag
			l, rt, t, b := int(r.ue()), int(r.ue()), int(r.ue()), int(r.ue())
			subW, subH := 1, 1
			switch chroma {
			case 1:
				subW, subH = 2, 2
			case 2:
				subW = 2
			}
			w -= subW * (l + rt)
			h -= subH * (t + b)
		}
		if r.err != nil {
			return f, r.err
		}
		if w <= 0 || h <= 0 || w > 16384 || h > 16384 {
			return f, errors.New("media: implausible picture size in SPS")
		}
		f.Width, f.Height = w, h
		return f, nil
	}
	return f, errors.New("media: no SPS in hvcC")
}
