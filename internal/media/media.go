// Package media parses and builds FLV/Enhanced RTMP (E-RTMP v1/v2) audio and
// video message bodies.
//
// Parsing never modifies the body. The relay forwards original bodies and only
// changes message timestamps, so encoded media is passed through byte-exact.
//
// Wire layout follows the Enhanced RTMP v2 specification
// (https://github.com/veovera/enhanced-rtmp) and OBS Studio's encoder output
// (plugins/obs-outputs/flv-mux.c): track 0 H.264 and AAC use legacy FLV
// headers; track 0 HEVC/AV1 uses the extended header; tracks > 0 use the
// Multitrack/OneTrack form.
package media

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Kind is the media kind of a message.
type Kind uint8

const (
	KindVideo Kind = 1
	KindAudio Kind = 2
	KindData  Kind = 3
)

func (k Kind) String() string {
	switch k {
	case KindVideo:
		return "video"
	case KindAudio:
		return "audio"
	case KindData:
		return "data"
	}
	return "unknown"
}

// PacketType classifies a message's role.
type PacketType uint8

const (
	TypeOther PacketType = iota
	TypeSequenceStart
	TypeCodedFrames
	TypeSequenceEnd
	TypeMetadata
	TypeCommand
)

func (t PacketType) String() string {
	return [...]string{"other", "sequence-start", "coded-frames", "sequence-end", "metadata", "command"}[t]
}

// FourCC codes used on the wire.
const (
	FourCCAVC  = "avc1"
	FourCCHEVC = "hvc1"
	FourCCAV1  = "av01"
	FourCCAAC  = "mp4a"
	FourCCOpus = "Opus"
)

// TrackKey identifies a track independently of codec.
type TrackKey struct {
	Kind Kind
	ID   uint8
}

func (k TrackKey) String() string { return fmt.Sprintf("%s/%d", k.Kind, k.ID) }

// Info describes a parsed audio or video message body.
type Info struct {
	Kind   Kind
	Track  uint8
	Codec  string // FourCC; legacy AVC maps to avc1 and legacy AAC to mp4a
	Type   PacketType
	Key    bool  // video keyframe flag as signalled in the header
	CTS    int32 // composition time offset in ms (PTS - DTS)
	Legacy bool  // legacy FLV header (not extended)
	// NanoOffset is the E-RTMP ModEx TimestampOffsetNano (0..999999), if any.
	NanoOffset uint32
	// Payload is the codec data after the headers: a decoder configuration
	// record for sequence starts, length-prefixed NAL units (or raw AAC) for
	// coded frames. It aliases the message body.
	Payload []byte
}

// TrackKey returns the track identity of the message.
func (i *Info) TrackKey() TrackKey { return TrackKey{Kind: i.Kind, ID: i.Track} }

// Video packet types (E-RTMP).
const (
	vptSequenceStart        = 0
	vptCodedFrames          = 1
	vptSequenceEnd          = 2
	vptCodedFramesX         = 3
	vptMetadata             = 4
	vptMPEG2TSSequenceStart = 5
	vptMultitrack           = 6
	vptModEx                = 7
)

// Audio packet types (E-RTMP).
const (
	aptSequenceStart      = 0
	aptCodedFrames        = 1
	aptSequenceEnd        = 2
	aptMultichannelConfig = 4
	aptMultitrack         = 5
	aptModEx              = 7
)

const (
	multitrackOneTrack = 0
	videoFrameKey      = 1
	videoFrameCommand  = 5
	soundFormatAAC     = 10
	soundFormatExAudio = 9
	legacyCodecAVC     = 7
)

var (
	ErrEmpty          = errors.New("media: empty body")
	ErrTruncated      = errors.New("media: truncated body")
	ErrManyTracks     = errors.New("media: multi-track-per-message packets are not supported")
	ErrUnknownLegacy  = errors.New("media: unsupported legacy codec")
	errNestedMultiTrk = errors.New("media: nested multitrack header")
)

// parseModEx consumes ModEx blocks starting at off; it returns the final
// packet type, the new offset and any nanosecond timestamp offset.
func parseModEx(b []byte, off int, pt byte, modExCode byte) (byte, int, uint32, error) {
	var nano uint32
	for guard := 0; pt == modExCode; guard++ {
		if guard > 8 {
			return 0, 0, 0, errors.New("media: too many ModEx blocks")
		}
		if off >= len(b) {
			return 0, 0, 0, ErrTruncated
		}
		size := int(b[off]) + 1
		off++
		if size == 256 {
			if off+2 > len(b) {
				return 0, 0, 0, ErrTruncated
			}
			size = int(binary.BigEndian.Uint16(b[off:])) + 1
			off += 2
		}
		if off+size+1 > len(b) {
			return 0, 0, 0, ErrTruncated
		}
		data := b[off : off+size]
		off += size
		next := b[off]
		off++
		modType := next >> 4
		pt = next & 0x0F
		if modType == 0 && len(data) >= 3 { // TimestampOffsetNano
			nano = uint32(data[0])<<16 | uint32(data[1])<<8 | uint32(data[2])
			if nano > 999_999 {
				nano = 0
			}
		}
	}
	return pt, off, nano, nil
}

