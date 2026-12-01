package tcp

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"
)

var errPinMismatch = errors.New("pin-mismatch")
var errNoAnchor = errors.New("no-trust-anchor")

type ServerPin struct {
	Algorithm string `json:"algorithm"`
	Hex       string `json:"hex"`
}

type SecurityPolicy struct {
	VerifyServer string     `json:"verifyServer,omitempty"`
	Mode         string     `json:"mode"`
	ClientAuth   string     `json:"clientAuth,omitempty"`
	CA           string     `json:"ca,omitempty"`
	Cert         string     `json:"cert,omitempty"`
	Key          string     `json:"key,omitempty"`
	Pin          *ServerPin `json:"pin,omitempty"`
}

func (p *SecurityPolicy) UnmarshalJSON(data []byte) error {
	type fields SecurityPolicy
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*fields)(p))
}

func (pin *ServerPin) digest() ([]byte, error) {
	if pin == nil {
		return nil, errNoAnchor
	}
	sum, err := hex.DecodeString(pin.Hex)
	if err != nil {
		return nil, errNoAnchor
	}
	switch pin.Algorithm {
	case "sha256-spki":
		if len(sum) == sha256.Size {
			return sum, nil
		}
	case "dim-ed25519-sha256-160":
		if len(sum) == 20 {
			return sum, nil
		}
	}
	return nil, errNoAnchor
}

func (p SecurityPolicy) validate(dial bool) error {
	if p.CA != "" && (dial || p.ClientAuth != "require") {
		return errors.New("security.ca requires a listener with clientAuth require")
	}
	if p.VerifyServer != "" {
		if dial && p.Mode == "tls" && p.VerifyServer == "none" && p.ClientAuth == "" && p.Cert == "" && p.Key == "" && p.Pin == nil {
			return nil
		}
		return errors.New("verifyServer none requires encryption-only dial TLS")
	}
	switch p.Mode {
	case "plain":
		if p.Pin == nil && p.ClientAuth == "" && p.Cert == "" && p.Key == "" {
			return nil
		}
	case "tls":
		if dial && p.ClientAuth == "" && p.Cert == "" && p.Key == "" {
			_, err := p.Pin.digest()
			return err
		}
		if !dial && (p.ClientAuth == "none" || p.ClientAuth == "require" && p.CA != "") && p.Cert != "" && p.Key != "" && p.Pin == nil {
			return nil
		}
	}
	return errors.New("invalid security mode or settings for this TCP role")
}

func (p SecurityPolicy) tlsConfig(dial bool) (*tls.Config, error) {
	if err := p.validate(dial); err != nil {
		return nil, err
	}
	if p.Mode == "plain" {
		return nil, nil
	}
	if p.ClientAuth == "require" {
		cfg, err := LoadTLSCredentials(p.CA, p.Cert, p.Key)
		if err != nil {
			return nil, err
		}
		cfg.MinVersion = tls.VersionTLS13
		cfg.SessionTicketsDisabled = true
		return cfg, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, SessionTicketsDisabled: true}
	if !dial {
		cert, err := tls.LoadX509KeyPair(p.Cert, p.Key)
		if err != nil {
			return nil, errCredentials
		}
		cfg.Certificates = []tls.Certificate{cert}
		return cfg, nil
	}
	if p.VerifyServer == "none" {
		cfg.InsecureSkipVerify = true // Explicit encryption-only policy.
		return cfg, nil
	}
	expected, err := p.Pin.digest()
	if err != nil {
		return nil, err
	}
	// This policy uses the pinned public key as its independent trust anchor.
	// TLS authenticates key possession before the bridge receives the socket.
	cfg.InsecureSkipVerify = true
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errPinMismatch
		}
		cert := state.PeerCertificates[0]
		now := time.Now()
		if now.Before(cert.NotBefore) || now.After(cert.NotAfter) || (len(cert.ExtKeyUsage)+len(cert.UnknownExtKeyUsage) > 0 && !slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageServerAuth) && !slices.Contains(cert.ExtKeyUsage, x509.ExtKeyUsageAny)) {
			return errCredentials
		}
		key := cert.RawSubjectPublicKeyInfo
		if p.Pin.Algorithm == "dim-ed25519-sha256-160" {
			raw, ok := cert.PublicKey.(ed25519.PublicKey)
			if !ok {
				return errPinMismatch
			}
			key = raw
		}
		sum := sha256.Sum256(key)
		if !bytes.Equal(expected, sum[:len(expected)]) {
			return errPinMismatch
		}
		return nil
	}
	return cfg, nil
}

func securitySchema(dial bool) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	plain := map[string]any{"type": "object", "required": []string{"mode"}, "properties": map[string]any{"mode": map[string]any{"const": "plain"}}, "additionalProperties": false}
	fields := map[string]any{"mode": map[string]any{"const": "tls"}}
	required := []string{"mode"}
	if dial {
		fields["pin"] = map[string]any{"type": "object", "required": []string{"algorithm", "hex"}, "properties": map[string]any{"algorithm": map[string]any{"enum": []string{"sha256-spki", "dim-ed25519-sha256-160"}}, "hex": text}, "additionalProperties": false}
		required = append(required, "pin")
	} else {
		fields["clientAuth"], fields["cert"], fields["key"] = map[string]any{"const": "none"}, text, text
		required = append(required, "clientAuth", "cert", "key")
	}
	variants := []map[string]any{plain, {"type": "object", "required": required, "properties": fields, "additionalProperties": false}}
	if dial {
		variants = append(variants, map[string]any{"type": "object", "required": []string{"mode", "verifyServer"}, "properties": map[string]any{"mode": map[string]any{"const": "tls"}, "verifyServer": map[string]any{"const": "none"}}, "additionalProperties": false})
	} else {
		mutual := maps.Clone(fields)
		mutual["clientAuth"], mutual["ca"] = map[string]any{"const": "require"}, text
		variants = append(variants, map[string]any{"type": "object", "required": append(required, "ca"), "properties": mutual, "additionalProperties": false})
	}
	return map[string]any{"oneOf": variants}
}
