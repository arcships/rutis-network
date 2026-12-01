package wslink

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/arcships/rutis-network/link/lifecycle"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
	"github.com/gorilla/websocket"
)

type config struct {
	TLSService        string `json:"tlsService,omitempty"`
	LifecycleService  string `json:"lifecycleService,omitempty"`
	CredentialService string `json:"credentialService,omitempty"`
	Anonymous         bool   `json:"anonymous,omitempty"`
	Address           string `json:"address"`
	TokenFile         string `json:"tokenFile"`
	CA                string `json:"ca,omitempty"`
	Cert              string `json:"cert,omitempty"`
	Key               string `json:"key,omitempty"`
}

var bearer = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func (c config) endpoint() (*url.URL, error) {
	u, err := url.Parse(c.Address)
	expected := "wss"
	if c.TLSService != "" && (c.CA != "" || c.Cert != "" || c.Key != "") {
		return nil, errors.New("choose tlsService or TLS files")
	}
	if c.Anonymous {
		expected = "ws"
	}
	if err != nil || u.Scheme != expected || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(c.Address, "#") {
		return nil, fmt.Errorf("address requires a %s URL with a host and optional path", expected)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	if c.Anonymous {
		if c.TLSService != "" || c.CredentialService != "" || c.TokenFile != "" || c.CA != "" || c.Cert != "" || c.Key != "" {
			return nil, errors.New("anonymous ws excludes token and TLS settings")
		}
		return u, nil
	}
	if c.CredentialService != "" {
		if c.TokenFile != "" {
			return nil, errors.New("choose one bearer source")
		}
		return u, nil
	}
	if c.TokenFile == "" {
		return nil, errors.New("tokenFile or credentialService required")
	}
	return u, nil
}

func readBearer(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read tokenFile: %w", err)
	}
	token := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if !bearer.MatchString(token) {
		return "", errors.New("tokenFile must contain one bearer token")
	}
	return token, nil
}

func schema(listen bool) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	// The outer schema requires non-null values. Using null in a branch
	// excludes that option on hosts that ignore not and boolean schemas.
	absent := map[string]any{"type": "null"}
	props := map[string]any{"address": text, "tlsService": text, "credentialService": text, "tokenFile": text, "lifecycleService": text, "anonymous": map[string]any{"type": "boolean"}}
	var tlsChoice map[string]any
	if listen {
		props["cert"], props["key"] = text, text
		tlsChoice = map[string]any{"oneOf": []map[string]any{
			{"required": []string{"cert", "key"}, "properties": map[string]any{"tlsService": absent}},
			{"required": []string{"tlsService"}, "properties": map[string]any{"cert": absent, "key": absent}},
		}}
	} else {
		props["ca"] = text
		tlsChoice = map[string]any{"anyOf": []map[string]any{
			{"properties": map[string]any{"ca": absent}},
			{"properties": map[string]any{"tlsService": absent}},
		}}
	}
	bearerChoice := map[string]any{"oneOf": []map[string]any{
		{"required": []string{"tokenFile"}, "properties": map[string]any{"credentialService": absent}},
		{"required": []string{"credentialService"}, "properties": map[string]any{"tokenFile": absent}},
	}}
	return map[string]any{"type": "object", "properties": props, "required": []string{"address"}, "additionalProperties": false,
		"oneOf": []map[string]any{
			{"properties": map[string]any{"anonymous": map[string]any{"const": false}}, "allOf": []map[string]any{bearerChoice, tlsChoice}},
			{"required": []string{"anonymous"}, "properties": map[string]any{
				"anonymous": map[string]any{"const": true}, "tokenFile": absent, "credentialService": absent,
				"tlsService": absent, "ca": absent, "cert": absent, "key": absent,
			}},
		}}
}

type decision struct {
	Grant       string    `json:"grant"`
	OnlineUntil time.Time `json:"onlineUntil,omitempty"`
}
type bearerClient struct {
	Acquire func(context.Context, string) (string, error)
}
type bearerIssuer struct {
	Redeem func(context.Context, string, string) (decision, error)
}

