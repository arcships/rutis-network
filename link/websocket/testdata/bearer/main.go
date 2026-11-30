// The two test services intentionally implement disjoint methods.
package main

import (
	"errors"
	"github.com/arcships/rutis/go/rutis"
)

type config struct {
	Address string `json:"address"`
}
type client struct{ address string }

func (c client) Acquire(address string) (string, error) {
	if address != c.address {
		return "", errors.New("wrong address")
	}
	return "fixture-token", nil
}

type issuer struct{}

func (issuer) Redeem(path, token string) (map[string]string, error) {
	if path != "/rutis" || token != "fixture-token" {
		return nil, errors.New("denied")
	}
	return map[string]string{"grant": "fixture"}, nil
}
func main() {
	rutis.Serve(
		rutis.Define(rutis.Plugin[config]{Name: "test-wss-client", Apply: func(row *rutis.Ctx, c config) error { row.Provide("tokens", client{c.Address}); return nil }}),
		rutis.Define(rutis.Plugin[config]{Name: "test-wss-issuer", Apply: func(row *rutis.Ctx, c config) error { row.Provide("tokens", issuer{}); return nil }}))
}
