package wslink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http/httptest"
	"testing"
)

func TestHostTLSRechecksMaterials(t *testing.T) {
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	cert := s.TLS.Certificates[0]
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	leaf := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	m := tlsMaterial{CA: leaf, Cert: leaf, Key: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})}
	cfg := config{Address: "wss://127.0.0.1/test", TLSService: "identity", CredentialService: "bearer"}
	// The real-host test covers dispatch to both roles; here change the material between handshakes.
	provider := &tlsProvider{Material: func(context.Context, string, string) (tlsMaterial, error) { return m, nil }}
	getClient, err := cfg.dialTLS(provider)
	if err != nil {
		t.Fatal(err)
	}
	client, err := getClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Certificate().Verify(x509.VerifyOptions{Roots: client.RootCAs, DNSName: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	server, err := cfg.listenerTLS(provider)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	makeRequest := func(wantOK bool) {
		t.Helper()
		finished := make(chan error, 1)
		go func() {
			conn, err := raw.Accept()
			if err == nil {
				defer conn.Close()
				err = tls.Server(conn, server).HandshakeContext(t.Context())
			}
			finished <- err
		}()
		conn, err := tls.Dial("tcp", raw.Addr().String(), client)
		if err == nil {
			conn.Close()
		}
		serverErr := <-finished
		if (err == nil) != wantOK || (serverErr == nil) != wantOK {
			t.Fatalf("TLS handshake: client %v, server %v, want success=%t", err, serverErr, wantOK)
		}
	}
	makeRequest(true)
	m.Key = nil
	makeRequest(false)
	m.CA = nil
	if _, err := getClient(t.Context()); err == nil {
		t.Fatal("missing roots accepted")
	}
	// A late or failing provider cannot fall back to system trust.
	provider.Material = func(context.Context, string, string) (tlsMaterial, error) {
		return tlsMaterial{}, errors.New("private detail")
	}
	if _, err := getClient(t.Context()); err == nil || err.Error() != "TLS credentials unavailable" {
		t.Fatal(err)
	}
}

func TestTLSServiceExcludesFilesAndPlainWS(t *testing.T) {
	for _, cfg := range []config{
		{Address: "ws://localhost", Anonymous: true, TLSService: "identity"},
		{Address: "wss://localhost", TokenFile: "bearer", TLSService: "identity", CA: "ca"},
		{Address: "wss://localhost", TokenFile: "bearer", TLSService: "identity", Cert: "cert", Key: "key"},
	} {
		if _, err := cfg.endpoint(); err == nil {
			t.Fatalf("accepted mixed sources: %+v", cfg)
		}
	}
}
