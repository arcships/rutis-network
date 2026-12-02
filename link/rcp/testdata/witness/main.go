// Small host fixture with a unique service name per peer.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"

	"github.com/arcships/rutis-network/link/lifecycle"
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
	if err = json.Unmarshal(b, &c); err != nil {
		return c, err
	}
	denied, err := os.ReadFile(i.config.Path + ".revoked")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	if len(denied) != 0 && string(denied) == c.GrantID {
		return rcp.Credentials{}, errors.New("withdrawn grant")
	}
	return c, nil
}

var localIssuer = rutis.Define(rutis.Plugin[issuerConfig]{Name: "rcp-test-issuer", Apply: func(row *rutis.Ctx, c issuerConfig) error {
	row.Provide("device-issuer", &issuer{config: c})
	return nil
}})

// Only the fixture manager can address the isolated lifecycle control.
type monitor struct {
	WaitEvents func(context.Context, lifecycle.Cursor) (lifecycle.Batch, error)
	Revoke     func(context.Context, string, string, uint64) (uint64, error)
}

func (m *monitor) Snapshot(ctx context.Context, after lifecycle.Cursor) (lifecycle.Batch, error) {
	// An empty cursor returns the current snapshot immediately. Avoid a long
	// poll when the assertion asks for an interval with no new events.
	current, err := m.WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil || current.Cursor.Instance != after.Instance {
		return current, err
	}
	if current.Cursor == after {
		current.Gap = false
		return current, nil
	}
	return m.WaitEvents(ctx, after)
}

func (m *monitor) Withdraw(ctx context.Context, grant string) (lifecycle.Cursor, error) {
	b, err := m.WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil {
		return lifecycle.Cursor{}, err
	}
	_, err = m.Revoke(ctx, b.Cursor.Instance, grant, b.Revision)
	return b.Cursor, err
}

var manager = rutis.Define(rutis.Plugin[config]{Name: "rcp-test-manager", Apply: func(row *rutis.Ctx, c config) error {
	var m monitor
	if err := row.Use("device-life", &m); err != nil {
		return err
	}
	row.Provide("record", &m)
	return nil
}})

func main() {
	rutis.Serve(caller, localIssuer, manager, rutis.Define(rutis.Plugin[config]{Name: "rcp-witness", Apply: func(row *rutis.Ctx, c config) error { row.Provide(c.Service, &witness{id: c.Service}); return nil }}))
}
