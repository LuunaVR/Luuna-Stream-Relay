package ingest

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/addrapprove"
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

// A refused publish is logged by its shape only: the secret part of a Twitch key and the values
// of the query never appear.
func TestAPublishIsDescribedWithoutItsSecrets(t *testing.T) {
	got := publishShape(rtmp.PublishRequest{App: "app", TcURL: "rtmps://relay.example:41936/app?x=1",
		StreamKey: "live_123456789_AbCdEfSecretSecret?bandwidthtest=true&clientConfigId=0123456789abcdef&authToken=hunter2hunter2"})
	for _, secret := range []string{"AbCdEf", "Secret", "hunter2", "0123456789abcdef", "x=1"} {
		if strings.Contains(got, secret) {
			t.Fatalf("the shape leaks %q: %s", secret, got)
		}
	}
	for _, want := range []string{`app="app"`, `rtmps://relay.example:41936/app`, "live_123456789_<18 chars>", "bandwidthtest(4)", "clientConfigId(16)", "authToken(14)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the shape lacks %q: %s", want, got)
		}
	}
	if other := publishShape(rtmp.PublishRequest{StreamKey: "abcdef"}); !strings.Contains(other, "<6 chars>") || strings.Contains(other, "abcdef") {
		t.Fatalf("a plain name: %s", other)
	}
}

// startApprovalServer is an ingest server that asks for approval of new addresses.
func startApprovalServer(t *testing.T, key string) (url string, ch *relay.Channel, store *addrapprove.Store) {
	t.Helper()
	ch = relay.NewChannel("a", relay.Config{})
	t.Cleanup(ch.Close)
	store, err := addrapprove.Open("")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer([]Credential{{KeySHA256: sha256.Sum256([]byte(key)), Channel: ch}}, Options{Approvals: store})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go srv.Serve(ln)
	return "rtmp://" + ln.Addr().String(), ch, store
}

func publishOnce(url, name string) error {
	cc, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: url, StreamKey: name, Timeout: 3 * time.Second})
	if err == nil {
		cc.Close()
	}
	return err
}

// A connection that has the key but comes from an address nobody approved is refused and
// becomes a request; once approved it gets in.
func TestAnUnapprovedAddressWaitsForApproval(t *testing.T) {
	url, _, store := startApprovalServer(t, "synthetic-relay-key")
	if err := publishOnce(url+"/app", "synthetic-relay-key"); err == nil {
		t.Fatal("an address nobody approved was let in")
	}
	_, pending := store.List("a")
	if len(pending) != 1 || pending[0].Address != "127.0.0.1" {
		t.Fatalf("the request was not recorded: %+v", pending)
	}
	if err := store.Approve("a", pending[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := publishOnce(url+"/app", "synthetic-relay-key"); err != nil {
		t.Fatalf("after approval: %v", err)
	}
	// A wrong key is a refusal that records nothing.
	if err := publishOnce(url+"/app", "wrong"); err == nil {
		t.Fatal("a wrong key was let in")
	}
	if _, pending := store.List("a"); len(pending) != 0 {
		t.Fatalf("a wrong key made a request: %+v", pending)
	}
}

// OBS that negotiated with Twitch itself publishes with Twitch's credential as the stream name and
// the relay key only in the address it was given (rtmps://host/app/<key>): that identifies the
// channel, and the credential is kept to publish on with.
func TestTheKeyCanBeInTheAddressAndTheStreamNameIsKept(t *testing.T) {
	url, ch, store := startApprovalServer(t, "synthetic-relay-key")
	store.Check("a", "127.0.0.1", "")
	_, pending := store.List("a")
	if err := store.Approve("a", pending[0].ID); err != nil {
		t.Fatal(err)
	}
	const twitchName = "opaqueTwitchCredential_-0123456789?clientConfigId=00000000-1111-2222-3333-444444444444"
	cc, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: url + "/app/synthetic-relay-key", StreamKey: twitchName, Timeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("the key in the address: %v", err)
	}
	defer cc.Close()
	deadline := time.Now().Add(3 * time.Second)
	for ch.IngestCredential() == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := ch.IngestCredential(); got != twitchName {
		t.Fatalf("the credential kept: %q", got)
	}
	// A wrong key in the address is refused.
	if err := publishOnce(url+"/app/not-the-key", twitchName); err == nil {
		t.Fatal("a wrong key in the address was let in")
	}
}

func TestTheKeyInTheAddressIsNotLogged(t *testing.T) {
	got := publishShape(rtmp.PublishRequest{App: "app/synthetic-relay-key", TcURL: "rtmps://relay.example:41936/app/synthetic-relay-key", StreamKey: "opaque?clientConfigId=x"})
	if strings.Contains(got, "synthetic-relay-key") {
		t.Fatalf("the key is in the log line: %s", got)
	}
	if !strings.Contains(got, `app="app"`) || !strings.Contains(got, "rtmps://relay.example:41936/app") {
		t.Fatalf("the shape lost the public parts: %s", got)
	}
	for in, want := range map[string]string{"app/k": "k", "/app/k?x=1": "k", "app": "", "app/": "", "app/k/extra": "k", "": ""} {
		if got := appKey(in); got != want {
			t.Errorf("appKey(%q) = %q, want %q", in, got, want)
		}
	}
}
