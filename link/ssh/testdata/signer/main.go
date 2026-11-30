// Local test issuer for the managed SSH host fixture.
package main

import (
	"crypto/rand"
	"fmt"
	"github.com/arcships/rutis/go/rutis"
	"golang.org/x/crypto/ssh"
	"os"
)

type config struct {
	IdentityFile string `json:"identityFile"`
}
type signer struct{ key ssh.AlgorithmSigner }

func (s *signer) PublicKey(profile string) ([]byte, error) {
	if profile != "backup" {
		return nil, fmt.Errorf("unknown profile %q", profile)
	}
	return s.key.PublicKey().Marshal(), nil
}
func (s *signer) Sign(profile string, data []byte, algorithm string) (*ssh.Signature, error) {
	if _, err := s.PublicKey(profile); err != nil {
		return nil, err
	}
	return s.key.SignWithAlgorithm(rand.Reader, data, algorithm)
}
func main() {
	rutis.Serve(rutis.Define(rutis.Plugin[config]{Name: "ssh-test-signer", Apply: func(row *rutis.Ctx, c config) error {
		data, err := os.ReadFile(c.IdentityFile)
		if err != nil {
			return err
		}
		key, err := ssh.ParsePrivateKey(data)
		if err != nil {
			return err
		}
		row.Provide("backup-signer", &signer{key: key.(ssh.AlgorithmSigner)})
		return nil
	}}))
}
