package rtmp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"
)

func TestChunkRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	bw := bufio.NewWriter(&buf)
	w := NewChunkWriter(bw)
	if err := w.SetChunkSize(100); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte{0xAB}, 1000)
	msgs := []*Message{
		{CSID: 6, Type: TypeVideo, StreamID: 1, Timestamp: 17, Body: big},
		{CSID: 4, Type: TypeAudio, StreamID: 1, Timestamp: 21, Body: []byte{1, 2, 3}},
		// Beyond 0xFFFFFF ms (~4.66 h): extended timestamps, multi-chunk.
		{CSID: 6, Type: TypeVideo, StreamID: 1, Timestamp: 0x01000005, Body: big},
		{CSID: 400, Type: TypeVideo, StreamID: 1, Timestamp: 0xFFFFFFFF, Body: big[:250]},
	}
	for _, m := range msgs {
		if err := w.WriteMessage(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	r := NewChunkReader(bufio.NewReader(&buf), DefaultLimits)
	if err := r.SetChunkSize(100); err != nil {
		t.Fatal(err)
	}
	for i, want := range msgs {
		got, err := r.ReadMessage()
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		if got.CSID != want.CSID || got.Type != want.Type || got.StreamID != want.StreamID ||
			got.Timestamp != want.Timestamp || !bytes.Equal(got.Body, want.Body) {
			t.Fatalf("message %d mismatch: got ts=%d len=%d", i, got.Timestamp, len(got.Body))
		}
	}
}

// TestChunkDeltaHeaders feeds hand-built type 1/2/3 headers as produced by
// librtmp-style senders.
func TestChunkDeltaHeaders(t *testing.T) {
	raw := []byte{
		// fmt0 csid 4: ts=1000, len=2, type 8, stream 1
		0x04, 0x00, 0x03, 0xE8, 0x00, 0x00, 0x02, 0x08, 0x01, 0x00, 0x00, 0x00, 0xA1, 0xA2,
		// fmt1 csid 4: delta=21, len=1, type 8
		0x44, 0x00, 0x00, 0x15, 0x00, 0x00, 0x01, 0x08, 0xB1,
		// fmt2 csid 4: delta=22
		0x84, 0x00, 0x00, 0x16, 0xC1,
		// fmt3 csid 4: new message, repeats delta 22
		0xC4, 0xD1,
	}
	r := NewChunkReader(bufio.NewReader(bytes.NewReader(raw)), DefaultLimits)
	wantTS := []uint32{1000, 1021, 1043, 1065}
	for i, ts := range wantTS {
		m, err := r.ReadMessage()
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		if m.Timestamp != ts {
			t.Fatalf("message %d: ts %d want %d", i, m.Timestamp, ts)
		}
	}
}

func TestChunkLimits(t *testing.T) {
	// Declared length beyond MaxMessageSize must be rejected before reading.
	raw := []byte{0x06, 0, 0, 0, 0x7F, 0xFF, 0xFF, 0x09, 1, 0, 0, 0}
	r := NewChunkReader(bufio.NewReader(bytes.NewReader(raw)), Limits{MaxMessageSize: 1024, MaxPartialSize: 4096})
	if _, err := r.ReadMessage(); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("expected ErrMessageTooLarge, got %v", err)
	}
}

func TestPublishFlow(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	type result struct {
		req  PublishRequest
		msgs []*Message
		err  error
	}
	done := make(chan result, 1)
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			done <- result{err: err}
			return
		}
		defer nc.Close()
		sc, err := Accept(nc, ServerOptions{HandshakeTimeout: 5 * time.Second})
		if err != nil {
			done <- result{err: err}
			return
		}
		req, err := sc.AwaitPublish(context.Background(), func(r PublishRequest) error {
			if r.StreamKey != "synthetic-key?clientConfigId=test" {
				return errors.New("bad key")
			}
			return nil
		})
		if err != nil {
			done <- result{err: err}
			return
		}
		var msgs []*Message
		for {
			m, err := sc.ReadMedia()
			if err != nil {
				done <- result{req: req, msgs: msgs, err: err}
				return
			}
			msgs = append(msgs, m)
		}
	}()

	cc, err := DialPublish(context.Background(), PublishOptions{
		ServerURL:  "rtmp://" + ln.Addr().String() + "/app",
		StreamKey:  "synthetic-key?clientConfigId=test",
		FourCCList: []string{"hvc1", "mp4a"},
		Timeout:    5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte{7}, 10000)
	for i := 0; i < 5; i++ {
		if err := cc.WriteMedia(TypeVideo, uint32(i*17), payload); err != nil {
			t.Fatal(err)
		}
	}
	cc.Close()
	res := <-done
	if !errors.Is(res.err, ErrUnpublished) {
		t.Fatalf("expected clean unpublish, got %v", res.err)
	}
	if res.req.App != "app" || len(res.msgs) != 5 || res.msgs[4].Timestamp != 68 || !bytes.Equal(res.msgs[0].Body, payload) {
		t.Fatalf("unexpected result: app=%q msgs=%d", res.req.App, len(res.msgs))
	}
}

func TestParseEndpointRejectsSecrets(t *testing.T) {
	for _, bad := range []string{
		"rtmp://user:pass@example.invalid/app",
		"rtmp://example.invalid/app?key=x",
		"http://example.invalid/app",
		"rtmp://example.invalid/",
	} {
		if _, err := ParseEndpoint(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
	ep, err := ParseEndpoint("rtmps://ingest.example.invalid/app")
	if err != nil || ep.Addr != "ingest.example.invalid:443" || ep.App != "app" {
		t.Fatalf("unexpected %+v %v", ep, err)
	}
}

func FuzzChunkReader(f *testing.F) {
	f.Add([]byte{0x04, 0x00, 0x03, 0xE8, 0x00, 0x00, 0x02, 0x08, 0x01, 0x00, 0x00, 0x00, 0xA1, 0xA2})
	f.Fuzz(func(t *testing.T, b []byte) {
		r := NewChunkReader(bufio.NewReader(bytes.NewReader(b)), Limits{MaxMessageSize: 1 << 16, MaxPartialSize: 1 << 17})
		for i := 0; i < 64; i++ {
			if _, err := r.ReadMessage(); err != nil {
				return
			}
		}
	})
}

// TestPublishOverTLS exercises the rtmps:// path (Twitch ingest uses RTMPS)
// against a local TLS server with a throwaway self-signed certificate.
func TestPublishOverTLS(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		MinVersion:   tls.VersionTLS12,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan error, 4)
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer nc.Close()
				sc, err := Accept(nc, ServerOptions{HandshakeTimeout: 5 * time.Second})
				if err != nil {
					got <- err
					return
				}
				if _, err := sc.AwaitPublish(context.Background(), func(PublishRequest) error { return nil }); err != nil {
					got <- err
					return
				}
				_, err = sc.ReadMedia()
				got <- err
			}()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	opts := PublishOptions{ServerURL: "rtmps://127.0.0.1:" + port + "/app", StreamKey: "synthetic", Timeout: 5 * time.Second}

	// Untrusted certificate must be refused.
	if _, err := DialPublish(context.Background(), opts); err == nil {
		t.Fatal("expected certificate verification failure")
	}
	<-got

	opts.TLSConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	cc, err := DialPublish(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	if err := cc.WriteMedia(TypeVideo, 0, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	if err := <-got; err != nil {
		t.Fatalf("server side: %v", err)
	}
}
