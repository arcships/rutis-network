package rcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInjectedWSSMaterial(t *testing.T) {
	up := websocket.Upgrader{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := up.Upgrade(w, r, nil)
		if e == nil {
			c.Close()
		}
	}))
	defer server.Close()
	target := "wss" + strings.TrimPrefix(server.URL, "https")
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	conn, err := dialWithRoots(t.Context(), target, pool)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if conn, err := dialWithRoots(t.Context(), target, x509.NewCertPool()); conn != nil || err == nil {
		t.Fatal("untrusted carrier accepted")
	}
	if _, err = dialWithRoots(context.Background(), "ws://127.0.0.1:1", pool); err != credential {
		t.Fatal("plaintext ignored required TLS roots")
	}
	d := device{serverCertificate: func(string, *tls.ClientHelloInfo) (*tls.Certificate, error) {
		return nil, errors.New("private provider error")
	}}
	config, err := d.listenerTLS()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = config.GetCertificate(nil); err == nil || err.Error() != "listener certificate unavailable" {
		t.Fatal("provider error not isolated")
	}
	d.cfg.Cert = "legacy"
	if _, err = d.listenerTLS(); err == nil {
		t.Fatal("mixed provider and files accepted")
	}
}
