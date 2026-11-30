package rcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
	"github.com/gorilla/websocket"
)

type device struct {
	life              *lifecycle.Row
	serverCertificate CertificateProvider
	cfg               config
	provide           Provider
	sessions          tcp.Sessions
}

func (d *device) log(stage string, err error) {
	reason := "ok"
	if err != nil {
		reason = string(safeReason(err))
	}
	direction := "dial"
	if d.cfg.Listen != "" {
		direction = "accept"
	}
	log.Printf("rcp link=%s direction=%s stage=%s reason=%s", d.cfg.LinkID, direction, stage, reason)
}

func finishAttempt(a *lifecycle.Attempt, err error) {
	if err == nil {
		a.Finish("closed")
		return
	}
	a.Finish(string(safeReason(err)))
}

func safeReason(err error) failure {
	var f failure
	if errors.As(err, &f) {
		return f
	}
	if errors.Is(err, lifecycle.ErrRevoked) {
		return failure("revoked")
	}
	if errors.Is(err, lifecycle.ErrExpired) {
		return expired
	}
	if errors.Is(err, context.Canceled) {
		return done
	}
	return transport
}

func (d *device) connected(ctx, row context.Context, conn *websocket.Conn, c Credentials) (bool, error) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	d.log("handshake", nil)
	ch, err := handshake(conn, c, d.cfg.MaxMessage, time.Duration(d.cfg.HeartbeatMs)*time.Millisecond)
	if err != nil {
		if !time.Now().Before(c.ExpiresAt) {
			err = expired
		}
		var rejection string
		switch err {
		case credential, expired:
			rejection = rejectCredential
		case incompatible:
			rejection = rejectVersion
		}
		if rejection != "" {
			conn.SetWriteDeadline(time.Now().Add(time.Second))
			_ = conn.WriteMessage(websocket.BinaryMessage, []byte(rejection))
		}
		return false, err
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	d.log("ready", nil)
	return true, serveSession(ctx, row, ch, d.sessions)
}

func (d *device) authorize(a *lifecycle.Attempt, c Credentials) error {
	grant := c.GrantID
	if grant == "" {
		grant = d.cfg.LinkID
	}
	return a.Authorize(grant, c.OnlineUntil)
}
func dial(ctx context.Context, address string) (*websocket.Conn, error) {
	return dialWithRoots(ctx, address, nil)
}

func dialWithRoots(ctx context.Context, address string, roots *x509.CertPool) (*websocket.Conn, error) {
	u, err := endpoint(address)
	if err != nil {
		return nil, err
	}
	// Cancel a pending WebSocket upgrade as well as DNS/TCP dialing.
	dialer := websocket.Dialer{HandshakeTimeout: handshakeTimeout}
	if roots != nil {
		if u.Scheme != "wss" {
			return nil, credential
		}
		dialer.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots.Clone()}
	}
	var stop func() bool
	dialer.NetDialContext = func(connectCtx context.Context, network, addr string) (net.Conn, error) {
		c, e := (&net.Dialer{}).DialContext(connectCtx, network, addr)
		if e == nil {
			stop = context.AfterFunc(ctx, func() { c.Close() })
		}
		return c, e
	}
	conn, resp, err := dialer.DialContext(ctx, u.String(), nil)
	if stop != nil {
		stop()
	}
	if err == nil {
		return conn, nil
	}
	if resp != nil {
		defer resp.Body.Close()
		switch resp.StatusCode {
		case 401, 403:
			return nil, credential
		case 410:
			return nil, expired
		case 404:
			return nil, offline
		case 429, 502, 503, 504:
			return nil, unavailable
		default:
			return nil, refused
		}
	}
	return nil, transport
}

func (d *device) runDial(ctx, row context.Context) error {
	var previous string
	return d.retryDial(ctx, func() (opened bool, result error) {
		if err := d.life.WaitAllowed(ctx, previous); err != nil {
			return false, err
		}
		life := d.life
		if life == nil {
			life = lifecycle.New()
		}
		a := life.Begin(ctx)
		defer func() { finishAttempt(a, result) }()
		c, err := d.creds(a)
		if err != nil {
			return false, err
		}
		previous = c.GrantID
		if previous == "" {
			previous = d.cfg.LinkID
		}
		if err = d.authorize(a, c); err != nil {
			return false, err
		}
		conn, err := dialWithRoots(a, c.Address, c.WSSRoots)
		if err != nil {
			return false, err
		}
		ok, err := d.connected(a, row, conn, c)
		if cause := context.Cause(a); cause != nil {
			err = cause
		}
		return ok, err
	})
}

func (d *device) retryDial(ctx context.Context, attempt func() (bool, error)) error {
	delay := 250 * time.Millisecond
	refreshed := false
	for ctx.Err() == nil {
		d.log("dial", nil)
		opened, err := attempt()
		d.log("close", err)
		if ctx.Err() != nil {
			return nil
		}
		if opened {
			delay = 250 * time.Millisecond
			refreshed = false
		}
		switch safeReason(err) {
		case credential, expired:
			if refreshed {
				return err
			}
			refreshed = true
		case failure("revoked"), transport, offline, unavailable, peerClosed, peerRestarted, oversized, ErrProviderUnavailable:
		default:
			return nil
		}
		d.log("reconnect", err)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		delay = min(2*delay, 30*time.Second)
	}
	return nil
}

