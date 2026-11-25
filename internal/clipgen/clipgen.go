// Package clipgen connects the relay's fallback-clip hooks to the generator in
// internal/fallbackgen. The relay only knows the small relay.ClipGenerator
// interface; this package is the one place that knows both.
package clipgen

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fallbackgen"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// Generator implements relay.ClipGenerator with FFmpeg + x265.
type Generator struct {
	// FFmpeg is the path of the ffmpeg binary (empty: LSR_FFMPEG or PATH).
	FFmpeg string
	// Seconds is the length of generated clips (default 8).
	Seconds float64
}

// New returns a generator.
func New(ffmpegPath string) *Generator { return &Generator{FFmpeg: ffmpegPath} }

var _ relay.ClipGenerator = (*Generator)(nil)

// Available reports why generation cannot run here (nil if it can).
func (g *Generator) Available() error { return fallbackgen.Available(g.FFmpeg) }

type observer struct{ o *fallbackgen.Observer }

func (g *Generator) NewObserver() relay.StreamObserver { return observer{fallbackgen.NewObserver()} }

func (o observer) Add(msgType uint8, dtsMs int64, body []byte) { o.o.Add(msgType, dtsMs, body) }

func (o observer) Reference() (any, bool, error) {
	ref, err := o.o.Reference()
	switch {
	case err == nil:
		return ref, true, nil
	case errors.Is(err, fallbackgen.ErrNeedMoreInput):
		return nil, false, nil
	default:
		return nil, false, err
	}
}

func (g *Generator) Generate(ctx context.Context, ref any, kind relay.GenKind, image []byte, padKbps int) ([]byte, error) {
	r, ok := ref.(*fallbackgen.Reference)
	if !ok || r == nil {
		return nil, errors.New("no encoder settings to work from")
	}
	opt := fallbackgen.Options{FFmpeg: g.FFmpeg, Seconds: g.Seconds, PadKbps: padKbps}
	var res *fallbackgen.Result
	var err error
	switch kind {
	case relay.GenBlack:
		res, err = fallbackgen.GenerateBlack(ctx, r, opt)
	case relay.GenImage:
		res, err = fallbackgen.GenerateImage(ctx, r, image, opt)
	default:
		return nil, fmt.Errorf("unknown fallback kind %q", kind)
	}
	if err != nil {
		return nil, err
	}
	return res.FLV, nil
}

func (g *Generator) CheckImage(data []byte) error { return fallbackgen.CheckImage(data) }

// ReferenceKey identifies the decoder configuration: references with the same
// key make interchangeable clips.
func (g *Generator) ReferenceKey(ref any) string {
	r, ok := ref.(*fallbackgen.Reference)
	if !ok || r == nil {
		return ""
	}
	h := sha256.New()
	h.Write(r.HVCC)
	for _, a := range r.Audio {
		h.Write([]byte{byte(a.Key.Kind), a.Key.ID})
		h.Write(a.Config)
	}
	fmt.Fprintf(h, "|%.3f|%d", r.FrameMs, r.GOPFrames)
	return hex.EncodeToString(h.Sum(nil))
}

// MarshalReference serialises a reference (its parsed parameter sets are
// rebuilt from the decoder configuration when it is used again).
func (g *Generator) MarshalReference(ref any) ([]byte, error) {
	r, ok := ref.(*fallbackgen.Reference)
	if !ok || r == nil {
		return nil, errors.New("no reference")
	}
	c := *r
	c.SPS, c.PPS = nil, nil
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(&c); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (g *Generator) UnmarshalReference(b []byte) (any, error) {
	var r fallbackgen.Reference
	if err := gob.NewDecoder(bytes.NewReader(b)).Decode(&r); err != nil {
		return nil, err
	}
	if len(r.HVCC) == 0 {
		return nil, errors.New("the saved encoder settings are empty")
	}
	return &r, nil
}
