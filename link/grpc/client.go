package grpclink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/grpc/wire"
	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// Identity points to the trust roots and the local certificate/key pair.
type Identity struct {
	CAFile   string `json:"caFile"`
	CertFile string `json:"certFile"`
	KeyFile  string `json:"keyFile"`
}

func (id Identity) TLSConfig() (*tls.Config, error) {
	return id.tlsConfig(true)
}

var errTLSFilesPending = errors.New("TLS identity files not available yet")

func (id Identity) tlsConfig(requireCert bool) (*tls.Config, error) {
	if id.CAFile == "" || (requireCert || id.CertFile != "" || id.KeyFile != "") && (id.CertFile == "" || id.KeyFile == "") {
		return nil, errors.New("missing TLS identity path")
	}
	ca, err := os.ReadFile(id.CAFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errTLSFilesPending
	}
	if err != nil {
		return nil, errors.New("unable to read CA file")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid CA file")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	if requireCert || id.CertFile != "" || id.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(id.CertFile, id.KeyFile)
		if errors.Is(err, os.ErrNotExist) {
			return nil, errTLSFilesPending
		}
		if err != nil {
			return nil, errors.New("invalid certificate/key pair")
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

type ClientConfig struct {
	TLSService        string `json:"tlsService,omitempty"`
	CredentialService string `json:"credentialService,omitempty"`
	LifecycleService  string `json:"lifecycleService,omitempty"`
	Identity
	Plaintext  bool         `json:"plaintext,omitempty"`
	Cloud      *CloudConfig `json:"cloud,omitempty"`
	Address    string       `json:"address"`
	ServerName string       `json:"serverName"`
}

// These options have non-null types in the outer schema. Rutis also checks
// the null type inside a branch, including on hosts that ignore boolean schemas.
var absentOption = map[string]any{"type": "null"}

var ClientPlugin = rutis.Define(rutis.Plugin[ClientConfig]{
	Name: "link-grpc", Inject: []string{"rutis/sessions"},
	Schema: map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"address"},
		"anyOf": []map[string]any{
			{"properties": map[string]any{"credentialService": absentOption}},
			{"properties": map[string]any{"certFile": absentOption, "keyFile": absentOption,
				"cloud": map[string]any{"properties": map[string]any{"bearerFile": absentOption}}}},
		},
		"oneOf": []map[string]any{
			{"required": []string{"plaintext"}, "properties": map[string]any{"plaintext": map[string]any{"const": true}, "cloud": absentOption, "credentialService": absentOption, "tlsService": absentOption, "caFile": absentOption, "certFile": absentOption, "keyFile": absentOption, "serverName": absentOption}},
			{"required": []string{"tlsService"}, "properties": map[string]any{"plaintext": map[string]any{"const": false}, "caFile": absentOption, "certFile": absentOption, "keyFile": absentOption}},
			{"required": []string{"caFile"}, "properties": map[string]any{"tlsService": absentOption, "plaintext": map[string]any{"const": false}}, "anyOf": []map[string]any{
				{"required": []string{"certFile", "keyFile"}}, {"required": []string{"credentialService"}},
				{"required": []string{"cloud"}, "properties": map[string]any{"cloud": map[string]any{"required": []string{"bearerFile"}}}},
			}},
		},
		"properties": map[string]any{
			"plaintext": map[string]any{"type": "boolean"},
			"cloud": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"pair", "target"}, "properties": map[string]any{
				"pair":         map[string]any{"type": "string", "minLength": 1},
				"target":       map[string]any{"type": "string", "minLength": 1},
				"region":       map[string]any{"type": "string"},
				"bearerFile":   map[string]any{"type": "string", "minLength": 1},
				"load":         map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
				"capabilities": map[string]any{"type": "array", "maxItems": 32, "items": map[string]any{"type": "string"}},
			}},
			"tlsService": map[string]any{"type": "string", "minLength": 1}, "credentialService": map[string]any{"type": "string", "minLength": 1}, "lifecycleService": map[string]any{"type": "string"}, "address": map[string]any{"type": "string", "minLength": 1},
			"serverName": map[string]any{"type": "string", "minLength": 1},
			"caFile":     map[string]any{"type": "string", "minLength": 1},
			"certFile":   map[string]any{"type": "string", "minLength": 1},
			"keyFile":    map[string]any{"type": "string", "minLength": 1},
		},
	},
	Apply: func(row *rutis.Ctx, cfg ClientConfig) error {
		_, err := MountClient(row, cfg)
		return err
	},
})

