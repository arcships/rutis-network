package linkssh

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"golang.org/x/crypto/ssh"
	"testing"
)

func TestHostKeyPin(t *testing.T) {
	key := func() ssh.PublicKey {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		k, err := ssh.NewPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	trusted := key()
	p := profile{HostKeySHA256: ssh.FingerprintSHA256(trusted)}
	verify, _, err := p.hostVerifier("host:22")
	if err != nil {
		t.Fatal(err)
	}
	if err = verify("host:22", nil, trusted); err != nil {
		t.Fatal(err)
	}
	if err = verify("host:22", nil, key()); !errors.Is(err, errHostKey) {
		t.Fatalf("wrong host key: %v", err)
	}
	for _, invalid := range []profile{{}, {HostKeySHA256: "SHA256:bad"}, {KnownHosts: "hosts", HostKeySHA256: p.HostKeySHA256}} {
		if invalid.validTrust() {
			t.Fatal("accepted ambiguous trust")
		}
	}
}
