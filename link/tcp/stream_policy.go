package tcp

import (
	"context"
	"crypto/tls"
	"net"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
)

// StreamPolicy applies TCP admission to an ordered stream supplied by another link.
type StreamPolicy struct {
	Security  *SecurityPolicy  `json:"security,omitempty"`
	Admission *AdmissionPolicy `json:"admission,omitempty"`
	CA        string           `json:"ca,omitempty"`
	Cert      string           `json:"cert,omitempty"`
	Key       string           `json:"key,omitempty"`
}

func (p StreamPolicy) config() config {
	return config{Security: p.Security, Admission: p.Admission, CA: p.CA, Cert: p.Cert, Key: p.Key}
}

// Validate checks the configuration before allocating a carrier.
func (p StreamPolicy) Validate(dial bool) error { return p.config().validateSecurity(dial) }

// StreamAdmission holds a validated role and TLS configuration for a forwarding leg.
type StreamAdmission struct {
	cfg      config
	identity *tls.Config
	dial     bool
}

// Prepare loads TLS material for one dial or listen policy.
func (p StreamPolicy) Prepare(dial bool) (*StreamAdmission, error) {
	cfg := p.config()
	if err := cfg.validateSecurity(dial); err != nil {
		return nil, err
	}
	identity, err := cfg.fileIdentity(dial)
	if err != nil {
		return nil, err
	}
	return &StreamAdmission{cfg, identity, dial}, nil
}

// ErrEnrollmentComplete means the issued identity has been saved or delivered.
// The caller closes this stream without opening a session.
var ErrEnrollmentComplete = enrolled

// Admit authenticates raw and confirms the row's grant before returning it.
// The caller owns raw and must close it on any error.
func (p *StreamAdmission) Admit(ctx context.Context, a *lifecycle.Attempt, raw net.Conn, serverName string) (net.Conn, error) {
	if p == nil || (p.identity == nil && !p.cfg.plain()) {
		return nil, errCredentials
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn := raw
	if p.identity != nil {
		var secure *tls.Conn
		if p.dial {
			identity := p.identity.Clone()
			identity.ServerName = serverName
			secure = tls.Client(raw, identity)
		} else {
			secure = tls.Server(raw, p.identity)
		}
		if err := secure.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = secure
	}
	if err := p.cfg.confirm(ctx, a, conn, p.dial); err != nil {
		return nil, err
	}
	return conn, nil
}

// Both direct and forwarded streams use the same authorization and record ordering.
func (c config) confirm(ctx context.Context, a *lifecycle.Attempt, conn net.Conn, dial bool) error {
	if err := lifecycle.Check(ctx); err != nil {
		return err
	}
	if !dial && c.Admission != nil {
		return admissionSocket(ctx, conn, func() error { return c.Admission.accept(a, conn) })
	}
	grant := certGrant(conn)
	if c.Security != nil && c.Security.VerifyServer == "none" {
		grant = ""
	}
	if err := a.Authorize(grant, time.Time{}); err != nil {
		return err
	}
	if c.Admission != nil {
		return admissionSocket(ctx, conn, func() error { return c.Admission.dial(ctx, conn) })
	}
	return nil
}

func (c config) fileIdentity(dial bool) (*tls.Config, error) {
	if c.Security != nil {
		return c.negotiation(c.Security.tlsConfig(dial))
	}
	return c.negotiation(LoadTLSCredentials(c.CA, c.Cert, c.Key))
}
func (c config) negotiation(identity *tls.Config, err error) (*tls.Config, error) {
	if err != nil || c.Admission == nil {
		return identity, err
	}
	if identity == nil {
		return nil, incompatible
	}
	identity.MinVersion = tls.VersionTLS13
	identity.NextProtos = []string{admissionALPN}
	identity.SessionTicketsDisabled = true
	return identity, nil
}

// StreamPolicySchema describes the forwarded-stream configuration for the given role.
func StreamPolicySchema(dial bool) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	return map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{"security": securitySchema(dial), "admission": admissionSchema(), "ca": text, "cert": text, "key": text},
		"oneOf": []map[string]any{
			{"required": []string{"security"}, "properties": map[string]any{"ca": false, "cert": false, "key": false}},
			{"required": []string{"ca", "cert", "key"}, "properties": map[string]any{"security": false}},
		}}
}