func (d *device) listen(row *rutis.Ctx) error {
	u, err := endpoint(d.cfg.Listen)
	if err != nil || u.RawQuery != "" || u.ForceQuery {
		return errors.New("invalid RCP listener address")
	}
	addr := u.Host
	if u.Port() == "" {
		port := "443"
		if u.Scheme == "ws" {
			port = "80"
		}
		addr = net.JoinHostPort(u.Hostname(), port)
	}
	var identity *tls.Config
	if u.Scheme == "wss" {
		identity, err = d.listenerTLS()
		if err != nil {
			return err
		}
	} else if d.cfg.Cert != "" || d.cfg.Key != "" || d.serverCertificate != nil {
		return errors.New("TLS settings require wss")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return errors.New("RCP listener bind failed")
	}
	if u.Scheme == "wss" {
		ln = tls.NewListener(ln, identity)
	}
	var active sync.Mutex
	upgrader := websocket.Upgrader{HandshakeTimeout: handshakeTimeout}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != u.EscapedPath() && !(u.EscapedPath() == "" && r.URL.EscapedPath() == "/") {
			http.NotFound(w, r)
			return
		}
		if !active.TryLock() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer active.Unlock()
		if row.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		life := d.life
		if life == nil {
			life = lifecycle.New()
		}
		a := life.Begin(row)
		var result error
		defer func() { finishAttempt(a, result) }()
		c, err := d.creds(a)
		result = err
		if errors.Is(err, ErrProviderUnavailable) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if result == nil {
			if c.Role != "daemon" {
				result = credential
			} else {
				result = d.authorize(a, c)
			}
		}
		if result != nil {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		result = err
		if err == nil {
			_, result = d.connected(a, row, conn, c)
			d.log("close", result)
		}
	})
	row.Go(func(ctx context.Context) error {
		stop := context.AfterFunc(ctx, func() { srv.Close() })
		defer stop()
		err := srv.Serve(ln)
		active.Lock()
		active.Unlock()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return transport
	})
	return nil
}

// CertificateProvider supplies the direct listener's current TLS key pair.
type CertificateProvider func(linkID string, hello *tls.ClientHelloInfo) (*tls.Certificate, error)

func (d *device) listenerTLS() (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if d.serverCertificate != nil {
		if d.cfg.Cert != "" || d.cfg.Key != "" {
			return nil, errors.New("choose a listener certificate provider or files")
		}
		cfg.GetCertificate = func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			cert, err := d.serverCertificate(d.cfg.LinkID, hello)
			if err != nil || cert == nil {
				return nil, errors.New("listener certificate unavailable")
			}
			return cert, nil
		}
		// Consult the provider on each handshake, including after rotation.
		cfg.SessionTicketsDisabled = true
	} else {
		cert, err := tls.LoadX509KeyPair(d.cfg.Cert, d.cfg.Key)
		if err != nil {
			return nil, errors.New("invalid listener TLS key pair")
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}

// Plugin builds the go:link-rcp definition. A nil provider reads the row's
// private credential file afresh on each outgoing or incoming connection.
func Plugin(provide Provider) *rutis.Definition { return PluginWithTLS(provide, nil) }

// PluginWithTLS additionally supplies in-memory key pairs to WSS listeners.
// The callback is scoped to listener rows of this definition.
func PluginWithTLS(provide Provider, serverCertificate CertificateProvider) *rutis.Definition {
	return rutis.Define(rutis.Plugin[config]{Name: "link-rcp", Inject: []string{"rutis/sessions"}, Apply: func(row *rutis.Ctx, c config) error {
		cfg, err := c.normalized()
		if err != nil {
			return err
		}
		p := provide
		if cfg.CredentialService != "" {
			if provide != nil || cfg.CredentialFile != "" || !lifecycle.Isolated(row, cfg.CredentialService) {
				return errors.New("credentialService requires an isolated, exclusive source")
			}
			var svc struct {
				Acquire func(context.Context, string) (Credentials, error)
			}
			if err = row.Use(cfg.CredentialService, &svc); err != nil {
				return err
			}
			p = svc.Acquire
		}
		if p == nil {
			if cfg.CredentialFile == "" {
				return errors.New("credentialFile required")
			}
			p = fileProvider(cfg.CredentialFile)
		}
		var sessions tcp.Sessions
		if err = row.Use("rutis/sessions", &sessions); err != nil {
			return err
		}
		life, err := lifecycle.Bind(row, cfg.LifecycleService)
		if err != nil {
			return err
		}
		d := &device{cfg: cfg, provide: p, sessions: sessions, life: life}
		if cfg.Listen != "" {
			d.serverCertificate = serverCertificate
			if cfg.TLSService != "" {
				if serverCertificate != nil || !lifecycle.Isolated(row, cfg.TLSService) {
					return errors.New("tlsService requires an isolated exclusive certificate provider")
				}
				var svc struct {
					Certificate func(context.Context, string) (struct {
						Cert []byte `json:"cert"`
						Key  []byte `json:"key"`
					}, error)
				}
				if err := row.Use(cfg.TLSService, &svc); err != nil {
					return err
				}
				d.serverCertificate = func(id string, hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
					check, cancel := context.WithTimeout(hello.Context(), handshakeTimeout)
					defer cancel()
					material, err := svc.Certificate(check, id)
					if err != nil || check.Err() != nil {
						return nil, credential
					}
					pair, err := tls.X509KeyPair(material.Cert, material.Key)
					if err != nil {
						return nil, credential
					}
					return &pair, nil
				}
			}
			return d.listen(row)
		}
		if cfg.Key != "" || cfg.Cert != "" || cfg.TLSService != "" {
			return errors.New("TLS key pair requires listen")
		}
		row.Go(func(ctx context.Context) error { return d.runDial(ctx, row) })
		return nil
	}})
}
