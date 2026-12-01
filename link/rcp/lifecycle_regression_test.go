package rcp

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
)

type testPeerRow struct {
	life   *lifecycle.Row
	mark   lifecycle.Batch
	data   chan []byte
	handle tcp.Far
	opens  atomic.Int32
	ends   atomic.Int32
}

func startPeerRow(t *testing.T, path, id string) *testPeerRow {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	p := &testPeerRow{life: lifecycle.New(), data: make(chan []byte, 2)}
	p.mark = initialEvents(t, p.life)
	c := matrixGrants(t, ctx, path, "success")(1)
	c.GrantID = id
	farOut := make(chan tcp.Far, 2)
	d := device{
		life: p.life, cfg: config{LinkID: id, MaxMessage: 1024, HeartbeatMs: 1000},
		provide: func(context.Context, string) (Credentials, error) { return c, nil },
		sessions: sessionService{Open: func(_ context.Context, f tcp.Far, _ sessionOptions) (tcp.Near, error) {
			p.opens.Add(1)
			farOut <- f
			return tcp.Near{
				Receive: func(_ context.Context, b []byte) error { p.data <- b; return nil },
				End:     func(context.Context, tcp.CloseReason) error { p.ends.Add(1); return nil },
			}, nil
		}},
	}
	done := make(chan struct{})
	go func() { defer close(done); d.runDial(ctx, ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case p.handle = <-farOut:
	case <-ctx.Done():
		t.Fatal("no session", ctx.Err())
	}
	p.echo(t, id)
	return p
}

func (p *testPeerRow) echo(t *testing.T, msg string) {
	t.Helper()
	if err := p.handle.Send([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-p.data:
		if string(got) != "echo "+msg {
			t.Fatal(string(got))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing echo")
	}
}

func TestRevokeFencesHandleAndPreservesSibling(t *testing.T) {
	for _, path := range []string{"direct", "relay"} {
		t.Run(path, func(t *testing.T) {
			a, b := startPeerRow(t, path, "A"), startPeerRow(t, path, "B")
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if _, err := a.life.Control().Revoke(ctx, a.mark.Cursor.Instance, "A", a.mark.Revision); err != nil {
				t.Fatal(err)
			}
			e := waitForEnd(t, a.life, a.mark)
			if err := a.handle.Send([]byte("late")); err == nil {
				t.Fatal("old handle usable")
			}
			b.echo(t, "B-after-A")
			if a.opens.Load() != 1 || a.ends.Load() != 1 || b.opens.Load() != 1 || b.ends.Load() != 0 || e.Reason != "revoked" {
				t.Fatal(a.opens.Load(), a.ends.Load(), b.opens.Load(), b.ends.Load(), e)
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
