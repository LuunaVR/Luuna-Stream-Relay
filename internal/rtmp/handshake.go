package rtmp

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"time"
)

const handshakeSize = 1536

// rtmpVersion is the only RTMP version in use.
const rtmpVersion = 3

var errBadVersion = errors.New("rtmp: unsupported handshake version")

func newHandshakeBlock(epoch time.Time) ([]byte, error) {
	b := make([]byte, handshakeSize)
	binary.BigEndian.PutUint32(b[0:4], uint32(time.Since(epoch).Milliseconds()))
	// Bytes 4..7 are zero: plain (non-digest) handshake.
	if _, err := rand.Read(b[8:]); err != nil {
		return nil, err
	}
	return b, nil
}

// serverHandshake performs the plain RTMP handshake as the server.
func serverHandshake(r io.Reader, w io.Writer, epoch time.Time) error {
	c0c1 := make([]byte, 1+handshakeSize)
	if _, err := io.ReadFull(r, c0c1); err != nil {
		return err
	}
	if c0c1[0] != rtmpVersion {
		return errBadVersion
	}
	s1, err := newHandshakeBlock(epoch)
	if err != nil {
		return err
	}
	s2 := make([]byte, handshakeSize)
	copy(s2, c0c1[1:])
	binary.BigEndian.PutUint32(s2[4:8], uint32(time.Since(epoch).Milliseconds()))

	out := make([]byte, 0, 1+2*handshakeSize)
	out = append(out, rtmpVersion)
	out = append(out, s1...)
	out = append(out, s2...)
	if _, err := w.Write(out); err != nil {
		return err
	}
	// C2 should echo S1; clients vary, so it is read but not enforced.
	c2 := make([]byte, handshakeSize)
	_, err = io.ReadFull(r, c2)
	return err
}

// clientHandshake performs the plain RTMP handshake as the client.
func clientHandshake(r io.Reader, w io.Writer, epoch time.Time) error {
	c1, err := newHandshakeBlock(epoch)
	if err != nil {
		return err
	}
	if _, err := w.Write(append([]byte{rtmpVersion}, c1...)); err != nil {
		return err
	}
	s0s1 := make([]byte, 1+handshakeSize)
	if _, err := io.ReadFull(r, s0s1); err != nil {
		return err
	}
	if s0s1[0] != rtmpVersion {
		return errBadVersion
	}
	c2 := make([]byte, handshakeSize)
	copy(c2, s0s1[1:])
	binary.BigEndian.PutUint32(c2[4:8], uint32(time.Since(epoch).Milliseconds()))
	if _, err := w.Write(c2); err != nil {
		return err
	}
	s2 := make([]byte, handshakeSize)
	_, err = io.ReadFull(r, s2)
	return err
}
