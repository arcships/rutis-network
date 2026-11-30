// Package libp2p connects one authenticated libp2p stream to a rutis session.
package libp2p

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
)

type config struct {
	Reconnect         bool   `json:"reconnect,omitempty"`
	LifecycleService  string `json:"lifecycleService,omitempty"`
	ConfirmAdmission  bool   `json:"confirmAdmission,omitempty"`
	CredentialService string `json:"credentialService,omitempty"`
	localKey          []byte
	KeyFile           string `json:"keyFile"`
	Dial              string `json:"dial,omitempty"`
	Listen            string `json:"listen,omitempty"`
	AllowPeer         string `json:"allowPeer,omitempty"`
	Relay             string `json:"relay,omitempty"`
	ControlService    string `json:"controlService,omitempty"`
}

func rowSchema() map[string]any {
	variant := func(required []string, optional ...string) map[string]any {
		fields := map[string]any{"credentialService": map[string]any{"type": "string"}, "lifecycleService": map[string]any{"type": "string"}, "confirmAdmission": map[string]any{"type": "boolean"}, "controlService": map[string]any{"type": "string"}}
		for _, name := range append(required, optional...) {
			fields[name] = map[string]any{"type": "string"}
		}
		if slices.Contains(required, "dial") {
			fields["reconnect"] = map[string]any{"type": "boolean"}
		}
		return map[string]any{"type": "object", "properties": fields, "required": required, "additionalProperties": false}
	}
	return map[string]any{"type": "object", "oneOf": []any{
		variant([]string{"credentialService", "dial"}), variant([]string{"credentialService", "listen", "allowPeer"}, "relay"), variant([]string{"keyFile", "dial"}),
		variant([]string{"keyFile", "listen", "allowPeer"}, "relay"),
	}}
}

type settings struct {
	reconnect   bool
	confirm     bool
	key         crypto.PrivKey
	dial        *peer.AddrInfo
	listen      ma.Multiaddr
	allowed     peer.ID
	relay       *peer.AddrInfo
	circuitAddr string
	circuit     bool
}

func addressedPeer(value string) (*peer.AddrInfo, error) {
	info, err := peer.AddrInfoFromString(value)
	if err != nil || len(info.Addrs) == 0 {
		return nil, errors.New("expected a multiaddr with a transport address and a final /p2p/<peer-id>")
	}
	return info, nil
}

func (c config) parse() (settings, error) {
	s := settings{confirm: c.ConfirmAdmission, reconnect: c.Reconnect}
	if c.Reconnect && c.Listen != "" {
		return s, errors.New("reconnect is a dial setting")
	}
	if (c.Dial == "") == (c.Listen == "") {
		return s, errors.New("set exactly one of dial and listen")
	}
	if strings.TrimSpace(c.ControlService) != c.ControlService || strings.ContainsAny(c.ControlService, "#\x00\r\n") || strings.HasPrefix(c.ControlService, "rutis/") {
		return s, errors.New("invalid controlService name")
	}
	var err error
	if c.Listen != "" {
		if s.listen, err = ma.NewMultiaddr(c.Listen); err != nil {
			return s, fmt.Errorf("listen: %w", err)
		}
		if s.allowed, err = peer.Decode(c.AllowPeer); err != nil {
			return s, errors.New("listen requires a valid allowPeer")
		}
		if c.Relay != "" {
			if s.relay, err = addressedPeer(c.Relay); err != nil {
				return s, fmt.Errorf("relay: %w", err)
			}
			s.circuitAddr = s.relay.Addrs[0].String() + "/p2p/" + s.relay.ID.String() + "/p2p-circuit"
		}
	} else {
		if c.AllowPeer != "" || c.Relay != "" {
			return s, errors.New("allowPeer and relay are listener settings")
		}
		if s.dial, err = addressedPeer(c.Dial); err != nil {
			return s, fmt.Errorf("dial: %w", err)
		}
		_, err = s.dial.Addrs[0].ValueForProtocol(ma.P_CIRCUIT)
		s.circuit = err == nil
	}
	data := c.localKey
	if c.CredentialService == "" {
		data, err = os.ReadFile(c.KeyFile)
	} else if c.KeyFile != "" {
		return s, errors.New("choose one identity source")
	}
	if err != nil {
		return s, fmt.Errorf("keyFile: %w", err)
	}
	s.key, err = crypto.UnmarshalPrivateKey(data)
	if err != nil {
		return s, errors.New("keyFile: invalid libp2p private key")
	}
	return s, nil
}

// GenerateKey creates a new libp2p identity without overwriting an existing one.
func GenerateKey(path string) (peer.ID, error) {
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return "", err
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return "", err
	}
	data, err := crypto.MarshalPrivateKey(key)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		os.Remove(path)
		return "", err
	}
	return id, nil
}
