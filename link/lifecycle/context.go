package lifecycle

import (
	"context"
	"errors"
	"time"
)

type attemptKey struct{}

// Value lets a native adapter derive ordinary cancellation/deadline contexts
// while its message bridge can still fence mount and delivery after OS resume.
func (a *Attempt) Value(key any) any {
	if _, ok := key.(attemptKey); ok {
		return a
	}
	return a.Context.Value(key)
}
func Check(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if a, ok := ctx.Value(attemptKey{}).(*Attempt); ok {
		return a.Check()
	}
	return ctx.Err()
}
func Attached(ctx context.Context) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if a, ok := ctx.Value(attemptKey{}).(*Attempt); ok {
		return a.Attached()
	}
	return ctx.Err()
}
func Start(ctx context.Context, r *Row, grant string) (*Attempt, error) {
	if r == nil {
		r = New()
	}
	a := r.Begin(ctx)
	if err := a.Authorize(grant, time.Time{}); err != nil {
		a.Finish("denied")
		return nil, err
	}
	return a, nil
}
func (a *Attempt) Complete(err error) {
	reason := "closed"
	if err != nil {
		reason = "transport-loss"
	}
	if errors.Is(err, context.Canceled) {
		reason = "stopped"
	}
	if errors.Is(err, ErrRevoked) {
		reason = "revoked"
	} else if errors.Is(err, ErrExpired) {
		reason = "online-expired"
	}
	a.Finish(reason)
}
func (a *Attempt) Join(done <-chan error) <-chan error {
	result := make(chan error, 1)
	go func() {
		err := <-done
		if cause := context.Cause(a); cause != nil {
			err = cause
		}
		a.Complete(err)
		result <- err
		close(result)
	}()
	return result
}
