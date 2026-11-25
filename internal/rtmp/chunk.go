// Package rtmp implements the RTMP transport (handshake, chunk stream,
// protocol control and the publish command flow) for both the ingest
// server side and the outgoing publisher client side.
//
// Media message bodies are treated as opaque bytes; only message timestamps
// are interpreted. This allows byte-exact passthrough of Enhanced RTMP
// payloads.
package rtmp

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
)

// Message types (RTMP spec section 5.4 and 7.1).
const (
	TypeSetChunkSize     = 1
	TypeAbort            = 2
	TypeAck              = 3
	TypeUserControl      = 4
	TypeWindowAckSize    = 5
	TypeSetPeerBandwidth = 6
	TypeAudio            = 8
	TypeVideo            = 9
	TypeDataAMF3         = 15
	TypeCommandAMF3      = 17
	TypeDataAMF0         = 18
	TypeCommandAMF0      = 20
)

// Chunk stream IDs used by this implementation when writing.
const (
	CSIDControl = 2
	CSIDCommand = 3
	CSIDAudio   = 4
	CSIDData    = 5
	CSIDVideo   = 6
)

const (
	defaultChunkSize = 128
	maxChunkSize     = 1 << 24 // 16 MiB; generous, bounded
	extendedTSMarker = 0xFFFFFF
	maxCSIDs         = 64
)

// Message is a complete RTMP message.
type Message struct {
	CSID      uint32
	Type      uint8
	StreamID  uint32
	Timestamp uint32 // milliseconds, as carried on the wire (wraps at 2^32)
	Body      []byte
}

// Limits bounds memory use while reading untrusted chunk streams.
type Limits struct {
	MaxMessageSize int // largest single message body accepted
	MaxPartialSize int // total bytes buffered across incomplete messages
}

// DefaultLimits are suitable for 1440p60 HEVC at typical bitrates.
var DefaultLimits = Limits{
	MaxMessageSize: 8 << 20,
	MaxPartialSize: 24 << 20,
}

var (
	ErrMessageTooLarge = errors.New("rtmp: message exceeds size limit")
	ErrTooManyStreams  = errors.New("rtmp: too many chunk streams")
	ErrBufferLimit     = errors.New("rtmp: partial message buffer limit exceeded")
	ErrBadChunkSize    = errors.New("rtmp: invalid chunk size")
)

type chunkState struct {
	initialized bool
	timestamp   uint32 // absolute timestamp of the last message
	delta       uint32 // last timestamp delta (fmt1/fmt2)
	length      uint32
	msgType     uint8
	streamID    uint32
	extended    bool // the current/last header carried an extended timestamp

	partial []byte // incomplete message body
	pending bool   // a message is in progress
}

// ChunkReader reassembles messages from an RTMP chunk stream.
type ChunkReader struct {
	r         *bufio.Reader
	chunkSize uint32
	limits    Limits
	streams   map[uint32]*chunkState
	partial   int    // total bytes in partial buffers
	bytesRead uint64 // total bytes consumed, for acknowledgements
}

// NewChunkReader creates a reader with the default 128-byte chunk size.
func NewChunkReader(r *bufio.Reader, limits Limits) *ChunkReader {
	return &ChunkReader{r: r, chunkSize: defaultChunkSize, limits: limits, streams: map[uint32]*chunkState{}}
}

// SetChunkSize applies a peer's Set Chunk Size message.
func (cr *ChunkReader) SetChunkSize(n uint32) error {
	if n == 0 || n > maxChunkSize {
		return ErrBadChunkSize
	}
	cr.chunkSize = n
	return nil
}

// Abort discards a partially received message on csid.
func (cr *ChunkReader) Abort(csid uint32) {
	if st, ok := cr.streams[csid]; ok && st.pending {
		cr.partial -= len(st.partial)
		st.partial = nil
		st.pending = false
	}
}

// BytesRead reports the number of bytes consumed from the stream.
func (cr *ChunkReader) BytesRead() uint64 { return cr.bytesRead }

func (cr *ChunkReader) readFull(b []byte) error {
	n, err := io.ReadFull(cr.r, b)
	cr.bytesRead += uint64(n)
	return err
}

func (cr *ChunkReader) readByte() (byte, error) {
	b, err := cr.r.ReadByte()
	if err == nil {
		cr.bytesRead++
	}
	return b, err
}

