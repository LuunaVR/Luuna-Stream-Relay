package rtmp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/amf0"
)

// PublishOptions configure an outgoing publisher connection.
type PublishOptions struct {
	// ServerURL is rtmp://host[:port]/app or rtmps://host[:port]/app.
	// It must not contain the stream key.
	ServerURL string
	// StreamKey is the publish name, including any query string. Secret.
	StreamKey string
	// TLSConfig is used for rtmps; nil uses system roots with ServerName set.
	TLSConfig *tls.Config
	// FourCCList is advertised in connect (Enhanced RTMP). Optional.
	FourCCList []string
	// Timeout bounds dial + negotiation.
	Timeout time.Duration
	// WriteTimeout bounds each media write once publishing.
	WriteTimeout time.Duration
	// SendBuffer is the TCP send buffer in bytes (default 256 KiB). A large
	// operating-system buffer hides congestion: the relay would believe data
	// was sent while seconds of video sat in the kernel. Small enough to expose
	// a stalled path within a fraction of a second, large enough for the
	// bandwidth-delay product of a 10 Mbps path with a few hundred ms of delay.
	SendBuffer int
	Limits     Limits
	// Dialer overrides the network dialer (tests, network simulation).
	Dialer func(ctx context.Context, network, addr string) (net.Conn, error)
}

// ClientConn is a publishing client connection.
type ClientConn struct {
	*Conn
	streamID uint32
	key      string

	done    chan struct{}
	errOnce sync.Once
	err     error
}

// Endpoint is a parsed, key-free RTMP server URL.
type Endpoint struct {
	Scheme string // "rtmp" or "rtmps"
	Host   string // host without port
	Addr   string // host:port
	App    string
	TcURL  string
}

// ParseEndpoint validates and splits an RTMP server URL.
func ParseEndpoint(raw string) (Endpoint, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Endpoint{}, errors.New("rtmp: invalid server URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Endpoint{}, errors.New("rtmp: server URL must not contain credentials, query or fragment")
	}
	var port string
	switch u.Scheme {
	case "rtmp":
		port = "1935"
	case "rtmps":
		port = "443"
	default:
		return Endpoint{}, fmt.Errorf("rtmp: unsupported scheme %q", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return Endpoint{}, errors.New("rtmp: missing host")
	}
	if p := u.Port(); p != "" {
		port = p
	}
	app := strings.Trim(u.Path, "/")
	if app == "" {
		return Endpoint{}, errors.New("rtmp: missing application name")
	}
	return Endpoint{
		Scheme: u.Scheme,
		Host:   host,
		Addr:   net.JoinHostPort(host, port),
		App:    app,
		TcURL:  u.Scheme + "://" + net.JoinHostPort(host, port) + "/" + app,
	}, nil
}

// DialPublish connects, negotiates and starts publishing.
func DialPublish(ctx context.Context, opts PublishOptions) (*ClientConn, error) {
	ep, err := ParseEndpoint(opts.ServerURL)
	if err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Second
	}
	if opts.Limits.MaxMessageSize == 0 {
		opts.Limits = DefaultLimits
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	dial := opts.Dialer
	if dial == nil {
		d := &net.Dialer{KeepAlive: 15 * time.Second}
		dial = d.DialContext
	}
	nc, err := dial(ctx, "tcp", ep.Addr)
	if err != nil {
		return nil, fmt.Errorf("rtmp: dial: %w", err)
	}
	if tc, ok := nc.(*net.TCPConn); ok {
		sb := opts.SendBuffer
		if sb == 0 {
			sb = 256 << 10
		}
		_ = tc.SetWriteBuffer(sb)
	}
	if ep.Scheme == "rtmps" {
		cfg := opts.TLSConfig
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			cfg = cfg.Clone()
		}
		if cfg.ServerName == "" {
			cfg.ServerName = ep.Host
		}
		tc := tls.Client(nc, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			nc.Close()
			return nil, fmt.Errorf("rtmp: tls: %w", err)
		}
		nc = tc
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = nc.SetDeadline(dl)
	}

	c := &ClientConn{Conn: newConn(nc, opts.Limits), key: opts.StreamKey, done: make(chan struct{})}
	if err := c.negotiate(ep, opts); err != nil {
		nc.Close()
		return nil, err
	}
	_ = nc.SetDeadline(time.Time{})
	c.SetWriteTimeout(opts.WriteTimeout)
	go c.readLoop()
	return c, nil
}

