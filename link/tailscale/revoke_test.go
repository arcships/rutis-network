package tailscale

import (
	"context"
	"encoding/json"
	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"net"
	"net/http"
	"net/netip"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/netutil"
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

type taggedTestConn struct{ net.Conn }

func (taggedTestConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(100, 64, 0, 2), Port: 7443}
}

func TestTaggedLookupCannotCrossReauthorization(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	started, release := make(chan struct{}), make(chan struct{})
	n := &tailnet{life: lifecycle.New(), api: testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		json.NewEncoder(w).Encode(apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "node", Tags: []string{"tag:host"}, Addresses: []netip.Prefix{netip.MustParsePrefix("100.64.0.2/32")}}})
	})}
	left, right := net.Pipe()
	defer right.Close()
	listener := netutil.NewOneConnListener(taggedTestConn{left}, nil)
	defer listener.Close()
	queue := make(chan incomingPeer, 1)
	go n.acceptTagged(ctx, listener, "tag:host", queue)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	control := n.life.Control()
	snap, err := control.WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := control.Revoke(ctx, snap.Cursor.Instance, "node", snap.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = control.SetGrant(ctx, snap.Cursor.Instance, "node", rev, true); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case peer, ok := <-queue:
		if ok {
			peer.discard("closed")
			t.Fatal("lookup from the previous grant revision was admitted")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