// Client manages the connection for one device row. An embedding plugin can
// call Start, Stop and Status locally. Unloading the row always stops retries.
type Client struct {
	tlsProvider        *tlsProvider
	acquire            func(context.Context, string) (string, error)
	life               *lifecycle.Row
	row                context.Context
	config             ClientConfig
	sessions           tcp.Sessions
	mu                 sync.Mutex
	cancel             context.CancelFunc
	done               chan struct{}
	statusMu           sync.Mutex
	state              ClientStatus
	registrationMu     sync.RWMutex
	advertised         *wire.Registration
	previousGeneration uint64 // used only by the current connection loop
}

type ClientStatus struct {
	Reason     string    `json:"reason,omitempty"`
	Region     string    `json:"region,omitempty"`
	Generation uint64    `json:"generation,omitempty"`
	Phase      string    `json:"phase"`
	LastError  string    `json:"lastError,omitempty"`
	RetryAt    time.Time `json:"retryAt,omitzero"`
}

func MountClient(row *rutis.Ctx, cfg ClientConfig) (*Client, error) {
	if !validAddress(cfg.Address) {
		return nil, errors.New("address must be host:port")
	}
	if cloud := cfg.Cloud; cloud != nil {
		copy := *cloud
		copy.Capabilities = slices.Clone(cloud.Capabilities)
		cfg.Cloud = &copy
		if !validRegistration(cloud.registration()) {
			return nil, errors.New("invalid cloud registration")
		}
	}

	if cfg.TLSService != "" && (cfg.Plaintext || cfg.Identity != (Identity{}) || !lifecycle.Isolated(row, cfg.TLSService)) {
		return nil, errors.New("tlsService requires an isolated TLS configuration without credential files")
	}
	var sessions tcp.Sessions
	if err := row.Use("rutis/sessions", &sessions); err != nil {
		return nil, err
	}
	life, err := lifecycle.Bind(row, cfg.LifecycleService)
	if err != nil {
		return nil, err
	}
	c := &Client{life: life, row: row, config: cfg, sessions: sessions}
	if cfg.TLSService != "" {
		var provider tlsProvider
		if err := row.Use(cfg.TLSService, &provider); err != nil {
			return nil, err
		}
		c.tlsProvider = &provider
	}
	if cfg.CredentialService != "" {
		if cfg.Plaintext || (cfg.Cloud != nil && cfg.Cloud.BearerFile != "") || cfg.CertFile != "" || cfg.KeyFile != "" || !lifecycle.Isolated(row, cfg.CredentialService) {
			return nil, errors.New("credentialService requires an isolated TLS bearer configuration without credential files")
		}
		var svc struct {
			Acquire func(context.Context, string) (string, error)
		}
		if err = row.Use(cfg.CredentialService, &svc); err != nil {
			return nil, err
		}
		c.acquire = svc.Acquire
	}
	row.Effect(func(context.Context) error {
		c.Stop()
		return nil
	})
	if err := c.Start(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) Status() ClientStatus {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	return c.state
}

func (c *Client) set(s ClientStatus) {
	c.statusMu.Lock()
	defer c.statusMu.Unlock()
	c.state = s
}

func (c *Client) newConn(ctx context.Context) (*grpc.ClientConn, error) {
	if c.config.Plaintext {
		if c.config.Cloud != nil || c.config.Identity != (Identity{}) || c.config.ServerName != "" {
			return nil, errors.New("plaintext requires a dedicated direct endpoint without TLS or cloud credentials")
		}
		return newTransport(c.config.Address, insecure.NewCredentials())
	}
	return c.dialTLS(ctx, c.config.Address, c.config.ServerName)
}

// DialControl opens the mTLS connection used by a regional agent or operator.
func DialControl(address, serverName string, id Identity) (*grpc.ClientConn, error) {
	if !validAddress(address) || !label(serverName) {
		return nil, errors.New("invalid directory address or server name")
	}
	return dial(id, address, serverName, true)
}

func dial(id Identity, address, name string, requireCert bool) (*grpc.ClientConn, error) {
	tc, err := id.tlsConfig(requireCert)
	if err != nil {
		return nil, err
	}
	tc.ServerName = name
	return newTransport(address, credentials.NewTLS(tc))
}

func newTransport(address string, creds credentials.TransportCredentials) (*grpc.ClientConn, error) {
	return grpc.NewClient("passthrough:///"+address,
		grpc.WithTransportCredentials(creds),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 5 * time.Minute, Timeout: 20 * time.Second}),
		grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(MaxWireSize), grpc.MaxCallRecvMsgSize(MaxWireSize)))
}

