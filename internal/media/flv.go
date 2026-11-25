package media

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Tag is one FLV tag: an RTMP media/data message with its timestamp.
type Tag struct {
	Type      uint8 // 8 audio, 9 video, 18 script data
	Timestamp uint32
	Body      []byte
}

// MaxTagSize bounds tags read from files.
const MaxTagSize = 8 << 20

// FLVWriter writes an FLV file (used for fallback clip capture).
type FLVWriter struct {
	w *bufio.Writer
}

// NewFLVWriter writes the FLV header and returns a writer.
func NewFLVWriter(w io.Writer) (*FLVWriter, error) {
	bw := bufio.NewWriter(w)
	// Signature, version 1, flags audio|video, header size 9, PreviousTagSize0.
	hdr := []byte{'F', 'L', 'V', 1, 0x05, 0, 0, 0, 9, 0, 0, 0, 0}
	if _, err := bw.Write(hdr); err != nil {
		return nil, err
	}
	return &FLVWriter{w: bw}, nil
}

// WriteTag appends a tag.
func (f *FLVWriter) WriteTag(t Tag) error {
	if len(t.Body) > 0xFFFFFF {
		return errors.New("flv: tag too large")
	}
	var h [11]byte
	h[0] = t.Type
	putBE24At(h[1:4], uint32(len(t.Body)))
	putBE24At(h[4:7], t.Timestamp&0xFFFFFF)
	h[7] = byte(t.Timestamp >> 24)
	if _, err := f.w.Write(h[:]); err != nil {
		return err
	}
	if _, err := f.w.Write(t.Body); err != nil {
		return err
	}
	var prev [4]byte
	binary.BigEndian.PutUint32(prev[:], uint32(11+len(t.Body)))
	_, err := f.w.Write(prev[:])
	return err
}

// Flush flushes buffered data.
func (f *FLVWriter) Flush() error { return f.w.Flush() }

// FLVReader reads tags from an FLV file.
type FLVReader struct {
	r *bufio.Reader
}

// NewFLVReader validates the FLV header.
func NewFLVReader(r io.Reader) (*FLVReader, error) {
	br := bufio.NewReader(r)
	var hdr [9]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return nil, err
	}
	if hdr[0] != 'F' || hdr[1] != 'L' || hdr[2] != 'V' || hdr[3] != 1 {
		return nil, errors.New("flv: bad signature")
	}
	off := binary.BigEndian.Uint32(hdr[5:9])
	if off < 9 || off > 1024 {
		return nil, errors.New("flv: bad header size")
	}
	if _, err := br.Discard(int(off-9) + 4); err != nil { // + PreviousTagSize0
		return nil, err
	}
	return &FLVReader{r: br}, nil
}

// ReadTag returns the next tag or io.EOF.
func (f *FLVReader) ReadTag() (Tag, error) {
	var h [11]byte
	if _, err := io.ReadFull(f.r, h[:]); err != nil {
		return Tag{}, err
	}
	if h[0]&0x20 != 0 {
		return Tag{}, errors.New("flv: encrypted tags are not supported")
	}
	size := be24At(h[1:4])
	if size > MaxTagSize {
		return Tag{}, fmt.Errorf("flv: tag size %d exceeds limit", size)
	}
	t := Tag{
		Type:      h[0] & 0x1F,
		Timestamp: be24At(h[4:7]) | uint32(h[7])<<24,
		Body:      make([]byte, size),
	}
	if _, err := io.ReadFull(f.r, t.Body); err != nil {
		return Tag{}, io.ErrUnexpectedEOF
	}
	if _, err := f.r.Discard(4); err != nil && !errors.Is(err, io.EOF) {
		return Tag{}, err
	}
	return t, nil
}

func be24At(b []byte) uint32 { return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2]) }

func putBE24At(b []byte, v uint32) {
	b[0] = byte(v >> 16)
	b[1] = byte(v >> 8)
	b[2] = byte(v)
}
