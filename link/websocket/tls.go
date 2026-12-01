package wslink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"time"
)

type tlsMaterial struct {
	CA   []byte `json:"ca,omitempty"`
	Cert []byte `json:"cert,omitempty"`
	Key  []byte `json:"key,omitempty"`
}

type tlsProvider struct {
	Material func(context.Context, string, string) (tlsMaterial, error)
}

func (p *tlsProvider) material(ctx context.Context, role, address string) (tlsMaterial, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	material, err := p.Material(ctx, role, address)
	if ctx.Err() != nil {
		return tlsMaterial{}, ctx.Err()
	}
	if err != nil {
		return tlsMaterial{}, errors.New("TLS credentials unavailable")
	}
	return material, nil
}

func (c config) listenerTLS(p *tlsProvider) (*tls.Config, error) {
	if c.Anonymous {
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
	if p == nil {
		cert, err := tls.LoadX509KeyPair(c.Cert, c.Key)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{cert}
	} else {
		cfg.SessionTicketsDisabled = true
		cfg.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			m, err := p.material(hello.Context(), "listen", c.Address)
			if err != nil {
				return nil, err
			}
			cert, err := tls.X509KeyPair(m.Cert, m.Key)
			if err != nil {
				return nil, errors.New("invalid TLS certificate/key pair")
			}
			return &cert, nil
		}
	}
	return cfg, nil
}

func (c config) dialTLS(p *tlsProvider) (func(context.Context) (*tls.Config, error), error) {
	if p == nil {
		cfg, err := clientTLS(c.CA)
		return func(context.Context) (*tls.Config, error) { return cfg, nil }, err
	}
	return func(ctx context.Context) (*tls.Config, error) {
		m, err := p.material(ctx, "dial", c.Address)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(m.CA) {
			return nil, errors.New("invalid TLS trust roots")
		}
		return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}, nil
	}, nil
}
