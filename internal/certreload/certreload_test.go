package certreload

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/devcert"
)

func serial(t *testing.T, r *Reloader) string {
	t.Helper()
	c, err := r.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf.SerialNumber.String()
}

func newPair(t *testing.T, dir string) (string, string) {
	t.Helper()
	sub := filepath.Join(dir, time.Now().Format("150405.000000000"))
	c, k, err := devcert.Write(sub, []string{"localhost"}, 30)
	if err != nil {
		t.Fatal(err)
	}
	return c, k
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCertificateIsLoadedLazilyAndRenewalsArePickedUp(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "live.crt"), filepath.Join(dir, "live.key")
	now := time.Now()
	r := New(cert, key)
	r.now = func() time.Time { return now }

	// The proxy has not issued a certificate yet: handshakes fail cleanly.
	if _, err := r.GetCertificate(nil); !errors.Is(err, ErrNoCertificate) {
		t.Fatalf("before issue: %v", err)
	}
	a1, a2 := newPair(t, dir)
	copyFile(t, a1, cert)
	copyFile(t, a2, key)
	now = now.Add(CheckEvery + time.Second)
	first := serial(t, r)

	// Within the check interval nothing is re-read.
	b1, b2 := newPair(t, dir)
	copyFile(t, b1, cert)
	copyFile(t, b2, key)
	_ = os.Chtimes(cert, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	_ = os.Chtimes(key, time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	if serial(t, r) != first {
		t.Fatal("re-read before the check interval")
	}
	// After it, the renewed certificate is served.
	now = now.Add(CheckEvery + time.Second)
	if serial(t, r) == first {
		t.Fatal("the renewed certificate was not picked up")
	}
}

func TestABrokenRenewalKeepsTheCurrentCertificate(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "live.crt"), filepath.Join(dir, "live.key")
	a1, a2 := newPair(t, dir)
	copyFile(t, a1, cert)
	copyFile(t, a2, key)
	now := time.Now()
	r := New(cert, key)
	r.now = func() time.Time { return now }
	first := serial(t, r)

	// Half-written certificate, then a key that does not match, then files gone.
	for _, mutate := range []func(){
		func() { _ = os.WriteFile(cert, []byte("-----BEGIN CERT"), 0o600) },
		func() {
			b1, _ := newPair(t, dir)
			copyFile(t, b1, cert) // new certificate, old key
		},
		func() { _ = os.Remove(cert); _ = os.Remove(key) },
	} {
		mutate()
		_ = os.Chtimes(dir, time.Now(), time.Now())
		now = now.Add(CheckEvery + time.Second)
		if serial(t, r) != first {
			t.Fatal("a broken renewal replaced the working certificate")
		}
	}
}

func TestServerConfigCompletesAHandshakeAndRefusesOldTLS(t *testing.T) {
	dir := t.TempDir()
	c, k := newPair(t, dir)
	r := New(c, k)
	cfg := r.ServerConfig()
	if cfg.MinVersion != tls.VersionTLS12 || cfg.GetCertificate == nil {
		t.Fatalf("config = %+v", cfg)
	}
	got, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || got == nil {
		t.Fatalf("GetCertificate: %v", err)
	}
	// An unreadable pair never leaks its path in the error text.
	_, err = New(filepath.Join(dir, "missing-secret-name.crt"), filepath.Join(dir, "missing.key")).GetCertificate(nil)
	if err == nil || len(err.Error()) > 80 {
		t.Fatalf("error = %v", err)
	}
}

func TestOnlyAClientAskingForTheRightNameIsAnswered(t *testing.T) {
	c, k := newPair(t, t.TempDir())
	r := New(c, k)
	r.RequireServerName("Localhost.")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", r.ServerConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				if tc, ok := conn.(*tls.Conn); ok && tc.Handshake() == nil {
					_, _ = conn.Write([]byte("hello"))
				}
			}()
		}
	}()
	dial := func(name string) (*tls.Conn, error) {
		return tls.Dial("tcp", ln.Addr().String(), &tls.Config{ServerName: name, InsecureSkipVerify: true}) //nolint:gosec // a throwaway local certificate
	}
	if conn, err := dial("localhost"); err != nil {
		t.Fatalf("the right name was refused: %v", err)
	} else {
		conn.Close()
	}
	// Another name, and no name at all (a connection by address), get nothing: no certificate is shown.
	for _, name := range []string{"example.net", ""} {
		conn, err := dial(name)
		if err == nil {
			state := conn.ConnectionState()
			conn.Close()
			t.Fatalf("name %q was answered (certificates shown: %d)", name, len(state.PeerCertificates))
		}
	}
}