func localService[T any](row *rutis.Ctx, name string) (*T, error) {
	if name == "" {
		return nil, nil
	}
	if !lifecycle.Isolated(row, name) {
		return nil, errors.New("credential provider requires isolate")
	}
	var s T
	if err := row.Use(name, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

type listener struct {
	life         *lifecycle.Row
	provider     *bearerIssuer
	anonymous    bool
	path         string
	tokenFile    string
	sessions     tcp.Sessions
	ctx          context.Context
	row          context.Context
	active       sync.Mutex
	pingInterval time.Duration
}

func (l *listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.EscapedPath() != l.path || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	var proof string
	if !l.anonymous {
		scheme, value, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		proof = strings.TrimLeft(value, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || len(r.Header.Values("Authorization")) != 1 || !bearer.MatchString(proof) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if l.provider == nil {
			current, err := readBearer(l.tokenFile)
			if err != nil {
				http.Error(w, "bearer unavailable", http.StatusServiceUnavailable)
				return
			}
			expected, supplied := sha256.Sum256([]byte(current)), sha256.Sum256([]byte(proof))
			if subtle.ConstantTimeCompare(expected[:], supplied[:]) != 1 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
	}
	// Gorilla reads the first field line for both parsing and negotiation.
	if offers := r.Header.Values("Sec-WebSocket-Protocol"); len(offers) > 1 {
		r = r.Clone(r.Context())
		r.Header.Set("Sec-WebSocket-Protocol", strings.Join(offers, ","))
	}
	if !slices.Contains(websocket.Subprotocols(r), protocol) {
		http.Error(w, "expected "+protocol, http.StatusBadRequest)
		return
	}
	// Go's sessions.open exposes one addressable session handle per row.
	if !l.active.TryLock() {
		http.Error(w, "listener busy", http.StatusServiceUnavailable)
		return
	}
	defer l.active.Unlock()
	if l.ctx.Err() != nil {
		http.Error(w, "listener stopped", http.StatusServiceUnavailable)
		return
	}
	life := l.life
	if life == nil {
		life = lifecycle.New()
	}
	a := life.Begin(l.ctx)
	defer a.Finish("admission-denied")
	var grant string
	var until time.Time
	if !l.anonymous {
		grant = "bearer"
	}
	if l.provider != nil {
		// Complete the local Upgrade preconditions before consuming a one-use grant.
		nonce, e := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key"))
		if r.Method != "GET" || !websocket.IsWebSocketUpgrade(r) || r.Header.Get("Sec-WebSocket-Version") != "13" || len(r.Header.Values("Sec-WebSocket-Key")) != 1 || e != nil || len(nonce) != 16 {
			http.Error(w, "invalid upgrade", 400)
			return
		}
		if origin := r.Header.Values("Origin"); len(origin) != 0 {
			u, e := url.Parse(origin[0])
			if len(origin) != 1 || e != nil || !strings.EqualFold(u.Host, r.Host) {
				http.Error(w, "forbidden", 403)
				return
			}
		}
		check, cancel := context.WithTimeout(a, 5*time.Second)
		d, err := l.provider.Redeem(check, l.path, proof)
		if check.Err() != nil {
			err = check.Err()
		}
		cancel()
		if err != nil || d.Grant == "" {
			http.Error(w, "forbidden", 403)
			return
		}
		grant, until = d.Grant, d.OnlineUntil
	}
	if a.Authorize(grant, until) != nil {
		http.Error(w, "forbidden", 403)
		return
	}
	upgrade := websocket.Upgrader{Subprotocols: []string{protocol}, HandshakeTimeout: 5 * time.Second}
	conn, err := upgrade.Upgrade(w, r, nil)
	if err != nil {
		a.Finish("upgrade-failed")
		return
	}
	finishAttempt(a, serveSession(a, l.row, conn, l.sessions, l.pingInterval))
}

var Listen = rutis.Define(rutis.Plugin[config]{
	Name: "link-websocket-listen", Inject: []string{"rutis/sessions"}, Schema: schema(true),
	Apply: func(row *rutis.Ctx, cfg config) error {
		u, err := cfg.endpoint()
		if err != nil {
			return err
		}
		if cfg.CA != "" {
			return errors.New("ca is a dial setting")
		}
		source, err := localService[tlsProvider](row, cfg.TLSService)
		if err != nil {
			return err
		}
		identity, err := cfg.listenerTLS(source)
		if err != nil {
			return err
		}
		provider, err := localService[bearerIssuer](row, cfg.CredentialService)
		if err != nil {
			return err
		}
		life, err := lifecycle.Bind(row, cfg.LifecycleService)
		if err != nil {
			return err
		}
		var sessions tcp.Sessions
		if err = row.Use("rutis/sessions", &sessions); err != nil {
			return err
		}
		port := u.Port()
		if port == "" {
			port = "443"
			if cfg.Anonymous {
				port = "80"
			}
		}
		socket, err := net.Listen("tcp", net.JoinHostPort(u.Hostname(), port))
		if err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(row)
		l := &listener{life: life, provider: provider, anonymous: cfg.Anonymous, path: u.EscapedPath(), tokenFile: cfg.TokenFile, sessions: sessions, ctx: ctx, row: row, pingInterval: pingInterval}
		server := &http.Server{
			Handler:           l,
			BaseContext:       func(net.Listener) context.Context { return ctx },
			TLSConfig:         identity,
			ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10,
		}
		row.Go(func(context.Context) error {
			stop := context.AfterFunc(ctx, func() { _ = server.Close() })
			var err error
			if cfg.Anonymous {
				err = server.Serve(socket)
			} else {
				err = server.ServeTLS(socket, "", "")
			}
			stop()
			cancel()
			_ = server.Close()
			l.active.Lock() // ServeTLS does not join hijacked connections.
			l.active.Unlock()
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		})
		return nil
	},
})

func clientTLS(ca string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = x509.NewCertPool()
		if !cfg.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("ca must contain a PEM certificate")
		}
	}
	return cfg, nil
}

const maxDelay = 30 * time.Second

func dial(ctx context.Context, address, token string, tlsConfig *tls.Config) (*websocket.Conn, time.Duration, error) {
	dialer := websocket.Dialer{TLSClientConfig: tlsConfig, Subprotocols: []string{protocol}, HandshakeTimeout: 8 * time.Second}
	// Gorilla reads the Upgrade response directly from the socket. Its own
	// handshake context is canceled even on success, so watch the row context.
	var stopClose func() bool
	dialer.NetDialContext = func(connectCtx context.Context, network, addr string) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(connectCtx, network, addr)
		if err == nil {
			stopClose = context.AfterFunc(ctx, func() { _ = raw.Close() })
		}
		return raw, err
	}
	var header http.Header
	if token != "" {
		if !strings.HasPrefix(address, "wss://") {
			return nil, 0, errors.New("bearer requires wss")
		}
		header = http.Header{"Authorization": {"Bearer " + token}}
	}
	conn, resp, err := dialer.DialContext(ctx, address, header)
	if stopClose != nil {
		stopClose()
	}
	if resp != nil {
		defer resp.Body.Close()
	}
	if ctx.Err() != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, 0, ctx.Err()
	}
	if err != nil {
		var failure *tls.CertificateVerificationError
		if errors.As(err, &failure) || resp != nil && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized) {
			return nil, maxDelay, err
		}
		if resp != nil && (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUpgradeRequired) {
			return nil, 0, errIncompatible
		}
		return nil, 0, err
	}
	if conn.Subprotocol() != protocol {
		_ = conn.Close()
		return nil, 0, errIncompatible
	}
	return conn, 0, nil
}

