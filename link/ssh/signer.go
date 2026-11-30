package linkssh

import (
	"context"
	"golang.org/x/crypto/ssh"
	"io"
)

type signerService struct {
	PublicKey func(context.Context, string) ([]byte, error)
	Sign      func(context.Context, string, []byte, string) (ssh.Signature, error)
}
type localSigner struct {
	ctx     context.Context
	profile string
	key     ssh.PublicKey
	service signerService
}

func (s signerService) acquire(ctx context.Context, profile string) (ssh.Signer, error) {
	data, err := s.PublicKey(ctx, profile)
	if err != nil {
		return nil, errCredentials
	}
	key, err := ssh.ParsePublicKey(data)
	if err != nil {
		return nil, errCredentials
	}
	return &localSigner{ctx, profile, key, s}, nil
}
func (s *localSigner) PublicKey() ssh.PublicKey { return s.key }
func (s *localSigner) Sign(r io.Reader, data []byte) (*ssh.Signature, error) {
	return s.SignWithAlgorithm(r, data, s.key.Type())
}
func (s *localSigner) SignWithAlgorithm(_ io.Reader, data []byte, algorithm string) (*ssh.Signature, error) {
	sig, err := s.service.Sign(s.ctx, s.profile, data, algorithm)
	if err != nil || sig.Format != algorithm || s.key.Verify(data, &sig) != nil {
		return nil, errCredentials
	}
	return &sig, nil
}
