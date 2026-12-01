package libp2p

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	p2p "github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/network"
)

func TestRevokedPeerGetsNoAckAndSiblingStaysOnline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	type row struct {
		c     *control
		start lifecycle.Batch
		s     network.Stream
		retry func() network.Stream
		grant string
		n     *atomic.Int32
	}
	makeRow := func() row {
		key, id := identity(t)
		client, err := p2p.New(p2p.NoListenAddrs)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		count := new(atomic.Int32)
		echo := echoService()
		base := echo.Open
		echo.Open = func(ctx context.Context, f far) (near, error) { count.Add(1); return base(ctx, f) }
		c := start(t, config{ConfirmAdmission: true, KeyFile: key, Listen: "/ip4/127.0.0.1/udp/0/quic-v1", AllowPeer: client.ID().String()}, echo)
		addr := awaitPhase(t, c, "listening").ListenAddrs[0] + "/p2p/" + id.String()
		info, err := addressedPeer(addr)
		if err != nil {
			t.Fatal(err)
		}
		if err := client.Connect(ctx, *info); err != nil {
			t.Fatal(err)
		}
		retry := func() network.Stream {
			s, err := client.NewStream(ctx, id, confirmedProtocol)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			return s
		}
		mark := initialEvents(t, c.life)
		s := retry()
		if err = confirmStream(s, false); err != nil {
			t.Fatal(err)
		}
		return row{c, mark, s, retry, client.ID().String(), count}
	}
	echo := func(s network.Stream) {
		s.SetDeadline(time.Now().Add(3 * time.Second))
		if err := writeFrame(s, []byte("echo")); err != nil {
			t.Fatal(err)
		}
		p, err := readFrame(s)
		if err != nil || string(p) != "echo" {
			t.Fatal(string(p), err)
		}
	}
	a, b := makeRow(), makeRow()
	echo(a.s)
	echo(b.s)
	if _, err := a.c.life.Control().Revoke(ctx, a.start.Cursor.Instance, a.grant, a.start.Revision); err != nil {
		t.Fatal(err)
	}
	e := waitForEnd(t, a.c.life, a.start)
	if e.Reason != "revoked" {
		t.Fatal(e)
	}
	awaitPhase(t, a.c, "listening")
	if err := confirmStream(a.retry(), false); !errors.Is(err, network.ErrReset) {
		t.Fatalf("expected reset before ack: %v", err)
	}
	echo(b.s)
	if a.n.Load() != 1 || b.n.Load() != 1 {
		t.Fatal(a.n.Load(), b.n.Load())
	}
}

func TestUnlistedPeerHasDeniedAttempt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	key, id := identity(t)
	allowed, err := p2p.New(p2p.NoListenAddrs)
	if err != nil {
		t.Fatal(err)
	}
	defer allowed.Close()
	var opens atomic.Int32
	echo := echoService()
	base := echo.Open
	echo.Open = func(ctx context.Context, f far) (near, error) { opens.Add(1); return base(ctx, f) }
	server := start(t, config{ConfirmAdmission: true, KeyFile: key, Listen: "/ip4/127.0.0.1/udp/0/quic-v1", AllowPeer: allowed.ID().String()}, echo)
	addr := awaitPhase(t, server, "listening").ListenAddrs[0] + "/p2p/" + id.String()
	info, err := addressedPeer(addr)
	if err != nil {
		t.Fatal(err)
	}
	mark := initialEvents(t, server.life)
	stranger, err := p2p.New(p2p.NoListenAddrs)
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	if err := stranger.Connect(ctx, *info); err != nil {
		t.Fatal(err)
	}
	s, err := stranger.NewStream(ctx, id, confirmedProtocol)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := confirmStream(s, false); !errors.Is(err, network.ErrReset) {
		t.Fatalf("expected refused stream: %v", err)
	}
	if opens.Load() != 0 {
		t.Fatal("refused stream opened")
	}
	if err := allowed.Connect(ctx, *info); err != nil {
		t.Fatal(err)
	}
	good, err := allowed.NewStream(ctx, id, confirmedProtocol)
	if err != nil {
		t.Fatal(err)
	}
	defer good.Close()
	if err = confirmStream(good, false); err != nil {
		t.Fatal(err)
	}
	if err = writeFrame(good, []byte("ok")); err != nil {
		t.Fatal(err)
	}
	if p, err := readFrame(good); err != nil || string(p) != "ok" {
		t.Fatal(string(p), err)
	}
	snap, err := server.life.Control().WaitEvents(ctx, mark.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Active) != 1 || opens.Load() != 1 {
		t.Fatal(snap, opens.Load())
	}
	denied := 0
	for _, e := range snap.Events {
		if e.Stage == "ended" && e.Connection != snap.Active[0].Connection && e.Reason == "admission-denied" {
			denied++
		}
	}
	if denied != 1 {
		t.Fatalf("want one denied attempt before the admitted stream: %+v", snap.Events)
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