func (c *Client) Start() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.row.Err(); err != nil {
		return err
	}
	if c.cancel != nil {
		select {
		case <-c.done:
		default:
			phase := c.Status().Phase
			if phase != "replaced" && phase != "incompatible" {
				return nil
			}
			<-c.done
		}
		c.cancel()
		c.cancel = nil
	}
	// Preserve eager validation of file configuration. Host I/O runs in the
	// cancellable attempt, outside the lifecycle command lock.
	var conn *grpc.ClientConn
	if c.tlsProvider == nil {
		var err error
		conn, err = c.newConn(c.row)
		if err != nil && !errors.Is(err, errTLSFilesPending) {
			return err
		}
	}
	c.previousGeneration = 0
	ctx, cancel := context.WithCancel(c.row)
	c.cancel = cancel
	done := make(chan struct{})
	c.done = done
	c.set(ClientStatus{Phase: "connecting"})
	go func() {
		defer close(done)
		c.run(ctx, conn)
	}()
	return nil
}

func (c *Client) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
		<-c.done
		c.cancel = nil
	}
	c.set(ClientStatus{Phase: "stopped"})
}

func (c *Client) run(ctx context.Context, conn *grpc.ClientConn) {
	backoff := 500 * time.Millisecond
	for {
		c.set(ClientStatus{Phase: "connecting"})
		started := time.Now()
		err := c.connect(ctx, conn)
		if conn != nil {
			conn.Close()
			conn = nil
		}
		if ctx.Err() != nil {
			break
		}
		if time.Since(started) >= time.Minute {
			backoff = 500 * time.Millisecond
		}
		code := status.Code(err)
		reason := "stream-ended"
		if err != nil {
			reason = code.String()
		}
		s := c.Status()
		s.LastError = reason
		for _, d := range status.Convert(err).Details() {
			if info, ok := d.(*errdetails.ErrorInfo); ok && info.Domain == "rutis.link.v1" {
				s.Reason = info.Reason
			}
		}
		if c.config.Cloud != nil {
			switch {
			case code == codes.Aborted && s.Reason == "REPLACED":
				s.Phase = "replaced"
				c.set(s)
				return
			case code == codes.Unimplemented:
				s.Phase = "incompatible"
				c.set(s)
				return
			}
		}
		wait := retryDelay(code, s.Reason, c.config.Cloud != nil, backoff)
		if wait == 0 {
			backoff = 500 * time.Millisecond
			continue
		}
		s.Phase = "retrying"
		s.RetryAt = time.Now().Add(wait)
		c.set(s)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(2*backoff, 30*time.Second)
	}
}

// A pairing timeout has already waited at the relay. After a peer replacement
// the new peer is already waiting. Neither case needs an additional delay.
func retryDelay(code codes.Code, reason string, cloud bool, backoff time.Duration) time.Duration {
	if cloud && ((code == codes.Unavailable && reason == "PAIR_TIMEOUT") || (code == codes.Aborted && reason == "PEER_REPLACED")) {
		return 0
	}
	if code == codes.PermissionDenied || code == codes.Unauthenticated {
		return 30 * time.Second
	}
	return backoff
}

