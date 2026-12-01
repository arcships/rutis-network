package tailscale

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/views"
)

// Give real loopback streams the remote addresses advertised in the test netmap.
type peerAddrConn struct {
	net.Conn
	addr net.Addr
}

func (c peerAddrConn) RemoteAddr() net.Addr { return c.addr }

type peerAddrListener struct {
	net.Listener
	sources []netip.Addr
}

func (l *peerAddrListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	ip := l.sources[0]
	l.sources = l.sources[1:]
	return peerAddrConn{conn, net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, 7443))}, nil
}

// Read from the pre-change cursor so the assertion also covers event replay.
func waitForEnd(t *testing.T, ctx context.Context, ctrl *lifecycle.Control, cursor lifecycle.Cursor, id, reason string) {
	t.Helper()
	for {
		batch, err := ctrl.WaitEvents(ctx, cursor)
		if err != nil || batch.Gap {
			t.Fatalf("waiting for connection %s: gap=%t, error=%v", id, batch.Gap, err)
		}
		var ended []lifecycle.Event
		for _, event := range batch.Events {
			if event.Connection == id && event.Stage == "ended" {
				ended = append(ended, event)
			}
		}
		if len(ended) != 0 {
			if len(ended) != 1 || ended[0].Reason != reason {
				t.Fatalf("connection %s: got %+v, want one ended/%s", id, ended, reason)
			}
			return
		}
		cursor = batch.Cursor
	}
}

func TestTaggedMembershipEnds(t *testing.T) {
	for _, tc := range []struct{ change, reason string }{
		{"tag-removed", "revoked"},
		{"withdrawal-then-close", "revoked"},
		{"expired", "online-expired"},
		{"new-address", "closed"},
		{"daemon-unavailable", "closed"},
		{"queued-tag-removed", "revoked"},
		{"queued-old-address", "closed"},
		{"queued-control-close", "closed"},
		{"queued-host-revoke", "revoked"},
	} {
		t.Run(tc.change, func(t *testing.T) { testMemberEnd(t, tc.change, tc.reason) })
	}
}

