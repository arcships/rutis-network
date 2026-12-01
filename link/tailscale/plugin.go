package tailscale

import (
	"context"
	"errors"
	"fmt"
	"github.com/arcships/rutis-network/link/lifecycle"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"tailscale.com/ipn"
	"time"

	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
	"tailscale.com/tailcfg"
	"tailscale.com/util/dnsname"
)

type embeddedNode struct {
	Hostname string `json:"hostname"`
	StateDir string `json:"stateDir"`
}

const defaultPort = 7443

type discovery struct {
	Tag  string `json:"tag"`
	Port uint16 `json:"port,omitempty"`
}

type config struct {
	ConnectionPolicy  string        `json:"connectionPolicy,omitempty"`
	ReadinessService  string        `json:"readinessService,omitempty"`
	LifecycleService  string        `json:"lifecycleService,omitempty"`
	Discover          *discovery    `json:"discover,omitempty"`
	AllowTag          string        `json:"allowTag,omitempty"`
	Dial              string        `json:"dial,omitempty"`
	Listen            string        `json:"listen,omitempty"`
	AllowPeer         string        `json:"allowPeer,omitempty"`
	CredentialService string        `json:"credentialService,omitempty"`
	TSNet             *embeddedNode `json:"tsnet,omitempty"`
}

func validPeer(value string) bool {
	if ip, err := netip.ParseAddr(value); err == nil {
		return ip.Zone() == "" && !ip.IsUnspecified()
	}
	return value != "" && dnsname.ValidHostname(value) == nil
}

func (c config) endpoint() (host string, port uint16, err error) {
	if (c.ConnectionPolicy != "" || c.ReadinessService != "") && (c.Dial != "" || c.Discover != nil) {
		return "", 0, errors.New("connectionPolicy and readinessService apply only to listeners")
	}
	if c.ConnectionPolicy != "" && c.ConnectionPolicy != "replace" && c.ConnectionPolicy != "independent" {
		return "", 0, errors.New("connectionPolicy must be replace or independent")
	}
	if name := c.ReadinessService; name != "" && (strings.TrimSpace(name) != name || strings.ContainsAny(name, "#:\x00\r\n") || strings.HasPrefix(name, "rutis/") || name == c.LifecycleService || name == c.CredentialService) {
		return "", 0, errors.New("readinessService requires a distinct service name")
	}
	if c.TSNet != nil && (dnsname.ValidLabel(c.TSNet.Hostname) != nil || !filepath.IsAbs(c.TSNet.StateDir)) {
		return "", 0, errors.New("tsnet requires hostname and an absolute stateDir unique to this row")
	}
	if c.Discover != nil {
		if c.Dial != "" || c.Listen != "" || c.AllowTag != "" || c.AllowPeer != "" {
			return "", 0, errors.New("discover cannot be combined with dial, listen, allowTag or allowPeer")
		}
		if err := tailcfg.CheckTag(c.Discover.Tag); err != nil {
			return "", 0, fmt.Errorf("discover.tag: %w", err)
		}
		if c.Discover.Port == 0 {
			return "", defaultPort, nil
		}
		return "", c.Discover.Port, nil
	}
	address := c.Dial
	if c.Dial != "" {
		if c.Listen != "" || c.AllowTag != "" || c.AllowPeer != "" {
			return "", 0, errors.New("dial cannot be combined with listener settings")
		}
	} else {
		address = c.Listen
		if c.AllowTag != "" {
			if c.AllowPeer != "" {
				return "", 0, errors.New("choose one of allowPeer and allowTag")
			}
			if err := tailcfg.CheckTag(c.AllowTag); err != nil {
				return "", 0, fmt.Errorf("allowTag: %w", err)
			}
			if address == "" {
				return "", defaultPort, nil
			}
		} else if address == "" || !validPeer(c.AllowPeer) {
			return "", 0, errors.New("configure dial, discover or a listener with an allowed peer or tag")
		}
	}
	host, raw, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0, err
	}
	p, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || c.Dial != "" && (p == 0 || !validPeer(host)) {
		return "", 0, errors.New("invalid endpoint: use host:port for dial, or [tailnet-IP]:port for listen")
	}
	if c.Dial == "" && host != "" {
		if ip, err := netip.ParseAddr(host); err != nil || ip.IsUnspecified() || ip.Zone() != "" {
			return "", 0, errors.New("listen requires a local tailnet IP address")
		}
	}
	return host, uint16(p), nil
}

var Plugin = NewPlugin(nil)

