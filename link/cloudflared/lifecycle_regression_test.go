package cloudflared

import (
	"context"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
)

func TestRevokeAccessGrantPreservesSiblingForwarder(t *testing.T) {
	t.Setenv("TUNNEL_TOKEN", "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	startRow := func(id string) (*control, lifecycle.Batch, net.Conn) {
		port := 0
		cfg := config{Role: "dial", Binary: exe, ForwardPort: &port, Profile: "lab", Profiles: map[string]profile{"lab": {Hostname: "lab.example.com", CredentialRef: id}}}
		cfg.providers.AccessToken = func(_ context.Context, ref, host string) (string, string, error) {
			if ref != id || host != "lab.example.com" {
				t.Error("wrong scope", ref, host)
			}
			return "fixture-id", "fixture-secret", nil
		}
		if err := cfg.validate(); err != nil {
			t.Fatal(err)
		}
		c := newControl(t.Context(), cfg, nil)
		c.life = lifecycle.New()
		mark := initialEvents(t, c.life)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Stop() })
		s := waitState(t, c, func(s snapshot) bool { return s.Phase == "listening" })
		conn, err := net.DialTimeout("tcp", loopback(s.BoundPort), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return c, mark, conn
	}
	echo := func(c net.Conn) {
		c.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil || string(b) != "ping" {
			t.Fatal(string(b), err)
		}
	}
	a, mark, ca := startRow("A")
	_, _, cb := startRow("B")
	echo(ca)
	echo(cb)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, err := a.life.Control().Revoke(ctx, mark.Cursor.Instance, "A", mark.Revision); err != nil {
		t.Fatal(err)
	}
	e := waitForEnd(t, a.life, mark)
	if e.Reason != "revoked" {
		t.Fatal(e)
	}
	ca.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	if _, err := ca.Read(b[:]); err != io.EOF {
		t.Fatalf("A EOF: %v", err)
	}
	echo(cb)
	history, err := a.life.Control().WaitEvents(ctx, mark.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, v := range history.Events {
		if v.Connection == e.Connection && v.Stage == "ended" {
			n++
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
}

func TestCredentialFailureEndsForwardingAttempt(t *testing.T) {
	for _, role := range []string{"access", "connector"} {
		t.Run(role, func(t *testing.T) {
			cfg := config{CredentialRef: "A"}
			cfg.providers.TunnelToken = func(context.Context, string) (string, error) { return "", nil }
			cfg.providers.AccessToken = func(context.Context, string, string) (string, string, error) { return "", "", nil }
			c := newControl(t.Context(), cfg, nil)
			c.life = lifecycle.New()
			mark := initialEvents(t, c.life)
			var err error
			if role == "connector" {
				err = c.runConnector(t.Context(), "fixture-must-not-run")
			} else {
				local, peer := net.Pipe()
				defer peer.Close()
				err = c.stream(t.Context(), local, "fixture-must-not-run", profile{Hostname: "lab.example.com", CredentialRef: "A"})
			}
			if err == nil || err.Error() != "invalid-credentials" {
				t.Fatal(err)
			}
			e := waitForEnd(t, c.life, mark)

			if e.Reason != "invalid-credentials" {
				t.Fatalf("ended reason = %q, want invalid-credentials", e.Reason)
			}
		})
	}
}

func initialEvents(t *testing.T, r *lifecycle.Row) lifecycle.Batch {
	t.Helper()
	b, err := r.Control().WaitEvents(t.Context(), lifecycle.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func waitForEnd(t *testing.T, r *lifecycle.Row, mark lifecycle.Batch) lifecycle.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		b, err := r.Control().WaitEvents(ctx, mark.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		mark = b
		for _, e := range b.Events {
			if e.Stage == "ended" {
				return e
			}
		}
	}
}
