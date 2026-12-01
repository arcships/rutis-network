package grpclink

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/grpc/wire"
	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

func TestRevokeBearerPreservesSiblingEndpoint(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	id, trust, _ := testIdentities(t)
	identity, err := id.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	identity.ClientAuth = tls.NoClientCert
	type row struct {
		r           *lifecycle.Row
		mark        lifecycle.Batch
		c           wire.LinkClient
		stream      wire.Link_TunnelClient
		opens, ends *atomic.Int32
		auth        context.Context
	}
	start := func(id string) row {
		t.Helper()
		srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(identity.Clone())))
		t.Cleanup(srv.Stop)
		ep, err := RegisterBearer(srv, func(_ context.Context, p string) (string, time.Time, error) {
			if p != id {
				return "", time.Time{}, fmt.Errorf("invalid bearer")
			}
			return id, time.Time{}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		r := lifecycle.New()
		mark := initialEvents(t, r)
		opens, ends := new(atomic.Int32), new(atomic.Int32)
		ep.bound = &binding{row: t.Context(), run: t.Context(), life: r, sessions: tcp.Sessions{Open: func(_ context.Context, f tcp.Far) (tcp.Near, error) {
			opens.Add(1)
			return tcp.Near{Receive: func(_ context.Context, p []byte) error { return f.Send(p) }, End: func(context.Context, tcp.CloseReason) error { ends.Add(1); return nil }}, nil
		}}}
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go srv.Serve(ln)
		roots, err := os.ReadFile(trust.CAFile)
		if err != nil {
			t.Fatal(err)
		}
		dialer := Client{
			config:      ClientConfig{Address: ln.Addr().String(), ServerName: "cloud.test"},
			tlsProvider: &tlsProvider{Material: func(context.Context, string, string) (tlsMaterial, error) { return tlsMaterial{CA: roots}, nil }},
			acquire:     func(context.Context, string) (string, error) { return id, nil },
		}
		cc, err := dialer.newConn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cc.Close() })
		c := wire.NewLinkClient(cc)
		auth, err := dialer.bearerContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Tunnel(auth)
		if err != nil {
			t.Fatal(err)
		}
		h, err := s.Header()
		if err != nil || len(h.Get(admittedHeader)) != 1 {
			t.Fatal(h, err)
		}
		return row{r, mark, c, s, opens, ends, auth}
	}
	echo := func(s wire.Link_TunnelClient) {
		if err := s.Send(&wire.Frame{Payload: []byte("echo")}); err != nil {
			t.Fatal(err)
		}
		p, err := s.Recv()
		if err != nil || string(p.GetPayload()) != "echo" {
			t.Fatal(p, err)
		}
	}
	a, b := start("A"), start("B")
	echo(a.stream)
	echo(b.stream)
	if _, err := a.r.Control().Revoke(ctx, a.mark.Cursor.Instance, "A", a.mark.Revision); err != nil {
		t.Fatal(err)
	}
	e := waitForEnd(t, a.r, a.mark)
	if e.Reason != "revoked" {
		t.Fatal(e)
	}
	if _, err := a.stream.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("revoked stream status", err)
	}
	retry, err := a.c.Tunnel(a.auth)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retry.Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatal("replay", err)
	}
	echo(b.stream)
	if a.opens.Load() != 1 || a.ends.Load() != 1 || b.opens.Load() != 1 || b.ends.Load() != 0 {
		t.Fatal(a.opens.Load(), a.ends.Load(), b.opens.Load(), b.ends.Load())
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
