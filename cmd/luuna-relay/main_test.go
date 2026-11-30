package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/devcert"
)

func TestHealthcheckTLSConfigVerifiesConfiguredCertificateAndName(t *testing.T) {
	certPath, keyPath, err := devcert.Write(t.TempDir(), []string{"localhost"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	server.StartTLS()
	defer server.Close()

	tlsConfig, err := healthcheckTLSConfig(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if tlsConfig.ServerName != "localhost" {
		t.Fatalf("server name = %q, want localhost", tlsConfig.ServerName)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig}}
	defer client.CloseIdleConnections()
	resp, err := client.Get(server.URL)
	if err != nil {
		t.Fatalf("trusted certificate was rejected: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	wrongNameConfig := tlsConfig.Clone()
	wrongNameConfig.ServerName = "wrong.example"
	wrongNameClient := &http.Client{Transport: &http.Transport{TLSClientConfig: wrongNameConfig}}
	defer wrongNameClient.CloseIdleConnections()
	if resp, err := wrongNameClient.Get(server.URL); err == nil {
		resp.Body.Close()
		t.Fatal("certificate was accepted for the wrong server name")
	}

	if _, err := healthcheckTLSConfig(filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Fatal("missing certificate file was accepted")
	}
}
