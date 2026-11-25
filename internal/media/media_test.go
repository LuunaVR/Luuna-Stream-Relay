package media

import (
	"bytes"
	"testing"
)

func TestBuildParseVideoOBSLayout(t *testing.T) {
	payload := AppendNAL(nil, []byte{HEVCNalIDRWRADL << 1, 1, 0xAA})
	cases := []struct {
		name   string
		track  uint8
		codec  string
		cts    int32
		legacy bool
	}{
		{"hevc track0 cts", 0, FourCCHEVC, 33, false},
		{"hevc track0 no cts", 0, FourCCHEVC, 0, false},
		{"hevc track2 negative cts", 2, FourCCHEVC, -17, false},
		{"avc track0 legacy", 0, FourCCAVC, 50, true},
		{"avc track1 multitrack", 1, FourCCAVC, 16, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body, err := BuildVideo(c.track, c.codec, TypeCodedFrames, true, c.cts, payload)
			if err != nil {
				t.Fatal(err)
			}
			info, err := ParseVideo(body)
			if err != nil {
				t.Fatal(err)
			}
			if info.Track != c.track || info.Codec != c.codec || info.CTS != c.cts ||
				!info.Key || info.Type != TypeCodedFrames || info.Legacy != c.legacy {
				t.Fatalf("unexpected info %+v", info)
			}
			if !bytes.Equal(info.Payload, payload) {
				t.Fatal("payload mismatch")
			}
		})
	}
}

func TestBuildParseAudio(t *testing.T) {
	for _, track := range []uint8{0, 1, 5} {
		body, err := BuildAudio(track, FourCCAAC, TypeCodedFrames, []byte{1, 2, 3})
		if err != nil {
			t.Fatal(err)
		}
		info, err := ParseAudio(body)
		if err != nil {
			t.Fatal(err)
		}
		if info.Track != track || info.Codec != FourCCAAC || info.Type != TypeCodedFrames ||
			!bytes.Equal(info.Payload, []byte{1, 2, 3}) {
			t.Fatalf("track %d: unexpected info %+v", track, info)
		}
		if (track == 0) != info.Legacy {
			t.Fatalf("track %d: legacy=%v", track, info.Legacy)
		}
	}
}

// TestOBSWireBytes pins the exact header bytes OBS emits (flv-mux.c) so a
// regression in the builder would be caught.
func TestOBSWireBytes(t *testing.T) {
	// Track 1 HEVC keyframe with CTS: ExHeader|Key|Multitrack, OneTrack|CodedFrames, "hvc1", id 1, SI24.
	body, _ := BuildVideo(1, FourCCHEVC, TypeCodedFrames, true, 0x10, nil)
	want := []byte{0x80 | 0x10 | 6, 0x00 | 1, 'h', 'v', 'c', '1', 1, 0, 0, 0x10}
	if !bytes.Equal(body, want) {
		t.Fatalf("got % x want % x", body, want)
	}
	// Audio track 1 AAC frame: ExAudio|Multitrack, OneTrack|CodedFrames, "mp4a", id 1.
	body, _ = BuildAudio(1, FourCCAAC, TypeCodedFrames, nil)
	want = []byte{0x90 | 5, 0x00 | 1, 'm', 'p', '4', 'a', 1}
	if !bytes.Equal(body, want) {
		t.Fatalf("got % x want % x", body, want)
	}
}

func TestModExNano(t *testing.T) {
	// ExHeader key frame, packet type ModEx; ModEx size 3 (stored as 2),
	// nano offset 500000, then modExType 0 | CodedFramesX.
	body := []byte{0x80 | 0x10 | vptModEx, 2, 0x07, 0xA1, 0x20, 0x00 | vptCodedFramesX, 'h', 'v', 'c', '1', 9}
	info, err := ParseVideo(body)
	if err != nil {
		t.Fatal(err)
	}
	if info.NanoOffset != 500000 || info.Type != TypeCodedFrames || info.Codec != FourCCHEVC {
		t.Fatalf("unexpected %+v", info)
	}
}

func TestRejectsManyTracks(t *testing.T) {
	body := []byte{0x80 | 0x10 | vptMultitrack, 0x10 | vptCodedFramesX, 'h', 'v', 'c', '1', 1, 0, 0, 1, 0}
	if _, err := ParseVideo(body); err != ErrManyTracks {
		t.Fatalf("expected ErrManyTracks, got %v", err)
	}
}

func TestClassifyAccessUnit(t *testing.T) {
	idr := AppendNAL(AppendNAL(nil, []byte{HEVCNalPrefixSEI << 1, 1, 5}), []byte{HEVCNalIDRWRADL << 1, 1, 0})
	cra := AppendNAL(nil, []byte{HEVCNalCRA << 1, 1, 0})
	trail := AppendNAL(nil, []byte{1 << 1, 1, 0})
	for _, c := range []struct {
		data []byte
		want RandomAccess
	}{{idr, ClosedRandomAccess}, {cra, OpenRandomAccess}, {trail, NotRandomAccess}} {
		got, err := ClassifyAccessUnit(FourCCHEVC, c.data, 4)
		if err != nil || got != c.want {
			t.Fatalf("got %v,%v want %v", got, err, c.want)
		}
	}
	if _, err := ClassifyAccessUnit(FourCCHEVC, []byte{0, 0, 0, 9, 1}, 4); err == nil {
		t.Fatal("expected truncation error")
	}
}

func TestFLVRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewFLVWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tags := []Tag{{Type: 18, Timestamp: 0, Body: []byte{2, 0, 1, 'x'}}, {Type: 9, Timestamp: 0x01020304, Body: []byte{1, 2, 3}}}
	for _, tg := range tags {
		if err := w.WriteTag(tg); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	r, err := NewFLVReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range tags {
		got, err := r.ReadTag()
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != want.Type || got.Timestamp != want.Timestamp || !bytes.Equal(got.Body, want.Body) {
			t.Fatalf("got %+v want %+v", got, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	b, _ := BuildVideo(1, FourCCHEVC, TypeCodedFrames, true, 5, []byte{0, 0, 0, 1, 2})
	f.Add(uint8(9), b)
	a, _ := BuildAudio(1, FourCCAAC, TypeCodedFrames, []byte{1})
	f.Add(uint8(8), a)
	f.Fuzz(func(t *testing.T, typ uint8, body []byte) {
		info, err := Parse(8+typ%2, body)
		if err != nil {
			return
		}
		if len(info.Payload) > len(body) {
			t.Fatal("payload longer than body")
		}
	})
}
