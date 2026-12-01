// Package lifecycle tracks the grants and connections owned by one link row.
package lifecycle

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"sync"
	"time"
)

var ErrRevoked = errors.New("revoked")
var ErrClosed = errors.New("closed")
var ErrReplaced = errors.New("replaced")
var ErrExpired = errors.New("online-expired")
var ErrStale = errors.New("revision-conflict")

type Cursor struct {
	Instance string `json:"instance"`
	Sequence uint64 `json:"sequence"`
}
type Event struct {
	Sequence   uint64 `json:"sequence"`
	Connection string `json:"connection"`
	Grant      string `json:"grant,omitempty"`
	Stage      string `json:"stage"`
	Reason     string `json:"reason,omitempty"`
}
type Batch struct {
	Cursor   Cursor  `json:"cursor"`
	Revision uint64  `json:"revision"`
	Ended    bool    `json:"ended"`
	Gap      bool    `json:"gap"`
	Active   []Event `json:"active"`
	Events   []Event `json:"events"`
}
type policy struct {
	revision uint64
	denied   bool
}
type Row struct {
	mu                  sync.Mutex
	id                  string
	seq, next, revision uint64
	grants              map[string]policy
	live                map[string]*Attempt
	events              []Event
	changed             chan struct{}
	ended               bool
}

func New() *Row {
	return &Row{id: rand.Text(), revision: 1, grants: make(map[string]policy), live: make(map[string]*Attempt), changed: make(chan struct{})}
}

type Attempt struct {
	context.Context
	row      *Row
	cancel   context.CancelCauseFunc
	done     chan struct{}
	start    uint64
	event    Event
	deadline time.Time
	timer    *time.Timer
}

func (r *Row) wake() { close(r.changed); r.changed = make(chan struct{}) }
func (r *Row) emit(e Event) Event {
	r.seq++
	e.Sequence = r.seq
	if len(r.events) == 128 {
		copy(r.events, r.events[1:])
		r.events = r.events[:127]
	}
	r.events = append(r.events, e)
	r.wake()
	return e
}
func (r *Row) Begin(parent context.Context) *Attempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, cancel := context.WithCancelCause(parent)
	r.next++
	a := &Attempt{Context: ctx, cancel: cancel, row: r, start: r.revision, done: make(chan struct{}), event: Event{Connection: strconv.FormatUint(r.next, 10), Stage: "attempt"}}
	if r.ended {
		cancel(ErrClosed)
		close(a.done)
		return a
	}
	a.event = r.emit(a.event)
	r.live[a.event.Connection] = a
	return a
}

// Authorize binds native, verified evidence to a public grant identifier. Start
// the attempt before calling an external provider so a late answer is fenced.
func (a *Attempt) Authorize(grant string, until time.Time) error {
	r := a.row
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := context.Cause(a); err != nil {
		return err
	}
	if a.event.Stage != "attempt" {
		return ErrStale
	}
	p := r.grants[grant]
	if p.denied || p.revision > a.start {
		a.cancel(ErrRevoked)
		return ErrRevoked
	}
	if !until.IsZero() {
		if !time.Now().Before(until) {
			a.cancel(ErrExpired)
			return ErrExpired
		}
		a.deadline = until
		a.timer = time.AfterFunc(time.Until(until), func() { a.cancel(ErrExpired) })
	}
	a.event.Grant = grant
	a.event.Stage = "authorized"
	a.event = r.emit(a.event)
	return nil
}
func (a *Attempt) Check() error {
	if err := context.Cause(a); err != nil {
		return err
	}
	if !a.deadline.IsZero() && !time.Now().Before(a.deadline) {
		a.cancel(ErrExpired)
		return ErrExpired
	}
	return nil
}

