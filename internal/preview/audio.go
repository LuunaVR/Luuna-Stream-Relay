package preview

import (
	"errors"
	"net"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// The sound of a preview. The picture goes into FFmpeg on its standard input; the sound, raw
// AAC frames from the stream, goes in as ADTS over a connection to a port that listens on the
// loopback address for that one connection (a second pipe is not the same on every platform).
// FFmpeg copies it into the same fragmented MP4 as the 480p picture: nothing is decoded or
// encoded for the sound, so it costs next to nothing.

// adtsHeader returns the seven-byte ADTS header of an AAC-LC frame of n bytes, from the
// stream's AudioSpecificConfig.
func adtsHeader(asc []byte, n int) ([7]byte, error) {
	var h [7]byte
	if len(asc) < 2 {
		return h, errors.New("preview: no audio configuration")
	}
	objType := int(asc[0] >> 3)
	freqIdx := int(asc[0]&7)<<1 | int(asc[1]>>7)
	channels := int(asc[1]>>3) & 0xf
	if objType < 1 || objType > 4 || freqIdx > 12 || channels < 1 || channels > 7 {
		return h, errors.New("preview: this audio configuration cannot be put in ADTS")
	}
	total := n + 7
	if total >= 1<<13 {
		return h, errors.New("preview: an audio frame is too large")
	}
	h[0] = 0xff
	h[1] = 0xf1 // MPEG-4, layer 0, no CRC
	h[2] = byte(objType-1)<<6 | byte(freqIdx)<<2 | byte(channels>>2)&1
	h[3] = byte(channels&3)<<6 | byte(total>>11)&3
	h[4] = byte(total >> 3)
	h[5] = byte(total&7)<<5 | 0x1f
	h[6] = 0xfc
	return h, nil
}

// audioFeed listens on the loopback address and sends the feed's sound to the first connection.
type audioFeed struct {
	ln net.Listener
}

func newAudioFeed() (*audioFeed, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return &audioFeed{ln: ln}, nil
}

// url is where FFmpeg reads the sound from.
func (a *audioFeed) url() string { return "tcp://" + a.ln.Addr().String() }

func (a *audioFeed) close() { _ = a.ln.Close() }

// serve waits for FFmpeg to connect, then writes the sound until the feed ends or stopped is
// closed. A connection that does not come from this machine is refused.
func (a *audioFeed) serve(feed *relay.PreviewFeed, stopped <-chan struct{}) {
	defer a.close()
	if tl, ok := a.ln.(*net.TCPListener); ok {
		_ = tl.SetDeadline(time.Now().Add(20 * time.Second))
	}
	var conn net.Conn
	for {
		c, err := a.ln.Accept()
		if err != nil {
			return
		}
		if ta, ok := c.RemoteAddr().(*net.TCPAddr); ok && ta.IP.IsLoopback() {
			conn = c
			break
		}
		_ = c.Close()
	}
	defer conn.Close()
	go func() { // FFmpeg only reads; when it goes, so does the connection
		select {
		case <-stopped:
			_ = conn.Close()
		case <-feed.Done():
		}
	}()
	asc := feed.Stream.AudioConfig
	for {
		select {
		case fr := <-feed.Audio:
			h, err := adtsHeader(asc, len(fr.Payload))
			if err != nil {
				return
			}
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := conn.Write(append(h[:], fr.Payload...)); err != nil {
				return
			}
		case <-feed.Done():
			return
		case <-stopped:
			return
		}
	}
}
