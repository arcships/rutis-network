// Package mqtt exposes MQTT 5 topic operations as a local rutis service.
package mqtt

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis/go/rutis"
)

type subscription struct {
	Filter string `json:"filter"`
	QoS    byte   `json:"qos"`
}

type config struct {
	Service       string         `json:"service"`
	Broker        string         `json:"broker"`
	ClientID      string         `json:"clientID"`
	Username      string         `json:"username,omitempty"`
	PasswordFile  string         `json:"passwordFile,omitempty"`
	CA            string         `json:"ca,omitempty"`
	Subscriptions []subscription `json:"subscriptions,omitempty"`
	PublishTopics []string       `json:"publishTopics,omitempty"`
	Expiry        uint32         `json:"sessionExpirySeconds,omitempty"`
	ResumeOnStart bool           `json:"resumeOnStart,omitempty"`
	ClearOnUnload bool           `json:"clearOnUnload,omitempty"`
	Queue         int            `json:"queue,omitempty"`
}

type target struct {
	address  string
	tls      *tls.Config
	password []byte
}

var Plugin = rutis.Define(rutis.Plugin[config]{
	Name: "protocol-mqtt", Schema: schema(),
	Apply: func(row *rutis.Ctx, c config) error {
		if !lifecycle.Isolated(row, c.Service) {
			return errors.New("MQTT service requires a local isolate")
		}
		s, err := newService(row, c)
		if err != nil {
			return err
		}
		row.Go(s.run)
		row.Provide(c.Service, s)
		return nil
	},
})

func schema() map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	flag := map[string]any{"type": "boolean"}
	sub := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"filter", "qos"},
		"properties": map[string]any{"filter": text, "qos": map[string]any{"enum": []int{0, 1}}}}
	return map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"service", "broker", "clientID"},
		"properties": map[string]any{
			"service": text, "broker": text, "clientID": text, "username": text, "passwordFile": text, "ca": text,
			"subscriptions":        map[string]any{"type": "array", "items": sub, "maxItems": 256},
			"publishTopics":        map[string]any{"type": "array", "items": text, "uniqueItems": true},
			"sessionExpirySeconds": map[string]any{"type": "integer", "minimum": 0, "maximum": 4294967295},
			"resumeOnStart":        flag, "clearOnUnload": flag,
			"queue": map[string]any{"type": "integer", "minimum": 1, "maximum": 256},
		}}
}

func validText(s string) bool {
	return len(s) > 0 && len(s) <= 65535 && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
func validTopic(s string) bool { return validText(s) && !strings.ContainsAny(s, "+#") }
func validFilter(filter string) bool {
	if !validText(filter) || strings.HasPrefix(filter, "$share/") {
		return false
	}
	parts := strings.Split(filter, "/")
	for i, p := range parts {
		if strings.ContainsAny(p, "+#") && p != "+" && !(p == "#" && i == len(parts)-1) {
			return false
		}
	}
	return true
}

// A restored session may contain older subscriptions for this client ID.
// Deliver only messages that match the current row's configured filters.
func (c config) accepts(topic string) bool {
	if !validTopic(topic) {
		return false
	}
	for _, sub := range c.Subscriptions {
		f := sub.Filter
		if strings.HasPrefix(topic, "$") && !strings.HasPrefix(f, "$") {
			continue
		}
		rest := topic
		for {
			if f == "#" {
				return true
			}
			part, more, hasMore := strings.Cut(f, "/")
			level, tail, hasTail := strings.Cut(rest, "/")
			if part != "+" && part != level {
				break
			}
			if !hasTail {
				if !hasMore || more == "#" {
					return true
				}
				break
			}
			if !hasMore {
				break
			}
			f, rest = more, tail
		}
	}
	return false
}

func (c config) prepare() (target, error) {
	var t target
	u, err := url.Parse(c.Broker)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "mqtt" && u.Scheme != "mqtts") {
		return t, errors.New("broker must be mqtt://host:port or mqtts://host:port")
	}
	port, e := strconv.ParseUint(u.Port(), 10, 16)
	if e != nil || port == 0 {
		return t, errors.New("broker port required")
	}
	t.address = net.JoinHostPort(u.Hostname(), u.Port())
	if !validText(c.ClientID) || c.Queue < 1 || c.Queue > 256 ||
		len(c.Subscriptions) > 256 || len(c.Subscriptions)+len(c.PublishTopics) == 0 {
		return t, errors.New("expected clientID, queue in 1..256 and at least one subscription or publish topic")
	}
	seen := make(map[string]bool)
	for _, sub := range c.Subscriptions {
		if !validFilter(sub.Filter) || sub.QoS > 1 || seen[sub.Filter] {
			return t, errors.New("expected unique ordinary filters and QoS 0 or 1")
		}
		seen[sub.Filter] = true
	}
	for _, topic := range c.PublishTopics {
		if !validTopic(topic) {
			return t, errors.New("expected exact publish topic")
		}
	}
	if c.Username != "" && !validText(c.Username) {
		return t, errors.New("invalid username")
	}
	if c.PasswordFile != "" {
		if c.Username == "" {
			return t, errors.New("passwordFile requires username")
		}
		b, err := os.ReadFile(c.PasswordFile)
		if err != nil || len(b) > 65535 {
			return t, errors.New("cannot load MQTT password")
		}
		t.password = b
	}
	if u.Scheme == "mqtts" {
		t.tls = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}
		if c.CA != "" {
			b, e := os.ReadFile(c.CA)
			t.tls.RootCAs = x509.NewCertPool()
			if e != nil || !t.tls.RootCAs.AppendCertsFromPEM(b) {
				return t, errors.New("cannot load MQTT CA")
			}
		}
	} else if c.CA != "" {
		return t, errors.New("CA requires mqtts")
	}
	return t, nil
}