// Attached records a successful sessions.open. Forwarders call Forwarding
// after their child, gateway or forwarding stream starts carrying bytes.
func (a *Attempt) Attached() error   { return a.activate("attached") }
func (a *Attempt) Forwarding() error { return a.activate("forwarding") }
func (a *Attempt) activate(stage string) error {
	r := a.row
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := a.Check(); err != nil {
		return err
	}
	if a.event.Stage != "authorized" {
		return ErrStale
	}
	a.event.Stage = stage
	a.event = r.emit(a.event)
	return nil
}

// Interrupt cancels I/O with the first terminal decision. Controls and native
// adapters cancel the same context. Finish publishes the event after cleanup.
func (a *Attempt) Interrupt(cause error) { a.cancel(cause) }

// Finish is called after transport and session cleanup. Only stable public
// reason codes supplied by the adapter may enter the history.
func (a *Attempt) Finish(reason string) {
	r := a.row
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live[a.event.Connection] != a {
		return
	}
	switch cause := context.Cause(a); {
	case errors.Is(cause, ErrRevoked):
		reason = "revoked"
	case errors.Is(cause, ErrExpired):
		reason = "online-expired"
	case errors.Is(cause, ErrReplaced):
		reason = "replaced"
	case errors.Is(cause, ErrClosed):
		reason = "closed"
	case cause != nil:
		reason = "stopped"
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	a.cancel(ErrClosed)
	a.event.Stage = "ended"
	a.event.Reason = reason
	r.emit(a.event)
	delete(r.live, a.event.Connection)
	close(a.done)
}
func (r *Row) End() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = true
	for _, a := range r.live {
		a.cancel(ErrClosed)
	}
	r.wake()
}

type Control struct{ row *Row }

func (r *Row) Control() *Control { return &Control{r} }
func (c *Control) WaitEvents(ctx context.Context, cursor Cursor) (Batch, error) {
	r := c.row
	for {
		r.mu.Lock()
		b := Batch{Cursor: Cursor{r.id, r.seq}, Revision: r.revision, Ended: r.ended && len(r.live) == 0}
		b.Gap = cursor.Instance != r.id || cursor.Sequence > r.seq || (len(r.events) > 0 && cursor.Sequence < r.events[0].Sequence-1)
		if b.Gap || cursor.Sequence != r.seq || b.Ended {
			for _, a := range r.live {
				b.Active = append(b.Active, a.event)
			}
			if !b.Gap {
				for _, e := range r.events {
					if e.Sequence > cursor.Sequence {
						b.Events = append(b.Events, e)
					}
				}
			}
			r.mu.Unlock()
			return b, nil
		}
		changed := r.changed
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		case <-changed:
		}
	}
}
func (c *Control) Close(ctx context.Context, instance, id string) error {
	r := c.row
	r.mu.Lock()
	if instance != r.id {
		r.mu.Unlock()
		return ErrStale
	}
	a := r.live[id]
	if a == nil {
		r.mu.Unlock()
		return nil
	}
	a.cancel(ErrClosed)
	r.mu.Unlock()
	select {
	case <-a.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *Control) SetGrant(ctx context.Context, instance, grant string, revision uint64, allow bool) (uint64, error) {
	r := c.row
	r.mu.Lock()
	if instance != r.id || r.ended || grant == "" || revision != r.revision {
		r.mu.Unlock()
		return 0, ErrStale
	}
	r.revision++
	next := r.revision
	r.grants[grant] = policy{next, !allow}
	var waits []chan struct{}
	if !allow {
		for _, a := range r.live {
			if a.event.Grant == grant {
				a.cancel(ErrRevoked)
				waits = append(waits, a.done)
			}
		}
	}
	r.emit(Event{Grant: grant, Stage: "policy", Reason: map[bool]string{true: "authorized", false: "revoked"}[allow]})
	r.mu.Unlock()
	for _, done := range waits {
		select {
		case <-done:
		case <-ctx.Done():
			return next, ctx.Err()
		}
	}
	return next, nil
}
func (c *Control) Revoke(ctx context.Context, instance, grant string, revision uint64) (uint64, error) {
	return c.SetGrant(ctx, instance, grant, revision, false)
}
