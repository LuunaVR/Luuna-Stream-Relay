package media

import (
	"encoding/binary"
	"errors"
)

// RandomAccess classifies an access unit as a splice point.
type RandomAccess uint8

const (
	// NotRandomAccess: the frame depends on earlier frames.
	NotRandomAccess RandomAccess = iota
	// OpenRandomAccess: HEVC CRA/BLA. Leading pictures may reference frames
	// before the splice point, so it is not a safe switch point.
	OpenRandomAccess
	// ClosedRandomAccess: IDR. Safe to begin decoding (closed GOP).
	ClosedRandomAccess
)

// HEVC NAL unit types (ITU-T H.265 Table 7-1).
const (
	HEVCNalBLAWLP    = 16
	HEVCNalBLANLP    = 18
	HEVCNalIDRWRADL  = 19
	HEVCNalIDRNLP    = 20
	HEVCNalCRA       = 21
	HEVCNalVPS       = 32
	HEVCNalSPS       = 33
	HEVCNalPPS       = 34
	HEVCNalAUD       = 35
	HEVCNalPrefixSEI = 39
	HEVCNalSuffixSEI = 40
)

// AVC NAL unit types (ITU-T H.264 Table 7-1).
const (
	AVCNalIDR = 5
	AVCNalSEI = 6
	AVCNalSPS = 7
	AVCNalPPS = 8
)

var errBadConfig = errors.New("media: malformed decoder configuration record")

// NALLengthSize returns the NAL length-prefix size declared by a decoder
// configuration record (hvcC or avcC).
func NALLengthSize(codec string, config []byte) (int, error) {
	switch codec {
	case FourCCHEVC:
		if len(config) < 23 || config[0] != 1 {
			return 0, errBadConfig
		}
		return int(config[21]&0x03) + 1, nil
	case FourCCAVC:
		if len(config) < 7 || config[0] != 1 {
			return 0, errBadConfig
		}
		return int(config[4]&0x03) + 1, nil
	}
	return 0, errors.New("media: codec has no NAL length prefix")
}

// ForEachNAL iterates length-prefixed NAL units. fn returning false stops.
func ForEachNAL(data []byte, lengthSize int, fn func(nal []byte) bool) error {
	if lengthSize < 1 || lengthSize > 4 {
		return errors.New("media: invalid NAL length size")
	}
	for len(data) > 0 {
		if len(data) < lengthSize {
			return ErrTruncated
		}
		var n uint32
		for i := 0; i < lengthSize; i++ {
			n = n<<8 | uint32(data[i])
		}
		data = data[lengthSize:]
		if n == 0 || uint64(n) > uint64(len(data)) {
			return ErrTruncated
		}
		if !fn(data[:n]) {
			return nil
		}
		data = data[n:]
	}
	return nil
}

// HEVCNalType returns the type of an HEVC NAL unit.
func HEVCNalType(nal []byte) int {
	if len(nal) < 2 {
		return -1
	}
	return int(nal[0]>>1) & 0x3F
}

// ClassifyAccessUnit determines whether coded frame data is a safe splice point.
func ClassifyAccessUnit(codec string, data []byte, lengthSize int) (RandomAccess, error) {
	result := NotRandomAccess
	var err error
	switch codec {
	case FourCCHEVC:
		err = ForEachNAL(data, lengthSize, func(nal []byte) bool {
			switch t := HEVCNalType(nal); {
			case t == HEVCNalIDRWRADL || t == HEVCNalIDRNLP:
				result = ClosedRandomAccess
				return false
			case t >= HEVCNalBLAWLP && t <= HEVCNalCRA:
				result = OpenRandomAccess
			}
			return true
		})
	case FourCCAVC:
		err = ForEachNAL(data, lengthSize, func(nal []byte) bool {
			if len(nal) > 0 && nal[0]&0x1F == AVCNalIDR {
				result = ClosedRandomAccess
				return false
			}
			return true
		})
	default:
		return NotRandomAccess, errors.New("media: unsupported codec for access unit inspection")
	}
	return result, err
}

// AppendNAL appends a NAL unit with a 4-byte length prefix.
func AppendNAL(dst, nal []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(nal)))
	return append(dst, nal...)
}
