// Package synth generates deterministic synthetic Enhanced RTMP streams that
// mimic OBS Enhanced Broadcasting output (HEVC video on track 0 using the
// extended header, additional video tracks as Multitrack/OneTrack, AAC live
// mix as legacy track 0 and VOD mix as ExAudio multitrack track 1).
//
// Payloads are structurally valid (hvcC, length-prefixed NAL units with real
// NAL headers, AAC AudioSpecificConfig) but are NOT decodable pictures/audio.
// Each frame carries a tag (source, track, index) so a sink can prove which
// frames were forwarded byte-for-byte. Decodable end-to-end tests use clips
// produced by real encoders (see docs/testing.md).
package synth

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/amf0"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Msg is one RTMP media/data message.
type Msg struct {
	Type uint8
	TS   uint32
	Body []byte
}

// Options configure a generator.
type Options struct {
	SourceID    byte // stamped into every frame
	ConfigID    byte // determines decoder configuration bytes ("encoder settings")
	FPS         int
	GOP         int // frames per IDR interval
	BFrames     bool
	VideoTracks int
	AudioTracks int
	FrameBytes  int
	Width       int
	Height      int
}

// Defaults mirror the target format: 1440p60 HEVC, 2 s GOP, live + VOD audio.
func Defaults() Options {
	return Options{SourceID: 1, ConfigID: 1, FPS: 60, GOP: 120, VideoTracks: 1, AudioTracks: 2,
		FrameBytes: 2000, Width: 2560, Height: 1440}
}

// Generator produces messages in decode order.
type Generator struct {
	o          Options
	frame      int // next video frame (decode order)
	audioFrame int
	startTS    int64
}

// New creates a generator whose timeline starts at startTS (ms).
func New(o Options, startTS int64) (*Generator, error) {
	if o.FPS <= 0 || o.GOP <= 0 || o.VideoTracks < 1 || o.AudioTracks < 0 || o.FrameBytes < 16 {
		return nil, errors.New("synth: invalid options")
	}
	return &Generator{o: o, startTS: startTS}, nil
}

// HEVCConfig returns the hvcC record for a config ID and track.
func HEVCConfig(configID, track byte) []byte {
	b := []byte{
		1,             // configurationVersion
		0x01,          // profile space 0, tier 0, profile idc 1 (Main)
		0x60, 0, 0, 0, // profile compatibility flags
		0x90, 0, 0, 0, 0, 0, // constraint flags
		153,        // level idc 5.1
		0xF0, 0x00, // min spatial segmentation
		0xFC, // parallelism type
		0xFD, // chroma format 4:2:0
		0xF8, // bit depth luma 8
		0xF8, // bit depth chroma 8
		0, 0, // avg frame rate
		0x0F, // constFrameRate 0, numTemporalLayers 1, nested 1, lengthSizeMinusOne 3
		3,    // numOfArrays
	}
	for _, t := range []byte{media.HEVCNalVPS, media.HEVCNalSPS, media.HEVCNalPPS} {
		nal := []byte{t << 1, 1, configID, track, 0xC0, 0xDE}
		b = append(b, 0x80|t, 0, 1, 0, byte(len(nal)))
		b = append(b, nal...)
	}
	return b
}

// AACConfig is the AudioSpecificConfig for AAC-LC 48 kHz stereo.
var AACConfig = []byte{0x11, 0x90}

func (g *Generator) videoTS(n int) int64 {
	return g.startTS + int64(math.Round(float64(n)*1000/float64(g.o.FPS)))
}

func (g *Generator) audioTS(n int) int64 {
	return g.startTS + int64(math.Round(float64(n)*1024*1000/48000))
}

