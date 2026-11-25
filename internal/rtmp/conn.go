package rtmp

import (
	"bufio"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/amf0"
)

// User control event types.
const (
	ucStreamBegin  = 0
	ucPingRequest  = 6
	ucPingResponse = 7
)

// outgoingChunkSize is announced to every peer after the handshake.
const outgoingChunkSize = 4096

// Conn is an RTMP connection after a successful handshake. Reads must be
// performed by a single goroutine; writes are serialized internally.
type Conn struct {
	nc     net.Conn
	br     *bufio.Reader
	reader *ChunkReader

	wmu    sync.Mutex
	bw     *bufio.Writer
	writer *ChunkWriter

	ackWindow uint32
	lastAck   uint64

	writeTimeout time.Duration // bounds each write+flush; zero disables
}

func newConn(nc net.Conn, limits Limits) *Conn {
	br := bufio.NewReaderSize(nc, 64<<10)
	bw := bufio.NewWriterSize(nc, 64<<10)
	return &Conn{
		nc:     nc,
		br:     br,
		reader: NewChunkReader(br, limits),
		bw:     bw,
		writer: NewChunkWriter(bw),
	}
}

// SetWriteTimeout bounds each subsequent write+flush; zero disables.
func (c *Conn) SetWriteTimeout(d time.Duration) {
	c.wmu.Lock()
	c.writeTimeout = d
	c.wmu.Unlock()
}

// NetConn exposes the underlying connection (for deadlines and addresses).
func (c *Conn) NetConn() net.Conn { return c.nc }

// Close closes the underlying connection.
func (c *Conn) Close() error { return c.nc.Close() }

// WriteMessage writes and flushes one message.
func (c *Conn) WriteMessage(m *Message) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.writeTimeout > 0 {
		_ = c.nc.SetWriteDeadline(time.Now().Add(c.writeTimeout))
	}
	if err := c.writer.WriteMessage(m); err != nil {
		return err
	}
	return c.writer.Flush()
}

func (c *Conn) setOutgoingChunkSize(n uint32) error {
	body := make([]byte, 4)
	binary.BigEndian.PutUint32(body, n)
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.writer.WriteMessage(&Message{CSID: CSIDControl, Type: TypeSetChunkSize, Body: body}); err != nil {
		return err
	}
	if err := c.writer.Flush(); err != nil {
		return err
	}
	return c.writer.SetChunkSize(n)
}

func (c *Conn) writeControl(msgType uint8, body []byte) error {
	return c.WriteMessage(&Message{CSID: CSIDControl, Type: msgType, Body: body})
}

func (c *Conn) writeWindowAckSize(n uint32) error {
	return c.writeControl(TypeWindowAckSize, binary.BigEndian.AppendUint32(nil, n))
}

func (c *Conn) writeSetPeerBandwidth(n uint32, limitType byte) error {
	return c.writeControl(TypeSetPeerBandwidth, append(binary.BigEndian.AppendUint32(nil, n), limitType))
}

func (c *Conn) writeUserControl(event uint16, data uint32) error {
	body := binary.BigEndian.AppendUint16(nil, event)
	body = binary.BigEndian.AppendUint32(body, data)
	return c.writeControl(TypeUserControl, body)
}

// WriteCommand writes an AMF0 command message.
func (c *Conn) WriteCommand(streamID uint32, values ...any) error {
	body, err := amf0.Encode(nil, values...)
	if err != nil {
		return err
	}
	return c.WriteMessage(&Message{CSID: CSIDCommand, Type: TypeCommandAMF0, StreamID: streamID, Body: body})
}

var errShortControl = errors.New("rtmp: short protocol control message")

// ReadMessage returns the next non-control message. Protocol control
// messages are handled internally (chunk size, acknowledgements, pings).
func (c *Conn) ReadMessage() (*Message, error) {
	for {
		m, err := c.reader.ReadMessage()
		if err != nil {
			return nil, err
		}
		if err := c.maybeAck(); err != nil {
			return nil, err
		}
		switch m.Type {
		case TypeSetChunkSize:
			if len(m.Body) < 4 {
				return nil, errShortControl
			}
			if err := c.reader.SetChunkSize(binary.BigEndian.Uint32(m.Body) & 0x7FFFFFFF); err != nil {
				return nil, err
			}
		case TypeAbort:
			if len(m.Body) < 4 {
				return nil, errShortControl
			}
			c.reader.Abort(binary.BigEndian.Uint32(m.Body))
		case TypeAck, TypeSetPeerBandwidth:
			// Informational for our purposes.
		case TypeWindowAckSize:
			if len(m.Body) < 4 {
				return nil, errShortControl
			}
			c.ackWindow = binary.BigEndian.Uint32(m.Body)
		case TypeUserControl:
			if len(m.Body) >= 6 && binary.BigEndian.Uint16(m.Body) == ucPingRequest {
				if err := c.writeUserControl(ucPingResponse, binary.BigEndian.Uint32(m.Body[2:6])); err != nil {
					return nil, err
				}
			}
		default:
			return m, nil
		}
	}
}

func (c *Conn) maybeAck() error {
	if c.ackWindow == 0 {
		return nil
	}
	read := c.reader.BytesRead()
	if read-c.lastAck < uint64(c.ackWindow) {
		return nil
	}
	c.lastAck = read
	return c.writeControl(TypeAck, binary.BigEndian.AppendUint32(nil, uint32(read)))
}

// ParseCommand decodes an AMF0 (or AMF3-wrapped AMF0) command message into
// its name, transaction ID and remaining arguments.
func ParseCommand(m *Message) (name string, txn float64, args []any, err error) {
	body := m.Body
	if m.Type == TypeCommandAMF3 {
		if len(body) == 0 {
			return "", 0, nil, errors.New("rtmp: empty AMF3 command")
		}
		body = body[1:]
	}
	vals, err := amf0.DecodeAll(body)
	if err != nil {
		return "", 0, nil, err
	}
	if len(vals) < 2 {
		return "", 0, nil, errors.New("rtmp: malformed command")
	}
	name, ok := vals[0].(string)
	if !ok {
		return "", 0, nil, errors.New("rtmp: command name is not a string")
	}
	txn, _ = vals[1].(float64)
	return name, txn, vals[2:], nil
}
