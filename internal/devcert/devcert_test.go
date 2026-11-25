package devcert

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCertificateWorksForLocalhostAndIsNotOverwritten(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "certs")
	certPath, keyPath, err := Write(dir, []string{"localhost", "127.0.0.1"}, 30)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	// A real TLS handshake, trusting only this certificate.
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	pem, _ := os.ReadFile(certPath)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("certificate not parseable")
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "localhost"}}}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatalf("handshake failed: %v", err)
	}
	resp.Body.Close()
	// A different name must not verify.
	c2 := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "relay.example.net"}}}
	if _, err := c2.Get(srv.URL); err == nil {
		t.Fatal("certificate verified for a name it was not made for")
	}
	// Existing files are never overwritten.
	if _, _, err := Write(dir, []string{"localhost"}, 30); err == nil {
		t.Fatal("existing certificate was overwritten")
	}
	if _, _, err := Write(t.TempDir(), nil, 30); err == nil {
		t.Fatal("no hosts accepted")
	}
	if _, _, err := Write(t.TempDir(), []string{"localhost"}, 4000); err == nil {
		t.Fatal("absurd validity accepted")
	}
}