// ParseVideo parses a video message body.
func ParseVideo(b []byte) (Info, error) {
	info := Info{Kind: KindVideo}
	if len(b) == 0 {
		return info, ErrEmpty
	}
	b0 := b[0]
	if b0&0x80 == 0 {
		return parseLegacyVideo(b, info)
	}
	frameType := (b0 >> 4) & 0x07
	pt := b0 & 0x0F
	off := 1
	var err error
	pt, off, info.NanoOffset, err = parseModEx(b, off, pt, vptModEx)
	if err != nil {
		return info, err
	}
	if pt == vptMultitrack {
		if off >= len(b) {
			return info, ErrTruncated
		}
		mt := b[off] >> 4
		pt = b[off] & 0x0F
		off++
		if mt != multitrackOneTrack {
			return info, ErrManyTracks
		}
		if pt == vptMultitrack {
			return info, errNestedMultiTrk
		}
		if off+5 > len(b) {
			return info, ErrTruncated
		}
		info.Codec = string(b[off : off+4])
		info.Track = b[off+4]
		off += 5
	} else {
		if off+4 > len(b) {
			return info, ErrTruncated
		}
		info.Codec = string(b[off : off+4])
		off += 4
	}
	info.Key = frameType == videoFrameKey
	if frameType == videoFrameCommand && pt != vptMetadata {
		info.Type = TypeCommand
		info.Payload = b[off:]
		return info, nil
	}
	switch pt {
	case vptSequenceStart:
		info.Type = TypeSequenceStart
	case vptCodedFrames:
		info.Type = TypeCodedFrames
		if info.Codec == FourCCAVC || info.Codec == FourCCHEVC {
			if off+3 > len(b) {
				return info, ErrTruncated
			}
			info.CTS = si24(b[off : off+3])
			off += 3
		}
	case vptCodedFramesX:
		info.Type = TypeCodedFrames
	case vptSequenceEnd:
		info.Type = TypeSequenceEnd
	case vptMetadata:
		info.Type = TypeMetadata
	default:
		info.Type = TypeOther
	}
	info.Payload = b[off:]
	return info, nil
}

func parseLegacyVideo(b []byte, info Info) (Info, error) {
	info.Legacy = true
	frameType := b[0] >> 4
	codec := b[0] & 0x0F
	if frameType == videoFrameCommand {
		info.Type = TypeCommand
		return info, nil
	}
	if codec != legacyCodecAVC {
		return info, ErrUnknownLegacy
	}
	if len(b) < 5 {
		return info, ErrTruncated
	}
	info.Codec = FourCCAVC
	info.Key = frameType == videoFrameKey
	info.CTS = si24(b[2:5])
	switch b[1] {
	case 0:
		info.Type = TypeSequenceStart
	case 1:
		info.Type = TypeCodedFrames
	case 2:
		info.Type = TypeSequenceEnd
	default:
		info.Type = TypeOther
	}
	info.Payload = b[5:]
	return info, nil
}

// ParseAudio parses an audio message body.
func ParseAudio(b []byte) (Info, error) {
	info := Info{Kind: KindAudio}
	if len(b) == 0 {
		return info, ErrEmpty
	}
	format := b[0] >> 4
	if format != soundFormatExAudio {
		if format != soundFormatAAC {
			return info, ErrUnknownLegacy
		}
		if len(b) < 2 {
			return info, ErrTruncated
		}
		info.Legacy = true
		info.Codec = FourCCAAC
		switch b[1] {
		case 0:
			info.Type = TypeSequenceStart
		case 1:
			info.Type = TypeCodedFrames
		default:
			info.Type = TypeOther
		}
		info.Payload = b[2:]
		return info, nil
	}
	pt := b[0] & 0x0F
	off := 1
	var err error
	pt, off, info.NanoOffset, err = parseModEx(b, off, pt, aptModEx)
	if err != nil {
		return info, err
	}
	if pt == aptMultitrack {
		if off >= len(b) {
			return info, ErrTruncated
		}
		mt := b[off] >> 4
		pt = b[off] & 0x0F
		off++
		if mt != multitrackOneTrack {
			return info, ErrManyTracks
		}
		if pt == aptMultitrack {
			return info, errNestedMultiTrk
		}
		if off+5 > len(b) {
			return info, ErrTruncated
		}
		info.Codec = string(b[off : off+4])
		info.Track = b[off+4]
		off += 5
	} else {
		if off+4 > len(b) {
			return info, ErrTruncated
		}
		info.Codec = string(b[off : off+4])
		off += 4
	}
	switch pt {
	case aptSequenceStart:
		info.Type = TypeSequenceStart
	case aptCodedFrames:
		info.Type = TypeCodedFrames
	case aptSequenceEnd:
		info.Type = TypeSequenceEnd
	default:
		info.Type = TypeOther
	}
	info.Payload = b[off:]
	return info, nil
}