// NewPlugin lets an embedding host select enrollment credentials and storage
// for its tsnet rows. System-daemon rows never invoke enroll.
func NewPlugin(enroll EnrollmentProvider) *rutis.Definition {
	return rutis.Define(rutis.Plugin[config]{
		Name:   "link-tailscale",
		Inject: []string{"rutis/sessions"},
		Apply: func(row *rutis.Ctx, cfg config) error {
			host, port, err := cfg.endpoint()
			if err != nil {
				return err
			}
			var sessions tcp.Sessions
			if err := row.Use("rutis/sessions", &sessions); err != nil {
				return err
			}
			startup, endStartup := context.WithTimeout(row, 30*time.Second)
			defer endStartup()
			life, err := lifecycle.Bind(row, cfg.LifecycleService)
			if err != nil {
				return err
			}
			source := enroll
			if cfg.CredentialService != "" {
				if source != nil || cfg.TSNet == nil || !lifecycle.Isolated(row, cfg.CredentialService) {
					return errors.New("tsnet credentialService requires an isolated local provider")
				}
				var svc struct {
					Acquire func(context.Context, string, string) (string, error)
				}
				if err = row.Use(cfg.CredentialService, &svc); err != nil {
					return err
				}
				source = func(ctx context.Context, hostname, stateDir string) (string, ipn.StateStore, error) {
					key, err := svc.Acquire(ctx, hostname, stateDir)
					return key, nil, err
				}
			}
			n, err := openNetwork(startup, cfg.TSNet, source)
			if err != nil {
				return err
			}

			n.life = life
			n.independent = cfg.ConnectionPolicy == "independent"
			n.tagged = cfg.Discover != nil || cfg.AllowTag != ""
			ctx, cancel := context.WithCancel(row)
			var workers sync.WaitGroup
			row.Effect(func(context.Context) error {
				cancel()
				workers.Wait()
				if n.close != nil {
					return n.close()
				}
				return nil
			})
			if cfg.Discover != nil {
				workers.Go(func() { n.runTagged(ctx, sessions, cfg.Discover.Tag, port, nil) })
				return nil
			}
			if cfg.Dial != "" {
				workers.Go(func() {
					n.dialLoop(ctx, ctx, sessions, host, func(attempt context.Context) (net.Conn, error) {
						return n.dial(attempt, host, port)
					})
				})
				return nil
			}
			var readiness *listenerReadiness
			if cfg.ReadinessService != "" {
				readiness = &listenerReadiness{row: ctx, api: n.api}
				row.Provide(cfg.ReadinessService, readiness)
			}
			startListener := func(listener net.Listener) {
				if readiness != nil {
					listener = readiness.observe(listener)
				}
				workers.Go(func() {
					fmt.Fprintln(os.Stderr, "link/tailscale listening", listener.Addr())
					if cfg.AllowTag != "" {
						n.runTagged(ctx, sessions, cfg.AllowTag, port, listener)
					} else {
						n.accept(ctx, sessions, listener, cfg.AllowPeer)
					}
				})
			}
			state, err := n.status(startup)
			if err != nil {
				if cfg.TSNet != nil || errors.Is(err, errKeyExpired) {
					return err
				}
				workers.Go(func() {
					ips, err := n.waitForDaemon(ctx)
					if err == nil {
						var listener net.Listener
						listener, err = n.bindListener(ctx, host, port, ips)
						if err == nil {
							startListener(listener)
							return
						}
					}
					if ctx.Err() == nil {
						fmt.Fprintln(os.Stderr, "link/tailscale:", err)
					}
				})
				return nil
			}
			listener, err := n.bindListener(ctx, host, port, state.TailscaleIPs)
			if err != nil {
				return err
			}
			startListener(listener)
			return nil
		},
	})
}

func (n *tailnet) waitForDaemon(ctx context.Context) ([]netip.Addr, error) {
	for delay := 250 * time.Millisecond; ; delay = min(2*delay, 5*time.Second) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
		state, err := n.status(ctx)
		if err == nil {
			return state.TailscaleIPs, nil
		}
		if errors.Is(err, errKeyExpired) {
			return nil, err
		}
	}
}

func (n *tailnet) bindListener(ctx context.Context, host string, port uint16, localIPs []netip.Addr) (net.Listener, error) {
	ip := localIPs[0]
	if host != "" {
		explicit, err := netip.ParseAddr(host)
		if err != nil || !slices.Contains(localIPs, explicit) {
			return nil, errors.New("listen address must belong to this Tailscale node")
		}
		ip = explicit
	}
	listener, err := n.listen(ctx, "tcp", netip.AddrPortFrom(ip, port).String())
	if err != nil {
		return nil, fmt.Errorf("tailnet-listen: %w", err)
	}
	return listener, nil
}

