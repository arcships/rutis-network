package tcp

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"
)

func TestSharedPinVectorsAndCertificateUsage(t *testing.T) {
	var vectors struct{ Pins map[string]string }
	data, err := os.ReadFile("../../docs/design/vectors/tcp-admission-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	spki, err := hex.DecodeString(vectors.Pins["spkiDerHex"])
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		t.Fatal(err)
	}
	for algorithm, name := range map[string]string{"sha256-spki": "sha256SpkiHex", "dim-ed25519-sha256-160": "dimSha256First20Hex"} {
		p := securityPolicy{Mode: "tls", Pin: &serverPin{Algorithm: algorithm, Hex: vectors.Pins[name]}}
		cfg, err := p.tlsConfig(true)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{PublicKey: key, RawSubjectPublicKeyInfo: spki, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Minute)}
		state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
		if err = cfg.VerifyConnection(state); err != nil {
			t.Fatal(algorithm, err)
		}
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		if err = cfg.VerifyConnection(state); !errors.Is(err, errCredentials) {
			t.Fatal("accepted client-only usage")
		}
	}
}
