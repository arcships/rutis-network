package quiclink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/arcships/rutis-network/link/tcp"
)

type config struct {
	Address           string `json:"address"`
	ServerName        string `json:"serverName,omitempty"`
	CA                string `json:"ca,omitempty"`
	Cert              string `json:"cert,omitempty"`
	Key               string `json:"key,omitempty"`
	CredentialService string `json:"credentialService,omitempty"`
	LifecycleService  string `json:"lifecycleService,omitempty"`
}

func schema(dial bool) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	props := map[string]any{"address": text, "ca": text, "cert": text, "key": text, "credentialService": text, "lifecycleService": text}
	if dial {
		props["serverName"] = text
	}
	absent := map[string]any{"type": "null"}
	return map[string]any{
		"type": "object", "properties": props, "required": []string{"address"}, "additionalProperties": false,
		"oneOf": []map[string]any{
			{"required": []string{"ca", "cert", "key"}, "properties": map[string]any{"credentialService": absent}},
			{"required": []string{"credentialService"}, "properties": map[string]any{"ca": absent, "cert": absent, "key": absent}},
		},
	}
}

func (c *config) validate(dial bool) error {
	host, port, err := net.SplitHostPort(c.Address)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || !tcp.ValidHost(host) || portErr != nil || dial && n == 0 {
		return errors.New("address requires host:port with a numeric UDP port")
	}
	if c.ServerName != "" && (!dial || !tcp.ValidHost(c.ServerName) || strings.Contains(c.ServerName, "%")) {
		return errors.New("serverName requires a DNS name or IP on a dial row")
	}
	if dial && c.ServerName == "" {
		c.ServerName, _, _ = strings.Cut(host, "%")
	}
	if c.CredentialService != "" {
		if c.CA != "" || c.Cert != "" || c.Key != "" || c.CredentialService == c.LifecycleService {
			return errors.New("credentialService requires its own name and excludes TLS files")
		}
	} else if c.CA == "" || c.Cert == "" || c.Key == "" {
		return errors.New("provide ca, cert and key or credentialService")
	}
	return nil
}

// The same isolated acquire(role) contract as the Go TCP adapter.
type material struct {
	CA   []byte `json:"ca"`
	Cert []byte `json:"cert"`
	Key  []byte `json:"key"`
}

type credentials struct {
	Acquire func(context.Context, string) (material, error)
}

var errCredentials = errors.New("invalid-credentials")

func (s *credentials) identity(ctx context.Context, role string) (*tls.Config, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	m, err := s.Acquire(ctx, role)
	if err != nil || ctx.Err() != nil {
		return nil, errCredentials
	}
	pair, err := tls.X509KeyPair(m.Cert, m.Key)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(m.CA) {
		return nil, errCredentials
	}
	return &tls.Config{
		Certificates: []tls.Certificate{pair}, RootCAs: roots, ClientCAs: roots,
		SessionTicketsDisabled: true,
	}, nil
}
