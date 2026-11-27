// Package certreload serves a TLS certificate from files and picks up a renewed
// certificate without a restart. It is used for the control page and for the
// rtmps ingest, with certificates issued and renewed by a reverse proxy such as
// Caddy (which writes them to a shared directory).
//
// The certificate is loaded lazily at the first handshake, so the relay can
// start before the proxy has obtained one; until then handshakes fail without
// bringing anything down. If a renewed pair cannot be read (half-written,
// mismatching key) the previous certificate keeps being served.
package certreload

import (
	"crypto/tls"
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

// CheckEvery is how often the files are checked for a newer certificate.
const CheckEvery = 30 * time.Second

// ErrNoCertificate is returned while no certificate could be loaded yet. It
// carries no file path.
var ErrNoCertificate = errors.New("certreload: no TLS certificate is available yet")

// Reloader serves a certificate from a cert/key file pair.
type Reloader struct {
	certFile, keyFile string
	now               func() time.Time

	// serverName, when set, is the only name a client may ask for (SNI). A client that asks
	// for another name, or none (a scan by address), gets no certificate and no handshake,
	// so the certificate, and the name in it, is never shown to someone who does not know it.
	serverName string

	mu      sync.Mutex
	cert    *tls.Certificate
	modCert time.Time
	modKey  time.Time
	checked time.Time
}

// New returns a reloader for the files. It does not read them yet.
func New(certFile, keyFile string) *Reloader {
	return &Reloader{certFile: certFile, keyFile: keyFile, now: time.Now}
}

// RequireServerName makes the reloader answer only clients that ask for this name.
func (r *Reloader) RequireServerName(name string) {
	r.serverName = strings.ToLower(strings.TrimSuffix(name, "."))
}

// ErrWrongName is returned for a client that did not ask for the required name.
var ErrWrongName = errors.New("certreload: the client did not ask for this server's name")

// GetCertificate implements tls.Config.GetCertificate.
func (r *Reloader) GetCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if r.serverName != "" && (hello == nil || strings.ToLower(strings.TrimSuffix(hello.ServerName, ".")) != r.serverName) {
		return nil, ErrWrongName
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.cert != nil && now.Sub(r.checked) < CheckEvery {
		return r.cert, nil
	}
	r.checked = now
	ci, cerr := os.Stat(r.certFile)
	ki, kerr := os.Stat(r.keyFile)
	if cerr != nil || kerr != nil {
		if r.cert != nil {
			return r.cert, nil // keep serving what we have
		}
		return nil, ErrNoCertificate
	}
	if r.cert != nil && ci.ModTime().Equal(r.modCert) && ki.ModTime().Equal(r.modKey) {
		return r.cert, nil
	}
	pair, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		if r.cert != nil {
			return r.cert, nil // a half-written renewal must not take the service down
		}
		return nil, ErrNoCertificate
	}
	r.cert, r.modCert, r.modKey = &pair, ci.ModTime(), ki.ModTime()
	return r.cert, nil
}

// ServerConfig is a TLS server configuration using the reloader (TLS 1.2+).
func (r *Reloader) ServerConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: r.GetCertificate}
}
