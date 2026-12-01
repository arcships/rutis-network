// The two test services intentionally implement disjoint methods.
package main

import (
	"errors"
	"github.com/arcships/rutis/go/rutis"
)

type config struct {
	Address string            `json:"address"`
	PEM     map[string][]byte `json:"pem"`
}
type client struct{ config }

func (c client) Material(role, address string) (map[string][]byte, error) {
	if role != "dial" || address != c.Address {
		return nil, errors.New("wrong TLS scope")
	}
	return c.PEM, nil
}

func (c client) Acquire(address string) (string, error) {
	if address != c.Address {
		return "", errors.New("wrong address")
	}
	return "fixture-token", nil
}

type issuer struct{ config }

func (i issuer) Material(role, address string) (map[string][]byte, error) {
	if role != "listen" || address != i.Address {
		return nil, errors.New("wrong TLS scope")
	}
	return i.PEM, nil
}

func (issuer) Redeem(path, token string) (map[string]string, error) {
	if path != "/rutis" || token != "fixture-token" {
		return nil, errors.New("denied")
	}
	return map[string]string{"grant": "fixture"}, nil
}
func main() {
	rutis.Serve(
		rutis.Define(rutis.Plugin[config]{Name: "test-wss-client", Apply: func(row *rutis.Ctx, c config) error { row.Provide("tokens", client{c}); return nil }}),
		rutis.Define(rutis.Plugin[config]{Name: "test-wss-issuer", Apply: func(row *rutis.Ctx, c config) error { row.Provide("tokens", issuer{c}); return nil }}))
}