// Parse dispatches on the RTMP/FLV message type (8 audio, 9 video, 18 data).
func Parse(msgType uint8, body []byte) (Info, error) {
	switch msgType {
	case 8:
		return ParseAudio(body)
	case 9:
		return ParseVideo(body)
	case 18:
		return Info{Kind: KindData, Type: TypeMetadata, Payload: body}, nil
	}
	return Info{}, fmt.Errorf("media: unsupported message type %d", msgType)
}

func si24(b []byte) int32 {
	v := int32(b[0])<<16 | int32(b[1])<<8 | int32(b[2])
	if v&0x800000 != 0 {
		v -= 1 << 24
	}
	return v
}

func putSI24(dst []byte, v int32) []byte {
	u := uint32(v) & 0xFFFFFF
	return append(dst, byte(u>>16), byte(u>>8), byte(u))
}

// BuildVideo builds a video message body using the same layout as OBS.
func BuildVideo(track uint8, codec string, t PacketType, key bool, cts int32, payload []byte) ([]byte, error) {
	if len(codec) != 4 {
		return nil, errors.New("media: FourCC must be 4 bytes")
	}
	frameType := byte(2)
	if key || t == TypeSequenceStart || t == TypeSequenceEnd {
		frameType = videoFrameKey
	}
	if track == 0 && codec == FourCCAVC {
		var pt byte
		switch t {
		case TypeSequenceStart:
			pt = 0
		case TypeCodedFrames:
			pt = 1
		case TypeSequenceEnd:
			pt = 2
		default:
			return nil, errors.New("media: unsupported legacy AVC packet type")
		}
		b := []byte{frameType<<4 | legacyCodecAVC, pt}
		b = putSI24(b, cts)
		return append(b, payload...), nil
	}
	var pt byte
	switch t {
	case TypeSequenceStart:
		pt = vptSequenceStart
	case TypeCodedFrames:
		pt = vptCodedFrames
		if cts == 0 || (codec != FourCCAVC && codec != FourCCHEVC) {
			pt = vptCodedFramesX
		}
	case TypeSequenceEnd:
		pt = vptSequenceEnd
	default:
		return nil, errors.New("media: unsupported packet type")
	}
	var b []byte
	if track == 0 {
		b = append(b, 0x80|frameType<<4|pt)
		b = append(b, codec...)
	} else {
		b = append(b, 0x80|frameType<<4|vptMultitrack, multitrackOneTrack<<4|pt)
		b = append(b, codec...)
		b = append(b, track)
	}
	if pt == vptCodedFrames {
		b = putSI24(b, cts)
	}
	return append(b, payload...), nil
}

// BuildAudio builds an audio message body using the same layout as OBS.
func BuildAudio(track uint8, codec string, t PacketType, payload []byte) ([]byte, error) {
	if len(codec) != 4 {
		return nil, errors.New("media: FourCC must be 4 bytes")
	}
	if track == 0 && codec == FourCCAAC {
		var pt byte
		switch t {
		case TypeSequenceStart:
			pt = 0
		case TypeCodedFrames:
			pt = 1
		default:
			return nil, errors.New("media: unsupported legacy AAC packet type")
		}
		// 0xAF: AAC, 44 kHz flag, 16-bit, stereo (fixed values for AAC in FLV).
		return append([]byte{0xAF, pt}, payload...), nil
	}
	var pt byte
	switch t {
	case TypeSequenceStart:
		pt = aptSequenceStart
	case TypeCodedFrames:
		pt = aptCodedFrames
	case TypeSequenceEnd:
		pt = aptSequenceEnd
	default:
		return nil, errors.New("media: unsupported packet type")
	}
	var b []byte
	if track == 0 {
		b = append(b, soundFormatExAudio<<4|pt)
		b = append(b, codec...)
	} else {
		b = append(b, soundFormatExAudio<<4|aptMultitrack, multitrackOneTrack<<4|pt)
		b = append(b, codec...)
		b = append(b, track)
	}
	return append(b, payload...), nil
}
