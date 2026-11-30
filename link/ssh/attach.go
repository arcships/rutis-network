package linkssh

import (
	"context"
	"errors"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis/go/rutis"
)

type signerAttachment struct {
	ControlService string `json:"controlService"`
	SignerService  string `json:"signerService"`
}

// SignerAttachment leases a signer independently of its transport row.
// The host withdraws this attachment when either of its own dependencies leaves.
var SignerAttachment = rutis.Define(rutis.Plugin[signerAttachment]{
	Name: "link-ssh-signer",
	Apply: func(row *rutis.Ctx, cfg signerAttachment) error {
		if cfg.SignerService == cfg.ControlService || !lifecycle.Isolated(row, cfg.ControlService) || !lifecycle.Isolated(row, cfg.SignerService) {
			return errors.New("SSH signer attachment requires distinct, isolated control and signer services")
		}
		var c *control
		var signer signerService
		if err := row.Use(cfg.ControlService, &c); err != nil {
			return err
		}
		if err := row.Use(cfg.SignerService, &signer); err != nil {
			return err
		}
		if err := c.setSigner(cfg.SignerService, &signer, true); err != nil {
			return err
		}
		row.Effect(func(context.Context) error { return c.setSigner(cfg.SignerService, &signer, false) })
		return nil
	},
})

func (c *control) setSigner(name string, signer *signerService, attach bool) error {
	c.commands.Lock()
	defer c.commands.Unlock()
	if attach {
		declared := false
		for _, p := range c.profiles {
			if p.SignerService == name {
				declared = true
				break
			}
		}
		if !declared {
			return errors.New("no SSH profile selects this signer service")
		}
	}
	c.mu.Lock()
	if attach {
		if c.signers[name] != nil {
			c.mu.Unlock()
			return errors.New("SSH signer already attached")
		}
		c.signers[name] = signer
	} else if c.signers[name] == signer {
		delete(c.signers, name)
	} else {
		c.mu.Unlock()
		return nil
	}
	s := c.state
	c.mu.Unlock()
	if c.row.Err() == nil && s.Desired == "running" && c.profiles[s.Config.Profile].SignerService == name {
		c.join()
		c.launch(s.Config)
	}
	return nil
}
