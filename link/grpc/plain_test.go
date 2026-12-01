package grpclink

import (
	"context"
	"crypto/tls"
	"errors"
	"github.com/arcships/rutis-network/link/grpc/wire"
	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"io"
	"net"
	"testing"
	"time"
)

func TestPlainTunnelAndCredentialIsolation(t *testing.T) {
	server, ep := NewPlainServer()
	if len(server.GetServiceInfo()) != 1 {
		t.Fatal("unexpected services on anonymous ingress")
	}
	run, cancel := context.WithCancel(t.Context())
	defer cancel()
	ep.bound = &binding{row: t.Context(), run: run, cancel: cancel, sessions: tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
		return tcp.Near{End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
	}}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve(ln)
	defer server.Stop()
	cfg := ClientConfig{Plaintext: true, Address: ln.Addr().String()}
	client := &Client{config: cfg}
	cc, err := client.newConn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	stream, err := wire.NewLinkClient(cc).Tunnel(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	md, err := stream.Header()
	if err != nil || len(md.Get(admittedHeader)) != 1 || md.Get(admittedHeader)[0] != "1" {
		t.Fatalf("no admission: %v %v", md, err)
	}
	for _, mixed := range []ClientConfig{{Plaintext: true, Identity: Identity{CAFile: "ca"}}, {Plaintext: true, Cloud: &CloudConfig{BearerFile: "token"}}, {Plaintext: true, ServerName: "server"}} {
		if cc, err := (&Client{config: mixed}).newConn(t.Context()); err == nil {
			cc.Close()
			t.Fatal("accepted mixed plaintext config")
		}
	}
}

func TestBearerTLSRevokeAndReplay(t *testing.T) {
	identity, device, _ := testIdentities(t)
	tc, err := identity.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	tc.ClientAuth = tls.NoClientCert
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tc)))
	defer srv.Stop()
	ep, err := RegisterBearer(srv, func(ctx context.Context, proof string) (string, time.Time, error) {
		if proof == "valid" {
			return "device", time.Time{}, nil
		}
		return "", time.Time{}, errors.New("invalid")
	})
	if err != nil {
		t.Fatal(err)
	}
	r := lifecycle.New()
	ep.bound = &binding{row: t.Context(), run: t.Context(), life: r, sessions: tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
		return tcp.Near{End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
	}}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	cc, err := dial(Identity{CAFile: device.CAFile}, ln.Addr().String(), "cloud.test", false)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	authorized := metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer valid")
	s, err := wire.NewLinkClient(cc).Tunnel(authorized)
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.Header()
	if err != nil || len(h.Get(admittedHeader)) != 1 {
		t.Fatalf("ack %v %v", h, err)
	}
	b, _ := r.Control().WaitEvents(ctx, lifecycle.Cursor{})
	if _, err = r.Control().Revoke(ctx, b.Cursor.Instance, "device", b.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Recv(); err == nil {
		t.Fatal("active stream remains")
	}
	retry, err := wire.NewLinkClient(cc).Tunnel(authorized)
	if err != nil {
		t.Fatal(err)
	}
	h, _ = retry.Header()
	if len(h.Get(admittedHeader)) != 0 {
		t.Fatal("revoked grant got ack")
	}
	if _, err = retry.Recv(); err == nil || err == io.EOF {
		t.Fatal(err)
	}
}