// Headers returns onMetaData followed by sequence headers for all tracks.
func (g *Generator) Headers() []Msg {
	ts := uint32(g.startTS)
	meta := amf0.MustEncode("@setDataFrame", "onMetaData", amf0.ECMAArray{
		{Key: "width", Value: float64(g.o.Width)},
		{Key: "height", Value: float64(g.o.Height)},
		{Key: "framerate", Value: float64(g.o.FPS)},
		{Key: "videocodecid", Value: float64(12)},
		{Key: "encoder", Value: "synthetic"},
	})
	out := []Msg{{Type: 18, TS: ts, Body: meta}}
	for t := 0; t < g.o.VideoTracks; t++ {
		body, _ := media.BuildVideo(byte(t), media.FourCCHEVC, media.TypeSequenceStart, true, 0, HEVCConfig(g.o.ConfigID, byte(t)))
		out = append(out, Msg{Type: 9, TS: ts, Body: body})
	}
	for t := 0; t < g.o.AudioTracks; t++ {
		body, _ := media.BuildAudio(byte(t), media.FourCCAAC, media.TypeSequenceStart, AACConfig)
		out = append(out, Msg{Type: 8, TS: ts, Body: body})
	}
	return out
}

// display returns the display index of decode-order frame n.
func (g *Generator) display(n int) int {
	if !g.o.BFrames {
		return n
	}
	gopStart := n - n%g.o.GOP
	k := n % g.o.GOP
	if k == 0 {
		return gopStart
	}
	j := (k - 1) / 3
	if 3*j+3 > g.o.GOP-1 {
		return n // trailing frames of a GOP are P frames
	}
	switch (k - 1) % 3 {
	case 0:
		return gopStart + 3*j + 3
	case 1:
		return gopStart + 3*j + 1
	default:
		return gopStart + 3*j + 2
	}
}

// Tag marks a synthetic frame.
type Tag struct {
	Source byte
	Track  byte
	Index  uint32
}

const tagMarker = 0xEE

// FindTag extracts a frame tag from a coded-frame payload. Filler bytes are
// always odd, so the even marker byte cannot occur before the real tag.
func FindTag(payload []byte) (Tag, bool) {
	i := bytes.IndexByte(payload, tagMarker)
	if i < 0 || i+7 > len(payload) {
		return Tag{}, false
	}
	return Tag{Source: payload[i+1], Track: payload[i+2], Index: binary.BigEndian.Uint32(payload[i+3 : i+7])}, true
}

// Next returns the messages for the next video frame time in decode order:
// one frame per video track, then audio frames up to the video timestamp.
func (g *Generator) Next() []Msg {
	n := g.frame
	g.frame++
	dts := g.videoTS(n)
	idr := n%g.o.GOP == 0
	var cts int32
	if g.o.BFrames {
		cts = int32(g.videoTS(g.display(n)+1) - dts)
	}
	var out []Msg
	for t := 0; t < g.o.VideoTracks; t++ {
		var payload []byte
		if idr {
			payload = media.AppendNAL(payload, []byte{media.HEVCNalPrefixSEI << 1, 1, 5, 'B', 'P', 'M'})
		}
		nalType := byte(1) // TRAIL_R
		if idr {
			nalType = media.HEVCNalIDRWRADL
		}
		slice := make([]byte, g.o.FrameBytes)
		slice[0], slice[1] = nalType<<1, 1
		slice[2] = tagMarker
		slice[3] = g.o.SourceID
		slice[4] = byte(t)
		binary.BigEndian.PutUint32(slice[5:9], uint32(n))
		for i := 9; i < len(slice); i++ {
			slice[i] = byte(n+i) | 1 // nonzero filler
		}
		payload = media.AppendNAL(payload, slice)
		body, _ := media.BuildVideo(byte(t), media.FourCCHEVC, media.TypeCodedFrames, idr, cts, payload)
		out = append(out, Msg{Type: 9, TS: uint32(dts), Body: body})
	}
	for g.audioTS(g.audioFrame) <= dts {
		for t := 0; t < g.o.AudioTracks; t++ {
			frame := make([]byte, 24)
			frame[0] = tagMarker
			frame[1] = g.o.SourceID
			frame[2] = byte(t)
			binary.BigEndian.PutUint32(frame[3:7], uint32(g.audioFrame))
			body, _ := media.BuildAudio(byte(t), media.FourCCAAC, media.TypeCodedFrames, frame)
			out = append(out, Msg{Type: 8, TS: uint32(g.audioTS(g.audioFrame)), Body: body})
		}
		g.audioFrame++
	}
	return out
}

// FrameTime returns the nominal wall offset (ms from start) of the next frame.
func (g *Generator) FrameTime() int64 { return g.videoTS(g.frame) - g.startTS }