func (n *tailnet) dialLoop(ctx, row context.Context, sessions tcp.Sessions, host string, dial func(context.Context) (net.Conn, error)) {
	var grant string
	if n.tagged {
		grant = host
	}
	delay := 500 * time.Millisecond
	for ctx.Err() == nil {
		if err := n.life.WaitAllowed(ctx, grant); err != nil {
			return
		}
		life := n.life
		if life == nil {
			life = lifecycle.New()
		}
		a := life.Begin(ctx)
		attempt, cancel := context.WithTimeout(a, 10*time.Second)
		conn, err := dial(attempt)
		cancel()
		if err == nil {
			if verified, ok := conn.(*verifiedConn); ok {
				grant = string(verified.node.StableID)
			}
			start := time.Now()
			err = n.peerSession(a, row, sessions, conn, host)
			if time.Since(start) >= time.Minute {
				delay = 500 * time.Millisecond
			}
		}
		a.Complete(err)
		if ctx.Err() != nil {
			return
		}

		if errors.Is(err, errKeyExpired) {
			delay = 30 * time.Second
		}
		if err == nil {
			err = errors.New("connection closed")
		}
		fmt.Fprintf(os.Stderr, "link/tailscale dial %s: %v; retry in %s\n", host, err, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

var errReplaced = errors.New("replaced")

func finishListenerAttempt(a *lifecycle.Attempt, err error) {
	switch {
	case errors.Is(err, errReplaced):
		a.Finish("replaced")
	case errors.Is(err, lifecycle.ErrClosed):
		a.Finish("closed")
	default:
		a.Complete(err)
	}
}

func (n *tailnet) accept(row context.Context, sessions tcp.Sessions, listener net.Listener, allowed string) {
	ctx, cancelAll := context.WithCancel(row)
	closeListener := sync.OnceFunc(func() { listener.Close() })
	interrupt := context.AfterFunc(ctx, closeListener)
	defer interrupt()
	defer closeListener()
	var stopPrevious context.CancelCauseFunc
	var sessionsRunning sync.WaitGroup
	defer func() {
		cancelAll()
		sessionsRunning.Wait()
	}()
	for ctx.Err() == nil {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "link/tailscale accept:", err)
			}
			return
		}
		life := n.life
		if life == nil {
			life = lifecycle.New()
		}
		a := life.Begin(ctx)
		check, cancel := context.WithTimeout(a, 5*time.Second)
		node, err := n.admit(check, conn.RemoteAddr(), allowed)
		if err == nil {
			err = a.Authorize(string(node.StableID), node.KeyExpiry)
		}
		cancel()
		if err != nil {
			a.Complete(err)
			conn.Close()
			if ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "link/tailscale listen:", err)
			}
			continue
		}
		if stopPrevious != nil {
			stopPrevious(errReplaced)
			sessionsRunning.Wait()
		}
		peerCtx, stop := context.WithCancelCause(a)
		if !n.independent {
			stopPrevious = stop
		}
		sessionsRunning.Go(func() {
			defer stop(nil)
			err := n.carry(peerCtx, row, sessions, &verifiedConn{conn, node}, allowed)
			finishListenerAttempt(a, err)
			if err != nil && peerCtx.Err() == nil {
				fmt.Fprintln(os.Stderr, "link/tailscale session:", err)
			}
		})
	}
}

func (n *tailnet) peerSession(peer, row context.Context, sessions tcp.Sessions, conn net.Conn, target string) (result error) {
	a, ok := peer.(*lifecycle.Attempt)
	if !ok {
		life := n.life
		if life == nil {
			life = lifecycle.New()
		}
		a = life.Begin(peer)
	}
	defer func() { a.Complete(result) }()
	verified, ok := conn.(*verifiedConn)
	if !ok {
		conn.Close()
		return errors.New("missing verified tailnet principal")
	}
	if err := a.Authorize(string(verified.node.StableID), verified.node.KeyExpiry); err != nil {
		conn.Close()
		return err
	}
	return n.carry(a, row, sessions, conn, target)
}
func (n *tailnet) carry(peer, row context.Context, sessions tcp.Sessions, conn net.Conn, target string) error {
	// Named rows follow the same network-map invalidations as tagged discovery.
	run, stop := context.WithCancelCause(peer)
	defer stop(nil)
	if v, ok := conn.(*verifiedConn); ok && n.life != nil && !n.tagged {
		signals := make(chan struct{}, 1)
		var watchers sync.WaitGroup
		defer func() { stop(nil); watchers.Wait() }()
		watchers.Go(func() { n.watchChanges(run, signals) })
		watchers.Go(func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-run.Done():
					return
				case <-signals:
				case <-ticker.C:
				}
				check, cancel := context.WithTimeout(run, 5*time.Second)
				s, err := n.status(check)
				cancel()
				if err != nil {
					stop(err)
					return
				}
				node, _ := findPeer(s, target)
				if node == nil || node.ID != v.node.StableID || node.Expired {
					stop(lifecycle.ErrRevoked)
					return
				}
			}
		})
	}
	done, err := tcp.OpenManaged(run, row, conn, sessions)
	if err == nil {
		lifecycle.Attached(peer)
		fmt.Fprintf(os.Stderr, "link/tailscale connected %s path=%s\n", target, n.path(peer, target))
		err = <-done
	}
	if cause := context.Cause(run); cause != nil {
		return cause
	}
	return err
}
