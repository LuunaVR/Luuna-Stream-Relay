package ingest

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/certreload"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/devcert"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/synth"
)

func TestIngestAuthAndPublish(t *testing.T) {
	ch := relay.NewChannel("a", relay.Config{})
	defer ch.Close()
	other := relay.NewChannel("b", relay.Config{})
	defer other.Close()
	keyA := "synthetic-relay-key-a"
	keyB := "synthetic-relay-key-b"
	srv := NewServer([]Credential{
		{KeySHA256: sha256.Sum256([]byte(keyA)), Channel: ch},
		{KeySHA256: sha256.Sum256([]byte(keyB)), Channel: other},
	}, Options{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go srv.Serve(ln)
	url := "rtmp://" + ln.Addr().String() + "/app"

	// Wrong key is rejected.
	if _, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: url, StreamKey: "wrong", Timeout: 3 * time.Second}); err == nil {
		t.Fatal("expected rejection for wrong key")
	}

	// Correct key reaches channel a only (tenant isolation). OBS may append
	// query parameters (e.g. clientConfigId); they are ignored for auth.
	cc, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: url, StreamKey: keyA + "?clientConfigId=x", Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	g, _ := synth.New(synth.Defaults(), 0)
	for _, m := range g.Headers() {
		if err := cc.WriteMedia(m.Type, m.TS, m.Body); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		for _, m := range g.Next() {
			if err := cc.WriteMedia(m.Type, m.TS, m.Body); err != nil {
				t.Fatal(err)
			}
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		st, _ := ch.Status()
		if st.InputConnected && len(st.Tracks) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("channel a did not receive input: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st, _ := other.Status(); st.InputConnected {
		t.Fatal("input leaked into another tenant's channel")
	}
}

func TestFailLimiter(t *testing.T) {
	l := newFailLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if l.blocked("192.0.2.1") {
			t.Fatal("blocked too early")
		}
		l.fail("192.0.2.1")
	}
	if !l.blocked("192.0.2.1") {
		t.Fatal("expected block after repeated failures")
	}
	if l.blocked("192.0.2.2") {
		t.Fatal("other addresses must not be affected")
	}
}

// TestIngestOverRTMPS publishes over TLS with a certificate served by the
// reloader, as a deployed relay behind rtmps does.
func TestIngestOverRTMPS(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, err := devcert.Write(dir, []string{"localhost", "127.0.0.1"}, 30)
	if err != nil {
		t.Fatal(err)
	}
	ch := relay.NewChannel("tls", relay.Config{})
	defer ch.Close()
	key := "synthetic-relay-key-tls"
	srv := NewServer([]Credential{{KeySHA256: sha256.Sum256([]byte(key)), Channel: ch}}, Options{})
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := tls.NewListener(raw, certreload.New(certFile, keyFile).ServerConfig())
	defer ln.Close()
	go srv.Serve(ln)

	pem, _ := os.ReadFile(certFile)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	url := "rtmps://" + raw.Addr().String() + "/app"
	cc, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: url, StreamKey: key, Timeout: 5 * time.Second, TLSConfig: &tls.Config{RootCAs: pool}})
	if err != nil {
		t.Fatalf("rtmps publish: %v", err)
	}
	defer cc.Close()
	g, _ := synth.New(synth.Defaults(), 0)
	for _, m := range g.Headers() {
		if err := cc.WriteMedia(m.Type, m.TS, m.Body); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		for _, m := range g.Next() {
			if err := cc.WriteMedia(m.Type, m.TS, m.Body); err != nil {
				t.Fatal(err)
			}
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		if st, _ := ch.Status(); st.InputConnected && len(st.Tracks) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no input arrived over rtmps")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Plain RTMP to the TLS port is refused, and an untrusted client is refused.
	if _, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: "rtmp://" + raw.Addr().String() + "/app", StreamKey: key, Timeout: 2 * time.Second}); err == nil {
		t.Fatal("plain RTMP was accepted on the TLS port")
	}
	if _, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: url, StreamKey: key, Timeout: 2 * time.Second}); err == nil {
		t.Fatal("a client that does not trust the certificate connected")
	}
}
