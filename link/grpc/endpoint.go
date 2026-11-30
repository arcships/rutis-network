package grpclink

import (
	"context"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/grpc/wire"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// Endpoint belongs to the application's gRPC server. Its rutis row can be
// attached and unloaded independently of the server and its other RPCs.
type Endpoint struct {
	wire.UnimplementedLinkServer
	verify     BearerVerifier
	anonymous  bool
	clientName string
	mu         sync.Mutex
	bound      *binding
	draining   bool
}

type binding struct {
	life     *lifecycle.Row
	row      context.Context
	run      context.Context
	cancel   context.CancelFunc
	sessions tcp.Sessions
	active   chan struct{}
}

// Register adds the versioned Tunnel method to an existing server before Serve.
// The application configures mTLS and the gRPC message limits on that server.
func Register(server grpc.ServiceRegistrar, clientName string) (*Endpoint, error) {
	if clientName == "" {
		return nil, errors.New("client certificate DNS name is required")
	}
	e := &Endpoint{clientName: clientName}
	wire.RegisterLinkServer(server, e)
	return e, nil
}

// BearerVerifier atomically redeems or verifies one token scoped to this endpoint.
type BearerVerifier func(context.Context, string) (string, time.Time, error)

func validBearer(s string) bool {
	if s == "" || len(s) > 4096 {
		return false
	}
	for _, c := range s {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

// RegisterBearer registers only Tunnel on the caller's server-authenticated TLS ingress.
func RegisterBearer(server grpc.ServiceRegistrar, verify BearerVerifier) (*Endpoint, error) {
	if verify == nil {
		return nil, errors.New("bearer verifier required")
	}
	e := &Endpoint{verify: verify}
	wire.RegisterLinkServer(server, e)
	return e, nil
}

// NewPlainServer creates a dedicated anonymous h2c ingress with only Tunnel
// registered. Bind the endpoint before serving on the deployment's chosen listener.
func NewPlainServer() (*grpc.Server, *Endpoint) {
	server := grpc.NewServer(grpc.MaxRecvMsgSize(MaxWireSize), grpc.MaxSendMsgSize(MaxWireSize))
	e := &Endpoint{anonymous: true}
	wire.RegisterLinkServer(server, e)
	return server, e
}

// Bind connects the registered method to this plugin's injected session service.
func (e *Endpoint) Bind(row *rutis.Ctx) error {
	return e.BindManaged(row, "")
}
func (e *Endpoint) BindManaged(row *rutis.Ctx, lifecycleService string) error {
	var sessions tcp.Sessions
	if err := row.Use("rutis/sessions", &sessions); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(row)
	life, err := lifecycle.Bind(row, lifecycleService)
	if err != nil {
		cancel()
		return err
	}
	b := &binding{life: life, row: row, run: ctx, cancel: cancel, sessions: sessions}
	e.mu.Lock()
	if e.draining {
		e.mu.Unlock()
		cancel()
		return errors.New("gRPC endpoint is draining")
	}
	if e.bound != nil {
		e.mu.Unlock()
		cancel()
		return errors.New("gRPC endpoint already bound")
	}
	e.bound = b
	e.mu.Unlock()
	row.Effect(func(context.Context) error {
		e.mu.Lock()
		cancel()
		active := b.active
		e.mu.Unlock()
		if active != nil {
			<-active
		}
		e.mu.Lock()
		e.bound = nil
		e.mu.Unlock()
		return nil
	})
	return nil
}

// Drain permanently closes admission and ends the bound session before the
// application calls grpc.Server.GracefulStop. A caller whose deadline expires
// can call Drain again to wait for the same cleanup.
func (e *Endpoint) Drain(ctx context.Context) error {
	e.mu.Lock()
	e.draining = true
	var active <-chan struct{}
	if b := e.bound; b != nil {
		b.cancel()
		active = b.active
	}
	e.mu.Unlock()
	if active == nil {
		return nil
	}
	select {
	case <-active:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *Endpoint) Tunnel(stream grpc.BidiStreamingServer[wire.Frame, wire.Frame]) error {
	if !e.anonymous && e.verify == nil {
		p, ok := peer.FromContext(stream.Context())
		if !ok {
			return status.Error(codes.Unauthenticated, "mTLS required")
		}
		tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
		if !ok || len(tlsInfo.State.VerifiedChains) == 0 || len(tlsInfo.State.PeerCertificates) == 0 {
			return status.Error(codes.Unauthenticated, "verified client certificate required")
		}
		if tlsInfo.State.PeerCertificates[0].VerifyHostname(e.clientName) != nil {
			return status.Error(codes.PermissionDenied, "client certificate name rejected")
		}
	}
	e.mu.Lock()
	b := e.bound
	if e.draining || b == nil || b.run.Err() != nil {
		e.mu.Unlock()
		return status.Error(codes.Unavailable, "plugin offline")
	}
	if b.active != nil {
		e.mu.Unlock()
		return status.Error(codes.ResourceExhausted, "plugin already connected")
	}
	b.active = make(chan struct{})
	e.mu.Unlock()
	release := func() {
		e.mu.Lock()
		close(b.active)
		b.active = nil
		e.mu.Unlock()
	}

	life := b.life
	if life == nil {
		life = lifecycle.New()
	}
	authCtx, stopAuth := context.WithCancel(stream.Context())
	defer stopAuth()
	a := life.Begin(authCtx)
	stopBind := context.AfterFunc(b.run, stopAuth)
	grant := e.clientName
	var until time.Time
	var err error
	if e.verify != nil {
		p, ok := peer.FromContext(stream.Context())
		var info credentials.TLSInfo
		if ok {
			info, ok = p.AuthInfo.(credentials.TLSInfo)
		}
		tokens := metadata.ValueFromIncomingContext(stream.Context(), "authorization")
		if !ok || !info.State.HandshakeComplete || len(tokens) != 1 || !strings.HasPrefix(tokens[0], "Bearer ") || !validBearer(strings.TrimPrefix(tokens[0], "Bearer ")) {
			err = errors.New("invalid bearer")
		} else {
			check, cancel := context.WithTimeout(a, 10*time.Second)
			grant, until, err = e.verify(check, strings.TrimPrefix(tokens[0], "Bearer "))
			if check.Err() != nil {
				err = check.Err()
			}
			cancel()
			if grant == "" {
				err = errors.New("missing grant")
			}
		}
	}
	if err == nil {
		err = a.Authorize(grant, until)
	}
	stopBind()
	if err != nil {
		a.Finish("denied")
		release()
		return status.Error(codes.PermissionDenied, "admission denied")
	}
	if err := stream.SendHeader(metadata.Pairs(admittedHeader, "1")); err != nil {
		a.Complete(err)
		release()
		return err
	}
	ctx, interrupt := context.WithCancelCause(a)
	stop := context.AfterFunc(b.run, func() { interrupt(context.Canceled) })
	defer func() { stop(); interrupt(context.Canceled) }()
	// Returning from the RPC interrupts flow-controlled server I/O. Let the
	// session finish its End callback before admitting a replacement stream.
	done := make(chan error, 1)
	go func() {
		defer release()
		result := serveSession(ctx, b.row, stream, b.sessions, interrupt)
		a.Complete(result)
		done <- result
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		err := context.Cause(ctx)
		if errors.Is(err, lifecycle.ErrRevoked) || errors.Is(err, lifecycle.ErrExpired) {
			return status.Error(codes.PermissionDenied, "grant ended")
		}
		if errors.Is(err, io.EOF) || errors.Is(err, lifecycle.ErrClosed) || errors.Is(err, errSessionClosed) {
			return nil
		}
		return err
	}
}
