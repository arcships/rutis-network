package webrtclink

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
)

func TestPairingDenialEndsAttemptBeforeOpen(t *testing.T) {
	r := lifecycle.New()
	mark := initialEvents(t, r)
	var opens atomic.Int32
	c := control{
		row: t.Context(), life: r, changed: make(chan struct{}),
		signal: signaling{Acquire: func(context.Context, map[string]any) (*grant, error) { return nil, errDenied }},
		sessions: tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
			opens.Add(1)
			return tcp.Near{}, errDenied
		}},
	}
	c.run(t.Context(), settings{PairID: "test-pair"})
	st, _ := c.Status()
	e := waitForEnd(t, r, mark)
	if st.LastError != errDenied.Error() || opens.Load() != 0 {
		t.Fatal(st, opens.Load())
	}

	if e.Reason != "pairing-denied" {
		t.Fatalf("ended reason = %q, want pairing-denied", e.Reason)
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
