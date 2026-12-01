// Small host fixture with a unique service name per peer.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"

	"github.com/arcships/rutis-network/link/rcp"
	"github.com/arcships/rutis/go/rutis"
)

type witness struct {
	id    string
	calls atomic.Int32
}

func (w *witness) Reflect(value string) string { w.calls.Add(1); return value }
func (w *witness) Count() int                  { return int(w.calls.Load()) }

// Invoke a mobile service inside the host; only a small status crosses the CLI socket.
type remoteProbe struct {
	Reflect func(context.Context, string) (string, error)
	Count   func(context.Context) (int, error)
}

func (p *remoteProbe) Ready() bool { return true }
func (p *remoteProbe) Ping(ctx context.Context) (bool, error) {
	const value = "after-sibling-revoked"
	got, err := p.Reflect(ctx, value)
	return got == value, err
}

func (p *remoteProbe) Check(ctx context.Context) (bool, error) {
	const size = 17 << 20
	const pattern = "visible-only-at-the-rutis-endpoints-go/"
	value := strings.Repeat(pattern, size/len(pattern)+1)[:size]
	got, err := p.Reflect(ctx, value)
	if err != nil {
		return false, err
	}
	if got != value {
		return false, errors.New("wrong echo")
	}
	count, err := p.Count(ctx)
	return count == 1, err
}

var caller = rutis.Define(rutis.Plugin[config]{Name: "rcp-test-caller", Apply: func(row *rutis.Ctx, c config) error {
	var peer remoteProbe
	if err := row.Use(c.Service, &peer); err != nil {
		return err
	}
	if c.Driver == "" {
		c.Driver = "driver"
	}
	row.Provide(c.Driver, &peer)
	return nil
}})

func (w *witness) Echo(value string) string { return w.id + " " + value }
func (w *witness) Blob(size int) string     { return strings.Repeat("a", size) }

type config struct {
	Driver  string `json:"driver"`
	Service string `json:"service"`
}

type issuerConfig struct {
	UnavailableAttempts int32  `json:"unavailableAttempts"`
	Path                string `json:"path"`
	LinkID              string `json:"linkId"`
}
type issuer struct {
	config issuerConfig
	calls  atomic.Int32
}

func (i *issuer) Acquire(linkID string) (rcp.Credentials, error) {
	var c rcp.Credentials
	if linkID != i.config.LinkID {
		return c, errors.New("unknown link")
	}
	if i.calls.Add(1) <= i.config.UnavailableAttempts {
		return c, rcp.ErrProviderUnavailable
	}
	b, err := os.ReadFile(i.config.Path)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

var localIssuer = rutis.Define(rutis.Plugin[issuerConfig]{Name: "rcp-test-issuer", Apply: func(row *rutis.Ctx, c issuerConfig) error {
	row.Provide("device-issuer", &issuer{config: c})
	return nil
}})

func main() {
	rutis.Serve(caller, localIssuer, rutis.Define(rutis.Plugin[config]{Name: "rcp-witness", Apply: func(row *rutis.Ctx, c config) error { row.Provide(c.Service, &witness{id: c.Service}); return nil }}))
}
