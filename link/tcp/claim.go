package tcp

import (
	"context"
	"errors"
	"time"

	"github.com/arcships/rutis/go/rutis"
)

// The host routes this callback to the runtime instance that supplied it, even
// after a different process starts under the same runtime and row names.
type claimOwner struct {
	row, token string
	alive      func(context.Context) (bool, error)
}

func (o claimOwner) retired(ctx context.Context) bool {
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	live, err := o.alive(probe)
	if probe.Err() != nil {
		return false
	}
	if err == nil {
		return !live
	}
	var remote *rutis.RemoteError
	return errors.As(err, &remote) && remote.Code == "peer-gone"
}

// Claim preserves the explicit-release contract for existing local wrappers.
func (c *control) Claim(owner, role string, patch map[string]any) error {
	return c.claim(c.row, claimOwner{token: owner}, role, patch)
}

// ClaimForRow fences releases by generation and checks the old runtime before
// allowing another instance of the same logical row to replace it.
func (c *control) ClaimForRow(ctx context.Context, row, token, role string, patch map[string]any, alive func(context.Context) (bool, error)) error {
	if row == "" || alive == nil {
		return errors.New("claim requires a row and an owner probe")
	}
	return c.claim(ctx, claimOwner{row: row, token: token, alive: alive}, role, patch)
}

func (c *control) claim(ctx context.Context, owner claimOwner, role string, patch map[string]any) error {
	if owner.token == "" || c.snapshot().Role != role {
		return errors.New("TCP row unavailable for claim")
	}
	// Probing the old runtime must leave Release and competing claims free to run.
	c.commands.Lock()
	previous := c.owner
	c.commands.Unlock()
	retired := previous != nil && previous.token != owner.token && owner.row != "" &&
		previous.row == owner.row && previous.retired(ctx)

	c.commands.Lock()
	defer c.commands.Unlock()
	if err := c.row.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s := c.snapshot()
	if current := c.owner; current != nil {
		if current.token == owner.token {
			return nil
		}
		if current != previous || !retired {
			return errors.New("TCP row is claimed")
		}
	} else if s.Desired != "stopped" && s.Phase != "awaiting-config" {
		return errors.New("TCP row is active")
	}
	if patch["port"] == nil {
		return errors.New("claim requires a port")
	}
	next, err := c.patched(s.Config, patch)
	if err != nil {
		return err
	}
	c.join()
	c.owner = &owner
	c.launch(next)
	return nil
}

func (c *control) Release(token string) error {
	c.commands.Lock()
	defer c.commands.Unlock()
	if c.owner != nil && token == c.owner.token {
		c.stopLocked()
		c.owner = nil
	}
	return nil
}
