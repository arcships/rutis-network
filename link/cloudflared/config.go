// Package cloudflared manages a named Cloudflare tunnel or a local Access TCP forwarder.
package cloudflared

import (
	"context"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"regexp"
	"strings"

	"github.com/arcships/rutis/go/rutis"
)

// CredentialProviders are local to an embedding host. Each callback receives
// the reference assigned to the deployment row or Access profile.
type CredentialProviders struct {
	TunnelToken func(context.Context, string) (string, error)
	AccessToken func(context.Context, string, string) (id, secret string, err error)
}

type accessToken struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`
}
type profile struct {
	CredentialRef    string `json:"credentialRef,omitempty"`
	Hostname         string `json:"hostname"`
	ServerName       string `json:"servername"`
	ClientIDFile     string `json:"clientIdFile"`
	ClientSecretFile string `json:"clientSecretFile"`
}

type config struct {
	LifecycleService  string `json:"lifecycleService,omitempty"`
	CredentialService string `json:"credentialService,omitempty"`
	providers         CredentialProviders
	CredentialRef     string             `json:"credentialRef,omitempty"`
	Role              string             `json:"role"`
	Binary            string             `json:"binary"`
	ControlService    string             `json:"controlService"`
	TCPService        string             `json:"tcpService"`
	AutoStart         *bool              `json:"autoStart"`
	ForwardPort       *int               `json:"forwardPort"`
	OriginPort        *int               `json:"originPort"`
	MetricsPort       *int               `json:"metricsPort"`
	TunnelTokenFile   string             `json:"tunnelTokenFile"`
	Profile           string             `json:"profile"`
	Profiles          map[string]profile `json:"profiles"`
}

var dnsLabel = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func validDNS(host string) bool {
	if len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func validPort(p *int, min int) bool {
	return p != nil && *p >= min && *p <= 65535
}

func (cfg config) validate() error {
	for _, service := range []string{cfg.ControlService, cfg.TCPService} {
		if strings.TrimSpace(service) != service || strings.ContainsAny(service, "#\x00\r\n") || strings.HasPrefix(service, "rutis/") {
			return errors.New("invalid service name")
		}
	}
	if cfg.TCPService != "" && cfg.TCPService == cfg.ControlService {
		return errors.New("controlService and tcpService must differ")
	}
	switch cfg.Role {
	case "dial":
		if !validPort(cfg.ForwardPort, 0) || cfg.MetricsPort != nil || cfg.OriginPort != nil || cfg.TunnelTokenFile != "" || cfg.CredentialRef != "" {
			return errors.New("dial requires forwardPort (0..65535) and dial settings only")
		}
		if _, ok := cfg.Profiles[cfg.Profile]; !ok || cfg.Profile == "" {
			return errors.New("profile must select a declared target")
		}
		for name, p := range cfg.Profiles {
			if name == "" || !validDNS(p.Hostname) {
				return errors.New("each profile requires a hostname")
			}
			if p.CredentialRef != "" {
				if cfg.providers.AccessToken == nil || p.ClientIDFile != "" || p.ClientSecretFile != "" {
					return errors.New("Access credentialRef requires a provider and excludes credential files")
				}
			} else if p.ClientIDFile == "" || p.ClientSecretFile == "" {
				return errors.New("incomplete Access credential files")
			}
			if p.ServerName != "" && !validDNS(p.ServerName) {
				return errors.New("invalid origin certificate servername")
			}
		}
	case "connector":
		if (cfg.TunnelTokenFile == "") == (cfg.CredentialRef == "") || cfg.CredentialRef != "" && cfg.providers.TunnelToken == nil || cfg.ForwardPort != nil || cfg.Profile != "" || cfg.Profiles != nil {
			return errors.New("connector requires one tunnel credential source and connector settings only")
		}
		if (cfg.TCPService != "" || cfg.OriginPort != nil) && !validPort(cfg.OriginPort, 1) {
			return errors.New("invalid originPort")
		}
		if cfg.MetricsPort != nil && !validPort(cfg.MetricsPort, 1) {
			return errors.New("invalid metricsPort")
		}
		if cfg.MetricsPort != nil && cfg.OriginPort != nil && *cfg.MetricsPort == *cfg.OriginPort {
			return errors.New("metricsPort and originPort must differ")
		}
	default:
		return errors.New("role must be dial or connector")
	}
	if cfg.ControlService == "" && cfg.AutoStart != nil && !*cfg.AutoStart {
		return errors.New("manual start requires controlService")
	}
	return nil
}

func configSchema() map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	port := map[string]any{"type": "integer", "minimum": 1, "maximum": 65535}
	profile := map[string]any{
		"type": "object", "additionalProperties": false,
		"required":   []string{"hostname"},
		"oneOf":      []map[string]any{{"required": []string{"credentialRef"}}, {"required": []string{"clientIdFile", "clientSecretFile"}}},
		"properties": map[string]any{"hostname": text, "servername": text, "credentialRef": text, "clientIdFile": text, "clientSecretFile": text},
	}
	return map[string]any{
		"type": "object", "required": []string{"role"}, "additionalProperties": false,
		"properties": map[string]any{
			"role":              map[string]any{"enum": []string{"dial", "connector"}},
			"credentialService": text, "lifecycleService": text, "binary": text, "controlService": text, "tcpService": text, "autoStart": map[string]any{"type": "boolean"},
			"forwardPort": map[string]any{"type": "integer", "minimum": 0, "maximum": 65535},
			"originPort":  port, "metricsPort": port, "tunnelTokenFile": text, "credentialRef": text, "profile": text,
			"profiles": map[string]any{"type": "object", "additionalProperties": profile},
		},
	}
}

// The deployment row declares its instance-specific tcpService in inject.
var Plugin = NewPlugin(CredentialProviders{})

// NewPlugin registers host-provided sources for the corresponding child roles.
func NewPlugin(providers CredentialProviders) *rutis.Definition {
	return rutis.Define(rutis.Plugin[config]{
		Name: "link-cloudflared", Schema: configSchema(),
		Apply: func(row *rutis.Ctx, cfg config) error {
			cfg.providers = providers
			if cfg.CredentialService != "" {
				if !lifecycle.Isolated(row, cfg.CredentialService) {
					return errors.New("credentialService requires isolate")
				}
				if cfg.Role == "connector" {
					var s struct {
						TunnelToken func(context.Context, string) (string, error)
					}
					if err := row.Use(cfg.CredentialService, &s); err != nil {
						return err
					}
					cfg.providers.TunnelToken = s.TunnelToken
				} else {
					var s struct {
						AccessToken func(context.Context, string, string) (accessToken, error)
					}
					if err := row.Use(cfg.CredentialService, &s); err != nil {
						return err
					}
					cfg.providers.AccessToken = func(ctx context.Context, ref, host string) (string, string, error) {
						v, e := s.AccessToken(ctx, ref, host)
						return v.ID, v.Secret, e
					}
				}
			}

			if err := cfg.validate(); err != nil {
				return err
			}
			var tcp *tcpControl
			if cfg.TCPService != "" {
				tcp = new(tcpControl)
				if err := row.Use(cfg.TCPService, tcp); err != nil {
					return err
				}
			}
			life, err := lifecycle.Bind(row, cfg.LifecycleService)
			if err != nil {
				return err
			}
			c := newControl(row, cfg, tcp)
			c.life = life
			if tcp != nil {
				var lease tcpLease
				if err := row.Use(cfg.TCPService, &lease); err == nil {
					c.lease = &lease
				}
			}
			row.Effect(func(ctx context.Context) error { return c.stop(ctx) })
			if cfg.ControlService != "" {
				row.Provide(cfg.ControlService, c)
			}
			if cfg.AutoStart == nil || *cfg.AutoStart {
				return c.Start()
			}
			return nil
		},
	})
}
