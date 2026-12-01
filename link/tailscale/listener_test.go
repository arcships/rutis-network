package tailscale

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
	"tailscale.com/types/views"
)

func TestListenerConnectionPolicy(t *testing.T) {
	for _, mode := range []string{"allowPeer", "allowTag"} {
		for _, policy := range []string{"replace", "independent"} {
			t.Run(mode+"/"+policy, func(t *testing.T) {
				exerciseConnections(t, mode == "allowTag", policy == "independent")
			})
		}
	}
}

func exerciseConnections(t *testing.T, tagged, independent bool) {
	t.Helper()
	const tag = "tag:terminal"
	ip := netip.MustParseAddr("127.0.0.1")
	tags := []string{tag}
	tagView := views.SliceOf(tags)
	node := &ipnstate.PeerStatus{ID: "node", DNSName: "client.", InNetworkMap: true, Tags: &tagView, TailscaleIPs: []netip.Addr{ip}}
	var shortLived, probeFailure atomic.Bool
	api := testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/localapi/v0/status":
			if probeFailure.Load() && r.URL.Query().Get("peers") == "false" {
				http.Error(w, "temporary local read failure", http.StatusServiceUnavailable)
				return
			}
			json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{ID: "listener"},
				TailscaleIPs: []netip.Addr{ip}, Peer: map[key.NodePublic]*ipnstate.PeerStatus{{}: node}})
		case "/localapi/v0/whois":
			peer := &tailcfg.Node{StableID: node.ID, Tags: tags, Addresses: []netip.Prefix{netip.PrefixFrom(ip, 32)}}
			if shortLived.Load() {
				peer.KeyExpiry = time.Now().Add(time.Second)
			}
			json.NewEncoder(w).Encode(apitype.WhoIsResponse{Node: peer})
		case "/localapi/v0/watch-ipn-bus":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})
	n := &tailnet{api: api, life: lifecycle.New(), tagged: tagged, independent: independent}
	open := make(chan struct{}, 1)
	sessions := streamEchoService(open)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	health := &listenerReadiness{api: api, row: ctx}
	ln = health.observe(ln)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if tagged {
			n.runTagged(ctx, sessions, tag, 0, ln)
		} else {
			n.accept(ctx, sessions, ln, "client")
		}
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	dial := func() net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", ln.Addr().String(), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		select {
		case <-open:
		case <-time.After(3 * time.Second):
			t.Fatal("session was not opened")
		}
		return c
	}
	closed := func(c net.Conn) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(4 * time.Second))
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Fatalf("want end of stream, got %v", err)
		}
	}

	first := dial()
	checkStreamEcho(t, first, 'A')
	before, err := n.life.Control().WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil || len(before.Active) != 1 {
		t.Fatalf("first connection: %+v, %v", before, err)
	}
	candidate := dial()
	if !independent {
		closed(first)
		batch, err := n.life.Control().WaitEvents(ctx, before.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		var reasons []string
		for _, event := range batch.Events {
			if event.Connection == before.Active[0].Connection && event.Stage == "ended" {
				reasons = append(reasons, event.Reason)
			}
		}
		if len(reasons) != 1 || reasons[0] != "replaced" {
			t.Fatalf("first connection ended with %v, want [replaced]", reasons)
		}
		checkStreamEcho(t, candidate, 'B')
		return
	}
	candidate.Close() // Application cancelled before exchanging data.
	checkStreamEcho(t, first, 'C')
	second := dial()
	checkStreamEcho(t, second, 'D')
	checkStreamEcho(t, first, 'E')
	second.Close()
	checkStreamEcho(t, first, 'F')
	probeFailure.Store(true)
	if got := health.Status(ctx); got != (readinessSnapshot{"unknown", "status-unavailable"}) {
		t.Fatalf("failed probe reported %+v", got)
	}
	checkStreamEcho(t, first, 'G')
	probeFailure.Store(false)
	second = dial()
	ctrl := n.life.Control()
	batch, err := ctrl.WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := ctrl.Revoke(ctx, batch.Cursor.Instance, string(node.ID), batch.Revision)
	if err != nil {
		t.Fatal(err)
	}
	closed(first)
	closed(second)
	if _, err := ctrl.SetGrant(ctx, batch.Cursor.Instance, string(node.ID), rev, true); err != nil {
		t.Fatal(err)
	}
	shortLived.Store(true)
	first, second = dial(), dial()
	closed(first)
	closed(second)
	shortLived.Store(false)
	first, second = dial(), dial()
	cancel()
	closed(first)
	closed(second)
}

func streamEchoService(open chan<- struct{}) tcp.Sessions {
	return tcp.Sessions{Open: func(_ context.Context, far tcp.Far) (tcp.Near, error) {
		open <- struct{}{}
		return tcp.Near{
			Receive: func(_ context.Context, p []byte) error { return far.Send(p) },
			End:     func(context.Context, tcp.CloseReason) error { return nil },
		}, nil
	}}
}

func checkStreamEcho(t *testing.T, c net.Conn, b byte) {
	t.Helper()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	frame := []byte{0, 0, 0, 1, b}
	if _, err := c.Write(frame); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(frame))
	if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, frame) {
		t.Fatalf("echo got %x, want %x: %v", got, frame, err)
	}
}

func TestListenerReadiness(t *testing.T) {
	ip := netip.MustParseAddr("127.0.0.1")
	var status atomic.Pointer[ipnstate.Status]
	api := testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/localapi/v0/status" || r.URL.Query().Get("peers") != "false" {
			t.Error("unexpected status read", r.URL)
		}
		json.NewEncoder(w).Encode(status.Load())
	})
	h := &listenerReadiness{api: api, row: t.Context()}
	check := func(state, reason string) {
		t.Helper()
		if got := h.Status(t.Context()); got.State != state || got.Reason != reason {
			t.Fatalf("got %+v, want %s %s", got, state, reason)
		}
	}
	check("unavailable", "listener-not-bound")
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	bound := h.observe(ln)
	t.Cleanup(func() { bound.Close() })
	status.Store(&ipnstate.Status{BackendState: "NeedsLogin"})
	check("unavailable", "needs-login")
	expired := time.Now().Add(-time.Minute)
	status.Store(&ipnstate.Status{BackendState: "NeedsLogin", Self: &ipnstate.PeerStatus{KeyExpiry: &expired}})
	check("unavailable", "node-key-expired")
	status.Store(&ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{}, TailscaleIPs: []netip.Addr{ip.Next()}})
	check("unavailable", "address-unavailable")
	status.Store(&ipnstate.Status{BackendState: "Running", Self: &ipnstate.PeerStatus{}, TailscaleIPs: []netip.Addr{ip}})
	check("ready", "")
	bound.Close()
	check("unavailable", "listener-not-bound")
}
