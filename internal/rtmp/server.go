package rtmp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/amf0"
)

// PublishRequest describes an incoming publish attempt. StreamKey and the
// query parts of App/TcURL are secrets and must never be logged.
type PublishRequest struct {
	App        string
	TcURL      string
	StreamKey  string // publish name, including any "?query"
	FlashVer   string // what the encoder calls itself in "connect" (OBS: "FMLE/3.0 (compatible; obs-studio/33.0.3)")
	RemoteAddr net.Addr
}

// ErrUnpublished is returned by ReadMedia when the peer ends the stream
// cleanly (FCUnpublish/deleteStream/closeStream).
var ErrUnpublished = errors.New("rtmp: peer unpublished")

// ErrRejected is returned when the authorizer denies a publish.
var ErrRejected = errors.New("rtmp: publish rejected")

// ServerConn is the server side of an ingest connection.
type ServerConn struct {
	*Conn
	streamID uint32
	control  []string // the last control messages, see LastControl
}

// ServerOptions configure an accepted ingest connection.
type ServerOptions struct {
	Limits           Limits
	HandshakeTimeout time.Duration // bounds handshake + publish negotiation
}

// Accept performs the server handshake on nc.
func Accept(nc net.Conn, opts ServerOptions) (*ServerConn, error) {
	if opts.Limits.MaxMessageSize == 0 {
		opts.Limits = DefaultLimits
	}
	if opts.HandshakeTimeout > 0 {
		_ = nc.SetDeadline(time.Now().Add(opts.HandshakeTimeout))
	}
	c := newConn(nc, opts.Limits)
	if err := serverHandshake(c.br, nc, time.Now()); err != nil {
		return nil, fmt.Errorf("rtmp: handshake: %w", err)
	}
	return &ServerConn{Conn: c}, nil
}

// AwaitPublish runs the command exchange until the client issues publish.
// authorize is called exactly once with the request; returning an error
// rejects the publish and closes the negotiation with ErrRejected.
func (s *ServerConn) AwaitPublish(ctx context.Context, authorize func(PublishRequest) error) (PublishRequest, error) {
	var req PublishRequest
	req.RemoteAddr = s.nc.RemoteAddr()
	connected := false
	for {
		if err := ctx.Err(); err != nil {
			return req, err
		}
		m, err := s.ReadMessage()
		if err != nil {
			return req, err
		}
		if m.Type != TypeCommandAMF0 && m.Type != TypeCommandAMF3 {
			continue // ignore stray data before publish
		}
		name, txn, args, err := ParseCommand(m)
		if err != nil {
			return req, err
		}
		switch name {
		case "connect":
			if connected {
				return req, errors.New("rtmp: duplicate connect")
			}
			if len(args) > 0 {
				if obj, ok := args[0].(amf0.Object); ok {
					req.App, _ = obj.Get("app").(string)
					req.TcURL, _ = obj.Get("tcUrl").(string)
					req.FlashVer, _ = obj.Get("flashVer").(string)
				}
			}
			if err := s.writeWindowAckSize(2_500_000); err != nil {
				return req, err
			}
			if err := s.writeSetPeerBandwidth(2_500_000, 2); err != nil {
				return req, err
			}
			if err := s.setOutgoingChunkSize(outgoingChunkSize); err != nil {
				return req, err
			}
			if err := s.WriteCommand(0, "_result", txn,
				amf0.Object{{Key: "fmsVer", Value: "FMS/3,0,1,123"}, {Key: "capabilities", Value: 31.0}},
				amf0.Object{
					{Key: "level", Value: "status"},
					{Key: "code", Value: "NetConnection.Connect.Success"},
					{Key: "description", Value: "Connection succeeded."},
					{Key: "objectEncoding", Value: 0.0},
				}); err != nil {
				return req, err
			}
			connected = true
		case "releaseStream", "FCPublish":
			if !connected {
				return req, errors.New("rtmp: command before connect")
			}
			if txn != 0 {
				if err := s.WriteCommand(0, "_result", txn, nil, amf0.Undefined{}); err != nil {
					return req, err
				}
			}
		case "createStream":
			if !connected {
				return req, errors.New("rtmp: command before connect")
			}
			s.streamID = 1
			if err := s.WriteCommand(0, "_result", txn, nil, float64(s.streamID)); err != nil {
				return req, err
			}
		case "publish":
			if !connected || s.streamID == 0 {
				return req, errors.New("rtmp: publish before createStream")
			}
			if len(args) >= 2 {
				req.StreamKey, _ = args[1].(string)
			}
			if err := authorize(req); err != nil {
				_ = s.WriteCommand(m.StreamID, "onStatus", 0.0, nil, amf0.Object{
					{Key: "level", Value: "error"},
					{Key: "code", Value: "NetStream.Publish.BadName"},
					{Key: "description", Value: "Publish rejected."},
				})
				return req, ErrRejected
			}
			if err := s.writeUserControl(ucStreamBegin, s.streamID); err != nil {
				return req, err
			}
			if err := s.WriteCommand(m.StreamID, "onStatus", 0.0, nil, amf0.Object{
				{Key: "level", Value: "status"},
				{Key: "code", Value: "NetStream.Publish.Start"},
				{Key: "description", Value: "Publishing."},
			}); err != nil {
				return req, err
			}
			_ = s.nc.SetDeadline(time.Time{})
			return req, nil
		default:
			// Unknown commands (e.g. _checkbw) get an empty result if they
			// expect one, which keeps common encoders happy.
			if txn != 0 {
				if err := s.WriteCommand(0, "_result", txn, nil, amf0.Undefined{}); err != nil {
					return req, err
				}
			}
		}
	}
}

// LastControl lists the last few messages a publishing client sent that were not video, audio or
// data (commands such as FCUnpublish, and anything else), oldest first. It is for the log, to
// see what an encoder says when it stops.
func (s *ServerConn) LastControl() []string { return append([]string(nil), s.control...) }

func (s *ServerConn) noteControl(what string) {
	if len(s.control) == 8 {
		s.control = s.control[1:]
	}
	s.control = append(s.control, what)
}

// ReadMedia returns the next audio, video or data message from a publishing
// client. It returns ErrUnpublished when the client ends the stream.
func (s *ServerConn) ReadMedia() (*Message, error) {
	for {
		m, err := s.ReadMessage()
		if err != nil {
			return nil, err
		}
		if m.Type != TypeAudio && m.Type != TypeVideo && m.Type != TypeDataAMF0 && m.Type != TypeDataAMF3 && m.Type != TypeCommandAMF0 && m.Type != TypeCommandAMF3 {
			s.noteControl("type " + strconv.Itoa(int(m.Type)))
		}
		switch m.Type {
		case TypeAudio, TypeVideo, TypeDataAMF0:
			return m, nil
		case TypeDataAMF3:
			if len(m.Body) > 0 {
				m.Body = m.Body[1:]
				m.Type = TypeDataAMF0
				return m, nil
			}
		case TypeCommandAMF0, TypeCommandAMF3:
			name, _, _, err := ParseCommand(m)
			if err != nil {
				return nil, err
			}
			s.noteControl(name)
			switch name {
			case "FCUnpublish", "deleteStream", "closeStream":
				return nil, ErrUnpublished
			}
		}
	}
}

// SplitStreamKey separates a publish name into the key and its raw query.
func SplitStreamKey(name string) (key, query string) {
	key, query, _ = strings.Cut(name, "?")
	return key, query
}
