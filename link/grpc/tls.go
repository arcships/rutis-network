package grpclink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type tlsMaterial struct {
	CA   []byte `json:"ca"`
	Cert []byte `json:"cert,omitempty"`
	Key  []byte `json:"key,omitempty"`
}

type tlsProvider struct {
	Material func(context.Context, string, string) (tlsMaterial, error)
}

// Resolve the exact destination for each directory, probe and relay connection.
func (c *Client) dialTLS(ctx context.Context, address, name string) (*grpc.ClientConn, error) {
	requireCert := c.acquire == nil && (c.config.Cloud == nil || c.config.Cloud.BearerFile == "")
	if c.tlsProvider == nil {
		return dial(c.config.Identity, address, name, requireCert)
	}
	check, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	m, err := c.tlsProvider.Material(check, "dial", address)
	if check.Err() != nil {
		return nil, check.Err()
	}
	if err != nil {
		return nil, errors.New("TLS credentials unavailable")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(m.CA) {
		return nil, errors.New("invalid TLS trust roots")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: name}
	if requireCert {
		pair, err := tls.X509KeyPair(m.Cert, m.Key)
		if err != nil {
			return nil, errors.New("invalid TLS certificate/key pair")
		}
		cfg.Certificates = []tls.Certificate{pair}
	} else if len(m.Cert) != 0 || len(m.Key) != 0 {
		return nil, errors.New("bearer TLS expects trust roots only")
	}
	return newTransport(address, credentials.NewTLS(cfg))
}
