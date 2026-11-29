package tailscale

import (
	"context"
	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"net"
	"net/http"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"testing"
	"time"
)

func TestRevokeNamedNodeKeepsSiblingOnline(t *testing.T) {
	life := lifecycle.New()
	node := &ipnstate.PeerStatus{ID: "A", InNetworkMap: true}
	n := &tailnet{life: life, api: testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) { serveTestStatus(w, node) }), tagged: true}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	opened := make(chan struct{}, 2)
	got := make(chan string, 2)
	sessions := tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
		opened <- struct{}{}
		return tcp.Near{Receive: func(_ context.Context, p []byte) error { got <- string(p); return nil }, End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
	}}
	start := func(id string) (net.Conn, <-chan error) {
		p, q := net.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- n.peerSession(ctx, ctx, sessions, &verifiedConn{p, &tailcfg.Node{StableID: tailcfg.StableNodeID(id)}}, id)
		}()
		return q, done
	}
	a, ended := start("A")
	defer a.Close()
	b, _ := start("B")
	defer b.Close()
	for range 2 {
		select {
		case <-opened:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	before, _ := life.Control().WaitEvents(ctx, lifecycle.Cursor{})
	if _, err := life.Control().Revoke(ctx, before.Cursor.Instance, "A", before.Revision); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := b.Write([]byte{0, 0, 0, 1, 'B'}); err != nil {
		t.Fatal(err)
	}
	if msg := <-got; msg != "B" {
		t.Fatal(msg)
	}
	retry, denied := start("A")
	defer retry.Close()
	if err := <-denied; err != lifecycle.ErrRevoked {
		t.Fatal("revoked node re-entered", err)
	}
}