var Dial = rutis.Define(rutis.Plugin[config]{
	Name: "link-websocket-dial", Inject: []string{"rutis/sessions"}, Schema: schema(false),
	Apply: func(row *rutis.Ctx, cfg config) error {
		u, err := cfg.endpoint()
		if err != nil {
			return err
		}
		if cfg.Cert != "" || cfg.Key != "" {
			return errors.New("cert and key are listen settings")
		}
		source, err := localService[tlsProvider](row, cfg.TLSService)
		if err != nil {
			return err
		}
		identity, err := cfg.dialTLS(source)
		if err != nil {
			return err
		}
		provider, err := localService[bearerClient](row, cfg.CredentialService)
		if err != nil {
			return err
		}
		life, err := lifecycle.Bind(row, cfg.LifecycleService)
		if err != nil {
			return err
		}
		var sessions tcp.Sessions
		if err = row.Use("rutis/sessions", &sessions); err != nil {
			return err
		}
		row.Go(func(ctx context.Context) error {
			return runDial(ctx, row, life, u, cfg.TokenFile, provider, identity, sessions)
		})
		return nil
	},
})

func runDial(ctx, row context.Context, life *lifecycle.Row, u *url.URL, tokenFile string, provider *bearerClient, identity func(context.Context) (*tls.Config, error), sessions tcp.Sessions) error {
	const initial = 500 * time.Millisecond
	backoff := initial
	for ctx.Err() == nil {
		grant := "bearer"
		if u.Scheme == "ws" {
			grant = ""
		}
		if err := life.WaitAllowed(ctx, grant); err != nil {
			return err
		}
		a, err := lifecycle.Start(ctx, life, grant)
		if errors.Is(err, lifecycle.ErrRevoked) {
			continue
		}
		if err != nil {
			return err
		}
		var current string
		if tokenFile != "" {
			current, err = readBearer(tokenFile)
		}
		if provider != nil {
			check, cancel := context.WithTimeout(a, 5*time.Second)
			current, err = provider.Acquire(check, u.String())
			if check.Err() != nil {
				err = check.Err()
			}
			cancel()
			if err != nil || !bearer.MatchString(current) {
				a.Finish("provider-unavailable")
				err = errors.New("bearer unavailable")
			}
		}
		var minimum time.Duration
		var conn *websocket.Conn
		if err == nil {
			var cfg *tls.Config
			cfg, err = identity(a)
			if err != nil {
				a.Finish("invalid-credentials")
			} else {
				conn, minimum, err = dial(a, u.String(), current, cfg)
			}
		}
		if err == nil {
			opened := time.Now()
			err = serveSession(a, row, conn, sessions, pingInterval)
			if time.Since(opened) >= time.Minute {
				backoff = initial
			}
		}
		finishAttempt(a, err)
		if errors.Is(err, errIncompatible) {
			return err
		}
		var closed *websocket.CloseError
		if errors.As(err, &closed) {
			if closed.Code == 4003 {
				minimum = maxDelay
			}
			// The peer controls the close reason. Log only the wire code.
			err = fmt.Errorf("websocket closed with code %d", closed.Code)
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "link-websocket-dial %s: %v\n", u.Host, err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(max(backoff, minimum)):
		}
		backoff = min(backoff*2, maxDelay)
	}
	return ctx.Err()
}
