package linkssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"golang.org/x/crypto/ssh"
	"testing"
)

func TestHostSignerUsesProfileAndVerifiesReply(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	wrong := false
	svc := signerService{PublicKey: func(context.Context, string) ([]byte, error) { return signer.PublicKey().Marshal(), nil }, Sign: func(_ context.Context, profile string, data []byte, alg string) (ssh.Signature, error) {
		if profile != "office" || alg != "ssh-ed25519" {
			return ssh.Signature{}, errors.New("wrong scope")
		}
		if wrong {
			data = []byte("different")
		}
		sig, e := signer.Sign(rand.Reader, data)
		return *sig, e
	}}
	remote, err := svc.acquire(t.Context(), "office")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.Sign(rand.Reader, []byte("handshake")); err != nil {
		t.Fatal(err)
	}
	wrong = true
	if _, err = remote.Sign(rand.Reader, []byte("handshake")); err == nil {
		t.Fatal("invalid signature accepted")
	}
}