// ReadMessage returns the next complete message.
func (cr *ChunkReader) ReadMessage() (*Message, error) {
	var hdr [11]byte
	for {
		b0, err := cr.readByte()
		if err != nil {
			return nil, err
		}
		format := b0 >> 6
		csid := uint32(b0 & 0x3F)
		switch csid {
		case 0:
			b1, err := cr.readByte()
			if err != nil {
				return nil, err
			}
			csid = 64 + uint32(b1)
		case 1:
			if err := cr.readFull(hdr[:2]); err != nil {
				return nil, err
			}
			csid = 64 + uint32(hdr[0]) + uint32(hdr[1])*256
		}

		st, ok := cr.streams[csid]
		if !ok {
			if len(cr.streams) >= maxCSIDs {
				return nil, ErrTooManyStreams
			}
			st = &chunkState{}
			cr.streams[csid] = st
		}
		if format != 0 && !st.initialized {
			return nil, fmt.Errorf("rtmp: chunk format %d on uninitialized csid %d", format, csid)
		}

		var tsField uint32
		switch format {
		case 0:
			if err := cr.readFull(hdr[:11]); err != nil {
				return nil, err
			}
			tsField = be24(hdr[0:3])
			st.length = be24(hdr[3:6])
			st.msgType = hdr[6]
			st.streamID = binary.LittleEndian.Uint32(hdr[7:11])
		case 1:
			if err := cr.readFull(hdr[:7]); err != nil {
				return nil, err
			}
			tsField = be24(hdr[0:3])
			st.length = be24(hdr[3:6])
			st.msgType = hdr[6]
		case 2:
			if err := cr.readFull(hdr[:3]); err != nil {
				return nil, err
			}
			tsField = be24(hdr[0:3])
		}

		if format != 3 {
			st.extended = tsField == extendedTSMarker
		}
		if st.extended {
			// Type 3 chunks repeat the extended timestamp when the governing
			// header used one (librtmp, FFmpeg and nginx-rtmp behaviour).
			if err := cr.readFull(hdr[:4]); err != nil {
				return nil, err
			}
			if format != 3 {
				tsField = binary.BigEndian.Uint32(hdr[:4])
			}
		}

		if format != 3 && st.pending {
			// A new header while a message is incomplete: the peer abandoned it.
			cr.partial -= len(st.partial)
			st.partial = nil
			st.pending = false
		}

		if !st.pending {
			// Start of a new message: establish its timestamp.
			switch format {
			case 0:
				st.timestamp = tsField
				st.delta = 0
			case 1, 2:
				st.delta = tsField
				st.timestamp += tsField
			case 3:
				st.timestamp += st.delta
			}
			st.initialized = true
			if int(st.length) > cr.limits.MaxMessageSize {
				return nil, ErrMessageTooLarge
			}
			st.pending = true
			st.partial = st.partial[:0]
		}

		remaining := int(st.length) - len(st.partial)
		n := remaining
		if n > int(cr.chunkSize) {
			n = int(cr.chunkSize)
		}
		if cr.partial+n > cr.limits.MaxPartialSize {
			return nil, ErrBufferLimit
		}
		start := len(st.partial)
		// Grow by received data only (never by the declared length) so a peer
		// cannot reserve memory it has not actually sent.
		st.partial = slices.Grow(st.partial, n)[:start+n]
		if err := cr.readFull(st.partial[start:]); err != nil {
			return nil, err
		}
		cr.partial += n

		if len(st.partial) == int(st.length) {
			body := st.partial
			cr.partial -= len(body)
			st.partial = nil
			st.pending = false
			return &Message{
				CSID:      csid,
				Type:      st.msgType,
				StreamID:  st.streamID,
				Timestamp: st.timestamp,
				Body:      body,
			}, nil
		}
	}
}

// ChunkWriter serializes messages into chunks. Every message starts with a
// type 0 header (absolute timestamp) followed by type 3 continuation chunks.
// It is not safe for concurrent use; Conn serializes access.
type ChunkWriter struct {
	w         *bufio.Writer
	chunkSize uint32
}

// NewChunkWriter creates a writer with the default 128-byte chunk size.
func NewChunkWriter(w *bufio.Writer) *ChunkWriter {
	return &ChunkWriter{w: w, chunkSize: defaultChunkSize}
}

// SetChunkSize changes the outgoing chunk size. The caller must send the
// corresponding Set Chunk Size message first.
func (cw *ChunkWriter) SetChunkSize(n uint32) error {
	if n == 0 || n > maxChunkSize {
		return ErrBadChunkSize
	}
	cw.chunkSize = n
	return nil
}

func (cw *ChunkWriter) writeBasicHeader(format byte, csid uint32) error {
	switch {
	case csid >= 2 && csid <= 63:
		return cw.w.WriteByte(format<<6 | byte(csid))
	case csid >= 64 && csid <= 319:
		_, err := cw.w.Write([]byte{format << 6, byte(csid - 64)})
		return err
	case csid >= 64 && csid <= 65599:
		v := csid - 64
		_, err := cw.w.Write([]byte{format<<6 | 1, byte(v), byte(v >> 8)})
		return err
	default:
		return fmt.Errorf("rtmp: invalid csid %d", csid)
	}
}

// WriteMessage writes m without flushing.
func (cw *ChunkWriter) WriteMessage(m *Message) error {
	if len(m.Body) > 0xFFFFFF {
		return ErrMessageTooLarge
	}
	extended := m.Timestamp >= extendedTSMarker
	if err := cw.writeBasicHeader(0, m.CSID); err != nil {
		return err
	}
	var hdr [11]byte
	if extended {
		putBE24(hdr[0:3], extendedTSMarker)
	} else {
		putBE24(hdr[0:3], m.Timestamp)
	}
	putBE24(hdr[3:6], uint32(len(m.Body)))
	hdr[6] = m.Type
	binary.LittleEndian.PutUint32(hdr[7:11], m.StreamID)
	if _, err := cw.w.Write(hdr[:]); err != nil {
		return err
	}
	var ext [4]byte
	binary.BigEndian.PutUint32(ext[:], m.Timestamp)
	if extended {
		if _, err := cw.w.Write(ext[:]); err != nil {
			return err
		}
	}
	body := m.Body
	for {
		n := len(body)
		if n > int(cw.chunkSize) {
			n = int(cw.chunkSize)
		}
		if _, err := cw.w.Write(body[:n]); err != nil {
			return err
		}
		body = body[n:]
		if len(body) == 0 {
			return nil
		}
		if err := cw.writeBasicHeader(3, m.CSID); err != nil {
			return err
		}
		if extended {
			if _, err := cw.w.Write(ext[:]); err != nil {
				return err
			}
		}
	}
}

// Flush flushes buffered chunks to the underlying writer.
func (cw *ChunkWriter) Flush() error { return cw.w.Flush() }

func be24(b []byte) uint32 { return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2]) }

func putBE24(b []byte, v uint32) {
	b[0] = byte(v >> 16)
	b[1] = byte(v >> 8)
	b[2] = byte(v)
}
