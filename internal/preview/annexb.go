package preview

import (
	"encoding/binary"
	"errors"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

var startCode = []byte{0, 0, 0, 1}

// Access unit delimiters, written after every picture so the decoder's parser knows
// the picture is complete without waiting for the next one (with a keyframe every
// couple of seconds that wait would be a whole keyframe interval).
var (
	audHEVC = []byte{0, 0, 0, 1, 0x46, 0x01, 0x50}
	audAVC  = []byte{0, 0, 0, 1, 0x09, 0xF0}
)

// parameterSets returns the decoder's parameter sets as an Annex B stream, from an
// hvcC or avcC record.
func parameterSets(codec string, cfg []byte) ([]byte, error) {
	var nals [][]byte
	switch codec {
	case media.FourCCHEVC:
		all, err := media.HEVCParameterSets(cfg)
		if err != nil {
			return nil, err
		}
		for _, n := range all {
			if t := media.HEVCNalType(n); t >= media.HEVCNalVPS && t <= media.HEVCNalPPS {
				nals = append(nals, n)
			}
		}
	case media.FourCCAVC:
		if len(cfg) < 7 || cfg[0] != 1 {
			return nil, errors.New("avcC too short")
		}
		off := 5
		for pass := 0; pass < 2; pass++ { // SPS then PPS
			if off >= len(cfg) {
				return nil, errors.New("avcC truncated")
			}
			count := int(cfg[off])
			if pass == 0 {
				count &= 0x1F
			}
			off++
			for i := 0; i < count; i++ {
				if off+2 > len(cfg) {
					return nil, errors.New("avcC truncated")
				}
				l := int(binary.BigEndian.Uint16(cfg[off:]))
				off += 2
				if off+l > len(cfg) {
					return nil, errors.New("avcC truncated")
				}
				nals = append(nals, cfg[off:off+l])
				off += l
			}
		}
	default:
		return nil, errors.New("unsupported codec")
	}
	if len(nals) == 0 {
		return nil, errors.New("no parameter sets in the decoder configuration")
	}
	var out []byte
	for _, n := range nals {
		out = append(out, startCode...)
		out = append(out, n...)
	}
	return out, nil
}

// accessUnit converts one frame (length-prefixed NAL units) to Annex B, with the
// parameter sets in front of a keyframe and a delimiter after.
func accessUnit(codec string, sets []byte, lengthSize int, fr relay.PreviewFrame) []byte {
	out := make([]byte, 0, len(fr.Payload)+len(sets)+16)
	if fr.Key {
		out = append(out, sets...)
	}
	_ = media.ForEachNAL(fr.Payload, lengthSize, func(nal []byte) bool {
		out = append(out, startCode...)
		out = append(out, nal...)
		return true
	})
	if codec == media.FourCCHEVC {
		return append(out, audHEVC...)
	}
	return append(out, audAVC...)
}