func testMemberEnd(t *testing.T, change, reason string) {
	const tag = "tag:worker"
	ipA, ipB := netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.64.0.3")
	v6 := netip.MustParseAddr("fd7a:115c:a1e0::3")
	keyA, keyB := key.NewNode().Public(), key.NewNode().Public()
	changed := make(chan struct{})
	tags := views.SliceOf([]string{tag})
	api := testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/localapi/v0/watch-ipn-bus":
			serveTestNotification(w, r, changed, ipn.Notify{PeersChanged: []*tailcfg.Node{{ID: 1}}})
		case "/localapi/v0/status":
			a := &ipnstate.PeerStatus{ID: "A", InNetworkMap: true, TailscaleIPs: []netip.Addr{ipA}, Tags: &tags}
			b := &ipnstate.PeerStatus{ID: "B", InNetworkMap: true, TailscaleIPs: []netip.Addr{ipB, v6}, Tags: &tags, CurAddr: "192.0.2.1:41641"}
			select {
			case <-changed:
				// B only changes address order and switches from direct to DERP.
				b.TailscaleIPs, b.CurAddr, b.Relay = []netip.Addr{v6, ipB}, "", "test"
				switch change {
				case "expired":
					a.Expired = true
				case "new-address", "queued-old-address":
					a.TailscaleIPs = []netip.Addr{ipB.Next()}
				case "daemon-unavailable":
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				default:
					a.Tags = nil
				}
			default:
			}
			json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{ID: "listener"},
				TailscaleIPs: []netip.Addr{ipA.Prev()}, Peer: map[key.NodePublic]*ipnstate.PeerStatus{keyA: a, keyB: b}})
		case "/localapi/v0/whois":
			src, err := netip.ParseAddrPort(r.URL.Query().Get("addr"))
			if err != nil {
				t.Error(err)
				return
			}
			id := tailcfg.StableNodeID("A")
			if src.Addr() == ipB {
				id = "B"
			}
			peer := &tailcfg.Node{StableID: id, Tags: []string{tag}, Addresses: []netip.Prefix{netip.PrefixFrom(src.Addr(), 32)}}
			json.NewEncoder(w).Encode(apitype.WhoIsResponse{Node: peer})
		default:
			http.NotFound(w, r)
		}
	})
	pending := strings.HasPrefix(change, "queued-")
	holdFirstEnd := pending || change == "withdrawal-then-close"
	n := &tailnet{api: api, life: lifecycle.New(), tagged: true, independent: !pending}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	release, ending := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var opens atomic.Int32
	sessions := tcp.Sessions{Open: func(_ context.Context, far tcp.Far) (tcp.Near, error) {
		first := opens.Add(1) == 1
		return tcp.Near{
			Receive: func(_ context.Context, p []byte) error { return far.Send(p) },
			End: func(context.Context, tcp.CloseReason) error {
				if first && holdFirstEnd {
					close(ending)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				return nil
			},
		}, nil
	}}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		n.runTagged(ctx, sessions, tag, 0, &peerAddrListener{ln, []netip.Addr{ipA, ipB, ipA}})
	}()
	defer func() { resume(); cancel(); <-stopped }()
	dial := func() net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp4", ln.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a := dial()
	checkStreamEcho(t, a, 'a')
	b := dial()
	checkStreamEcho(t, b, 'b')
	ctrl := n.life.Control()
	before, err := ctrl.WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil || len(before.Active) != 2 {
		t.Fatalf("active nodes: %+v, %v", before, err)
	}
	var idA, idB string
	for _, e := range before.Active {
		switch e.Grant {
		case "A":
			idA = e.Connection
		case "B":
			idB = e.Connection
		}
	}
	target := idA
	stream := a
	if pending {
		stream = dial()
		select {
		case <-ending:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		batch, err := ctrl.WaitEvents(ctx, before.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		target = ""
		for _, e := range batch.Active {
			if e.Grant == "A" && e.Connection != idA && e.Stage == "authorized" {
				target = e.Connection
			}
		}
		if target == "" {
			t.Fatalf("missing queued candidate: %+v", batch)
		}
	}
	// Commit a control decision without waiting for the old Near.End to
	// finish. Its later cleanup must retain the first terminal reason.
	noWait, cancelWait := context.WithCancel(ctx)
	cancelWait()
	switch change {
	case "queued-control-close":
		wait, cancel := context.WithTimeout(ctx, time.Second)
		err := ctrl.Close(wait, before.Cursor.Instance, target)
		cancel()
		if err != nil {
			t.Fatalf("closing queued candidate while old Near.End is blocked: %v", err)
		}
	case "queued-host-revoke":
		if _, err := ctrl.Revoke(noWait, before.Cursor.Instance, "A", before.Revision); !errors.Is(err, context.Canceled) {
			t.Fatalf("revoke while old Near.End is blocked: %v", err)
		}
	case "withdrawal-then-close":
		close(changed)
		select {
		case <-ending:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := ctrl.Close(noWait, before.Cursor.Instance, idA); !errors.Is(err, context.Canceled) {
			t.Fatalf("close while revoked Near.End is blocked: %v", err)
		}
		resume()
	default:
		close(changed)
	}
	waitForEnd(t, ctx, ctrl, before.Cursor, target, reason)
	stream.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := stream.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("retired stream: %v", err)
	}
	if change == "daemon-unavailable" {
		waitForEnd(t, ctx, ctrl, before.Cursor, idB, "closed")
	} else {
		checkStreamEcho(t, b, 'B')
	}
	if pending {
		resume()
		waitForEnd(t, ctx, ctrl, before.Cursor, idA, "replaced")
	}
	if got := opens.Load(); got != 2 {
		t.Fatalf("sessions.open called %d times, want 2", got)
	}
}

func TestTaggedDiscoveryUsesCurrentAddressOrderOnReconnect(t *testing.T) {
	const tag = "tag:worker"
	v4 := netip.MustParseAddr("100.64.0.2")
	v6 := netip.MustParseAddr("fd7a:115c:a1e0::2")
	sibling := netip.MustParseAddr("100.64.0.3")
	keyA, keyB := key.NewNode().Public(), key.NewNode().Public()
	tags := views.SliceOf([]string{tag})
	changed := make(chan struct{})
	api := testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/localapi/v0/watch-ipn-bus":
			serveTestNotification(w, r, changed, ipn.Notify{PeersChanged: []*tailcfg.Node{{ID: 1}}})
		case "/localapi/v0/status":
			a := &ipnstate.PeerStatus{ID: "A", InNetworkMap: true, Tags: &tags, TailscaleIPs: []netip.Addr{v4, v6}}
			peers := map[key.NodePublic]*ipnstate.PeerStatus{keyA: a}
			select {
			case <-changed:
				a.TailscaleIPs = []netip.Addr{v6, v4}
				peers[keyB] = &ipnstate.PeerStatus{ID: "B", InNetworkMap: true, Tags: &tags, TailscaleIPs: []netip.Addr{sibling}}
			default:
			}
			json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{ID: "host"}, TailscaleIPs: []netip.Addr{v4.Prev()}, Peer: peers})
		case "/localapi/v0/whois":
			addr, err := netip.ParseAddrPort(r.URL.Query().Get("addr"))
			if err != nil {
				t.Error(err)
				return
			}
			ip := addr.Addr()
			id := tailcfg.StableNodeID("A")
			if ip == sibling {
				id = "B"
			}
			node := &tailcfg.Node{StableID: id, Tags: []string{tag}, Addresses: []netip.Prefix{netip.PrefixFrom(ip, ip.BitLen())}}
			json.NewEncoder(w).Encode(apitype.WhoIsResponse{Node: node})
		default:
			http.NotFound(w, r)
		}
	})
	type dial struct {
		ip   string
		peer net.Conn
	}
	calls := make(chan dial)
	n := &tailnet{api: api, life: lifecycle.New(), tagged: true, dialIP: func(ctx context.Context, host string, _ uint16) (net.Conn, error) {
		local, remote := net.Pipe()
		select {
		case calls <- dial{host, remote}:
			return local, nil
		case <-ctx.Done():
			local.Close()
			remote.Close()
			return nil, ctx.Err()
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.runTagged(ctx, streamEchoService(make(chan struct{}, 3)), tag, defaultPort, nil)
	}()
	defer func() { cancel(); <-done }()
	next := func(want netip.Addr) net.Conn {
		t.Helper()
		select {
		case call := <-calls:
			t.Cleanup(func() { call.peer.Close() })
			if call.ip != want.String() {
				t.Fatalf("dialed %s, want %s", call.ip, want)
			}
			return call.peer
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	first := next(v4)
	checkStreamEcho(t, first, 'a')
	close(changed)
	// B is only scheduled after the updated map has been reconciled.
	b := next(sibling)
	checkStreamEcho(t, b, 'b')
	checkStreamEcho(t, first, 'A')
	first.Close()
	checkStreamEcho(t, next(v6), 'R')
	checkStreamEcho(t, b, 'B')
}
