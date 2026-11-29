// Small host fixture with a unique service name per peer.
package main

import (
	"encoding/json"
	"errors"
	"github.com/arcships/rutis-network/link/rcp"
	"github.com/arcships/rutis/go/rutis"
	"os"
	"strings"
)

type witness struct{ id string }

func (w *witness) Echo(value string) string { return w.id + " " + value }
func (w *witness) Blob(size int) string     { return strings.Repeat("a", size) }

type config struct {
	Service string `json:"service"`
}

type issuerConfig struct {
	Path   string `json:"path"`
	LinkID string `json:"linkId"`
}
type issuer struct{ config issuerConfig }

func (i *issuer) Acquire(linkID string) (rcp.Credentials, error) {
	var c rcp.Credentials
	if linkID != i.config.LinkID {
		return c, errors.New("unknown link")
	}
	b, err := os.ReadFile(i.config.Path)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

var localIssuer = rutis.Define(rutis.Plugin[issuerConfig]{Name: "rcp-test-issuer", Apply: func(row *rutis.Ctx, c issuerConfig) error { row.Provide("device-issuer", &issuer{c}); return nil }})

func main() {
	rutis.Serve(localIssuer, rutis.Define(rutis.Plugin[config]{Name: "rcp-witness", Apply: func(row *rutis.Ctx, c config) error { row.Provide(c.Service, &witness{id: c.Service}); return nil }}))
}
