package lifecycle

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRevokeFencesSlowProviderAndOnlyWaitsForItsGrant(t *testing.T) {
	r := New()
	ctl := r.Control()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	a, b, late := r.Begin(ctx), r.Begin(ctx), r.Begin(ctx)
	for grant, attempt := range map[string]*Attempt{"A": a, "B": b} {
		if err := attempt.Authorize(grant, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if err := attempt.Attached(); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := ctl.WaitEvents(ctx, Cursor{})
	finished := make(chan error, 1)
	go func() { _, err := ctl.Revoke(ctx, first.Cursor.Instance, "A", first.Revision); finished <- err }()
	<-a.Done()
	if b.Err() != nil {
		t.Fatal("unrelated grant closed")
	}
	select {
	case <-finished:
		t.Fatal("early completion")
	default:
	}
	a.Finish("lost")
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if _, err := ctl.SetGrant(ctx, r.id, "A", first.Revision, true); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if _, err := ctl.SetGrant(ctx, r.id, "A", first.Revision+1, true); err != nil {
		t.Fatal(err)
	}
	if err := late.Authorize("A", time.Time{}); err != ErrRevoked {
		t.Fatal("stale provider", err)
	}
	late.Finish("")
	next, _ := ctl.WaitEvents(ctx, first.Cursor)
	seen := 0
	for _, e := range next.Events {
		if e.Stage == "ended" && e.Connection == a.event.Connection && e.Reason == "revoked" {
			seen++
		}
	}
	if seen != 1 {
		t.Fatal(next)
	}
	b.Finish("closed")
	r.End()
}
func TestCursorGapsAndAnonymousClose(t *testing.T) {
	r := New()
	ctx := context.Background()
	first, _ := r.Control().WaitEvents(ctx, Cursor{})
	for range 70 {
		a := r.Begin(ctx)
		a.Authorize("", time.Time{})
		a.Finish("done")
	}
	b, _ := r.Control().WaitEvents(ctx, first.Cursor)
	if !b.Gap || len(b.Active) != 0 {
		t.Fatal(b)
	}
	r.End()
	last, _ := r.Control().WaitEvents(ctx, b.Cursor)
	if !last.Ended {
		t.Fatal(last)
	}
}

func TestCancelledChildCannotDeliverOrAttach(t *testing.T) {
	r := New()
	a, err := Start(context.Background(), r, "device")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Finish("closed")
	child, cancel := context.WithCancel(a)
	cancel()
	for _, check := range []func(context.Context) error{Check, Attached} {
		if err := check(child); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled child: %v", err)
		}
	}
	if err := a.Attached(); err != nil {
		t.Fatalf("parent changed: %v", err)
	}
}
