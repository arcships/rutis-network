package webrtclink

import (
	"context"
	"sync"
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

// Both Pion peers attach before the offerer's local online deadline.
func TestOnlineExpiryOfAttachedPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	opened := make(chan string, 2)
	descriptions := map[string]chan *description{"offer": make(chan *description, 1), "answer": make(chan *description, 1)}
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	offererDone := make(chan struct{})
	var offerer *control
	var mark lifecycle.Batch
	for _, role := range []string{"answerer", "offerer"} {
		signal := signaling{
			Acquire: func(context.Context, map[string]any) (*grant, error) {
				g := &grant{Role: role, AttemptID: "one", ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}
				if role == "offerer" {
					until := time.Now().Add(4 * time.Second).UTC().Format(time.RFC3339Nano)
					g.OnlineUntil = &until
				}
				return g, nil
			},
			Publish: func(ctx context.Context, args map[string]any) error {
				kind := args["type"].(string)
				select {
				case descriptions[kind] <- &description{Type: kind, SDP: args["sdp"].(string)}:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			Receive: func(ctx context.Context, args map[string]any) (*description, error) {
				select {
				case d := <-descriptions[args["type"].(string)]:
					return d, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}
		c := &control{row: ctx, life: lifecycle.New(), changed: make(chan struct{}), signal: signal,
			sessions: tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
				opened <- role
				return tcp.Near{End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
			}}}
		if role == "offerer" {
			offerer = c
			mark = initialEvents(t, c.life)
		}
		workers.Go(func() {
			c.run(ctx, settings{PairID: "pair"})
			if role == "offerer" {
				close(offererDone)
			}
		})
	}
	for range 2 {
		select {
		case <-opened:
		case <-ctx.Done():
			t.Fatal("peers did not open", ctx.Err())
		}
	}
	event := waitForEnd(t, offerer.life, mark)
	<-offererDone
	state, err := offerer.Status()
	if err != nil || event.Reason != "online-expired" || state.LastError != event.Reason || retryable(state.LastError) {
		t.Fatalf("event %+v, status %+v, error %v", event, state, err)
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