func (c *Client) connect(parent context.Context, conn *grpc.ClientConn) (result error) {
	grant := c.config.ServerName
	if !c.config.Plaintext && grant == "" {
		grant = c.config.Address
	}
	if c.config.Cloud != nil {
		grant = c.config.Cloud.Pair
	}
	if err := c.life.WaitAllowed(parent, grant); err != nil {
		return err
	}
	a, err := lifecycle.Start(parent, c.life, grant)
	if err != nil {
		return status.Error(codes.PermissionDenied, "grant revoked")
	}
	parent = a
	admitted := false
	defer func() {
		switch {
		case result == errBearerUnavailable:
			a.Finish("provider-unavailable")
		case result == errInvalidBearer:
			a.Finish("invalid-credentials")
		case result == errBearerWithdrawn:
			a.Finish("revoked")
		case status.Code(result) == codes.PermissionDenied || status.Code(result) == codes.Unauthenticated:
			if admitted {
				a.Finish("rejected")
				return
			}
			a.Finish("admission-denied")
		default:
			a.Complete(result)
		}
	}()
	if conn == nil {
		conn, err = c.newConn(a)
		if err != nil {
			a.Finish("invalid-credentials")
			return status.Error(codes.FailedPrecondition, err.Error())
		}
		defer conn.Close()
	}
	if c.acquire != nil && c.config.Cloud == nil {
		parent, err = c.bearerContext(parent)
		if err != nil {
			return err
		}
	}
	timeout := 10 * time.Second
	open := wire.NewLinkClient(conn).Tunnel
	state := ClientStatus{}
	var member *wire.Member
	var directoryBearer string
	if cfg := c.config.Cloud; cfg != nil {
		route, bearer, err := c.resolve(parent, conn)
		if err != nil {
			return err
		}
		member, directoryBearer = route.Member, bearer
		if !label(member.GetTenant()) || !label(member.GetId()) || !validAddress(route.Address) || !label(route.ServerName) || !label(route.Region) || len(route.Ticket) != 64 || route.Generation == 0 {
			return status.Error(codes.FailedPrecondition, "invalid route")
		}
		c.previousGeneration = route.Generation
		regional, err := c.dialTLS(parent, route.Address, route.ServerName)
		if err != nil {
			a.Finish("invalid-credentials")
			return status.Error(codes.FailedPrecondition, "invalid regional credentials")
		}
		defer regional.Close()
		parent = metadata.NewOutgoingContext(parent, metadata.Pairs(versionHeader, "1", pairHeader, cfg.Pair, targetHeader, cfg.Target, generationHeader, strconv.FormatUint(route.Generation, 10), ticketHeader, route.Ticket))
		open = wire.NewCloudRelayClient(regional).Tunnel
		timeout = 45 * time.Second
		state = ClientStatus{Phase: "pairing", Region: route.Region, Generation: route.Generation}
		c.set(state)
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	// Bound the admission handshake independently of the long-lived stream.
	timer := time.AfterFunc(timeout, func() { cancel(context.DeadlineExceeded) })
	defer timer.Stop()
	stream, err := open(ctx)
	if err != nil {
		return err
	}
	header, err := stream.Header()
	if err != nil {
		return err
	}
	if accepted := header.Get(admittedHeader); len(accepted) != 1 || accepted[0] != "1" {
		// A trailers-only rejection carries its gRPC status on Recv.
		if _, err := stream.Recv(); err != nil {
			return err
		}
		return status.Error(codes.FailedPrecondition, "missing admission acknowledgement")
	}
	if !timer.Stop() {
		return context.DeadlineExceeded
	}
	admitted = true
	var refreshDone chan error
	if c.config.Cloud != nil {
		refreshDone = make(chan error, 1)
		go func() {
			ticker := time.NewTicker(registrationInterval)
			defer ticker.Stop()
			refreshErr := c.refreshRegistration(ctx, conn, member, directoryBearer, ticker.C)
			if refreshErr != nil {
				cancel(refreshErr)
			}
			refreshDone <- refreshErr
		}()
	}
	state.Phase = "admitted"
	c.set(state)
	err = serveSession(ctx, c.row, stream, c.sessions, cancel)
	if refreshDone != nil {
		cancel(nil)
		if refreshErr := <-refreshDone; refreshErr != nil && errors.Is(context.Cause(ctx), refreshErr) {
			return refreshErr
		}
	}
	return err
}
