package grpclink

import (
	"context"
	"github.com/arcships/rutis-network/link/grpc/wire"
	"github.com/arcships/rutis-network/link/tcp"
	"net"
	"testing"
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
	cc, err := client.newConn()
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
		if cc, err := (&Client{config: mixed}).newConn(); err == nil {
			cc.Close()
			t.Fatal("accepted mixed plaintext config")
		}
	}
}