func (c *ClientConn) negotiate(ep Endpoint, opts PublishOptions) error {
	if err := clientHandshake(c.br, c.nc, time.Now()); err != nil {
		return fmt.Errorf("rtmp: handshake: %w", err)
	}
	if err := c.setOutgoingChunkSize(outgoingChunkSize); err != nil {
		return err
	}
	connectObj := amf0.Object{
		{Key: "app", Value: ep.App},
		{Key: "type", Value: "nonprivate"},
		{Key: "flashVer", Value: "FMLE/3.0 (compatible; FMSc/1.0)"},
		{Key: "tcUrl", Value: ep.TcURL},
	}
	if len(opts.FourCCList) > 0 {
		arr := make(amf0.StrictArray, len(opts.FourCCList))
		for i, f := range opts.FourCCList {
			arr[i] = f
		}
		connectObj = append(connectObj, amf0.Property{Key: "fourCcList", Value: arr})
	}
	if err := c.WriteCommand(0, "connect", 1.0, connectObj); err != nil {
		return err
	}
	if _, err := c.awaitResult(1); err != nil {
		return fmt.Errorf("rtmp: connect: %w", err)
	}
	if err := c.WriteCommand(0, "releaseStream", 2.0, nil, c.key); err != nil {
		return err
	}
	if err := c.WriteCommand(0, "FCPublish", 3.0, nil, c.key); err != nil {
		return err
	}
	if err := c.WriteCommand(0, "createStream", 4.0, nil); err != nil {
		return err
	}
	args, err := c.awaitResult(4)
	if err != nil {
		return fmt.Errorf("rtmp: createStream: %w", err)
	}
	if len(args) < 2 {
		return errors.New("rtmp: createStream: missing stream id")
	}
	sid, ok := args[1].(float64)
	if !ok || sid < 1 || sid > 1<<24 {
		return errors.New("rtmp: createStream: invalid stream id")
	}
	c.streamID = uint32(sid)
	if err := c.WriteCommand(c.streamID, "publish", 5.0, nil, c.key, "live"); err != nil {
		return err
	}
	for {
		m, err := c.ReadMessage()
		if err != nil {
			return err
		}
		if m.Type != TypeCommandAMF0 && m.Type != TypeCommandAMF3 {
			continue
		}
		name, _, args, err := ParseCommand(m)
		if err != nil {
			return err
		}
		if name != "onStatus" {
			continue
		}
		code := statusCode(args)
		switch {
		case code == "NetStream.Publish.Start":
			return nil
		case strings.Contains(code, "Error") || strings.Contains(code, "BadName") ||
			strings.Contains(code, "Failed") || strings.Contains(code, "Rejected"):
			return fmt.Errorf("rtmp: publish refused: %s", sanitizeCode(code))
		}
	}
}

// awaitResult waits for _result/_error for txn, ignoring other messages.
func (c *ClientConn) awaitResult(txn float64) ([]any, error) {
	for {
		m, err := c.ReadMessage()
		if err != nil {
			return nil, err
		}
		if m.Type != TypeCommandAMF0 && m.Type != TypeCommandAMF3 {
			continue
		}
		name, t, args, err := ParseCommand(m)
		if err != nil {
			return nil, err
		}
		if t != txn {
			continue
		}
		switch name {
		case "_result":
			return args, nil
		case "_error":
			return nil, fmt.Errorf("server error: %s", sanitizeCode(statusCode(args)))
		}
	}
}

func statusCode(args []any) string {
	for _, a := range args {
		if obj, ok := a.(amf0.Object); ok {
			if code, ok := obj.Get("code").(string); ok {
				return code
			}
		}
	}
	return ""
}

// sanitizeCode keeps status codes printable and short; servers could echo
// request data (including keys) in free-form descriptions, so only the
// dotted code identifier is ever surfaced.
func sanitizeCode(code string) string {
	if len(code) > 64 {
		code = code[:64]
	}
	return strings.Map(func(r rune) rune {
		if r == '.' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, code)
}

func (c *ClientConn) readLoop() {
	for {
		m, err := c.ReadMessage()
		if err != nil {
			c.fail(err)
			return
		}
		if m.Type != TypeCommandAMF0 && m.Type != TypeCommandAMF3 {
			continue
		}
		name, _, args, err := ParseCommand(m)
		if err != nil {
			continue
		}
		if name == "onStatus" {
			code := statusCode(args)
			if strings.Contains(code, "Error") || strings.Contains(code, "Failed") ||
				code == "NetStream.Publish.BadName" || code == "NetStream.Unpublish.Success" {
				c.fail(fmt.Errorf("rtmp: server status %s", sanitizeCode(code)))
				return
			}
		}
	}
}

func (c *ClientConn) fail(err error) {
	c.errOnce.Do(func() {
		c.err = err
		close(c.done)
		c.nc.Close()
	})
}

// Done is closed when the connection fails or is closed.
func (c *ClientConn) Done() <-chan struct{} { return c.done }

// Err returns the reason the connection ended, if it has.
func (c *ClientConn) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// WriteMedia sends an audio, video or data message on the publish stream.
func (c *ClientConn) WriteMedia(msgType uint8, timestamp uint32, body []byte) error {
	csid := uint32(CSIDData)
	switch msgType {
	case TypeAudio:
		csid = CSIDAudio
	case TypeVideo:
		csid = CSIDVideo
	}
	err := c.WriteMessage(&Message{CSID: csid, Type: msgType, StreamID: c.streamID, Timestamp: timestamp, Body: body})
	if err != nil {
		c.fail(err)
	}
	return err
}

// Close ends the publish cleanly (best effort) and closes the connection.
func (c *ClientConn) Close() error {
	if c.Err() == nil {
		c.SetWriteTimeout(2 * time.Second)
		_ = c.WriteCommand(0, "FCUnpublish", 6.0, nil, c.key)
		_ = c.WriteCommand(0, "deleteStream", 7.0, nil, float64(c.streamID))
	}
	c.fail(errors.New("rtmp: closed"))
	return nil
}
