// Package quiclink attaches a mutually authenticated QUIC stream to each rutis session.
package quiclink

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/quic/internal/transport"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
	quic "github.com/quic-go/quic-go"
)

var (
	Dial   = plugin("dial")
	Listen = plugin("listen")
)

type adapter struct {
	config
	row      context.Context
	sessions tcp.Sessions
	life     *lifecycle.Row
	provider credentials
}

func plugin(role string) *rutis.Definition {
	dial := role == "dial"
	return rutis.Define(rutis.Plugin[config]{
		Name: "link-quic-" + role, Inject: []string{"rutis/sessions"}, Schema: schema(dial),
		Apply: func(row *rutis.Ctx, cfg config) error {
			if err := cfg.validate(dial); err != nil {
				return err
			}
			link := &adapter{config: cfg, row: row}
			if err := row.Use("rutis/sessions", &link.sessions); err != nil {
				return err
			}
			if name := cfg.CredentialService; name != "" {
				if !lifecycle.Isolated(row, name) {
					return errors.New("credentialService requires a local isolate")
				}
				if err := row.Use(name, &link.provider); err != nil {
					return err
				}
			}
			life, err := lifecycle.Bind(row, cfg.LifecycleService)
			if err != nil {
				return err
			}
			link.life = life
			run := link.listen
			if dial {
				run = link.dial
			}
			row.Go(func(ctx context.Context) error {
				return link.retry(ctx, role, run)
			})
			return nil
		},
	})
}

func (link *adapter) retry(ctx context.Context, role string, run func(context.Context) error) error {
	const initial = 500 * time.Millisecond
	backoff := initial
	for ctx.Err() == nil {
		started := time.Now()
		err := run(ctx)
		if ctx.Err() != nil {
			break
		}
		if time.Since(started) >= time.Minute {
			backoff = initial
		}
		reason := code(err)
		if reason == "certificate-rejected" || reason == "revoked" {
			backoff = 30 * time.Second
		}
		fmt.Fprintf(os.Stderr, "link-quic-%s %s %s (retry in %v)\n", role, link.Address, reason, backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil
		}
		backoff = min(2*backoff, 30*time.Second)
	}
	return nil
}

// Map errors to stable codes. Never print provider data or peer close reasons.
func code(err error) string {
	if errors.Is(err, errCredentials) {
		return "invalid-credentials"
	}
	return tcp.TransportErrorCode(err)
}

func authorize(a *lifecycle.Attempt, state tls.ConnectionState) error {
	if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 {
		return errCredentials
	}
	sum := sha256.Sum256(state.PeerCertificates[0].RawSubjectPublicKeyInfo)
	return a.Authorize("spki:"+hex.EncodeToString(sum[:]), time.Time{})
}

func (link *adapter) attach(a *lifecycle.Attempt, stream net.Conn) error {
	done, err := tcp.OpenAdmitted(a, link.row, stream, link.sessions)
	if err != nil {
		return err
	}
	return <-done
}

func (link *adapter) dial(ctx context.Context) (err error) {
	a := link.life.Begin(ctx)
	defer func() { a.Finish(code(err)) }()
	var identity *tls.Config
	if link.CredentialService != "" {
		identity, err = link.provider.identity(a, "dial")
	} else {
		identity, err = tcp.LoadTLSCredentials(link.CA, link.Cert, link.Key)
	}
	if err != nil {
		return err
	}
	identity.ServerName = link.ServerName
	identity.VerifyConnection = func(state tls.ConnectionState) error { return authorize(a, state) }
	stream, err := transport.Dial(a, link.Address, identity)
	if err != nil {
		return err
	}
	return link.attach(a, stream)
}

func (link *adapter) bind() (*quic.Listener, error) {
	if link.CredentialService != "" {
		return transport.ListenWithCredentials(link.Address, func(ctx context.Context) (*tls.Config, error) {
			return link.provider.identity(ctx, "listen")
		})
	}
	identity, err := tcp.LoadTLSCredentials(link.CA, link.Cert, link.Key)
	if err != nil {
		return nil, err
	}
	return transport.Listen(link.Address, identity)
}

func (link *adapter) listen(parent context.Context) error {
	listener, err := link.bind()
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "link-quic-listen listening %s\n", listener.Addr())
	ctx, cancel := context.WithCancel(parent)
	var clients sync.WaitGroup
	defer func() {
		cancel()
		listener.Close()
		clients.Wait()
	}()
	// Bound accepted connections including peers waiting to introduce stream 0.
	slots := make(chan struct{}, 32)
	for {
		conn, err := listener.Accept(ctx)
		if err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
			clients.Go(func() {
				defer func() { <-slots }()
				if err := link.accept(ctx, conn); err != nil && ctx.Err() == nil {
					fmt.Fprintf(os.Stderr, "link-quic-listen %s %s\n", link.Address, code(err))
				}
			})
		default:
			conn.CloseWithError(1, "busy")
		}
	}
}

func (link *adapter) accept(ctx context.Context, conn *quic.Conn) (err error) {
	a := link.life.Begin(ctx)
	defer func() { a.Finish(code(err)) }()
	// Check revocations before acknowledging stream 0 to the dialer.
	if err := authorize(a, conn.ConnectionState().TLS); err != nil {
		conn.CloseWithError(1, "rejected")
		return err
	}
	stream, err := transport.Accept(a, conn)
	if err != nil {
		return err
	}
	return link.attach(a, stream)
}
