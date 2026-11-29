package lifecycle

import "context"

// WaitAllowed suspends the outbound leg while its public grant is revoked.
// Listener candidates should reject immediately instead. The returned context
// error prevents a stopped row from scheduling a new network attempt.
func (r *Row) WaitAllowed(ctx context.Context, grant string) error {
	if r == nil {
		return ctx.Err()
	}
	for {
		r.mu.Lock()
		denied, ended, changed := r.grants[grant].denied, r.ended, r.changed
		r.mu.Unlock()
		if ended {
			return ErrClosed
		}
		if !denied {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}
