package tailscale

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
)

type readinessSnapshot struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

type listenerReadiness struct {
	row   context.Context
	api   *local.Client
	bound atomic.Pointer[netip.Addr]
}

// Status samples the node owning the bound socket. This read has no effect
// on connection admission, authorization, or the lifetime of any stream.
func (r *listenerReadiness) Status(ctx context.Context) readinessSnapshot {
	inactive := readinessSnapshot{State: "unavailable", Reason: "listener-not-bound"}
	if r.row.Err() != nil || r.bound.Load() == nil {
		return inactive
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s, err := r.api.StatusWithoutPeers(check)
	ip := r.bound.Load()
	if r.row.Err() != nil || ip == nil {
		return inactive
	}
	if err != nil || s == nil {
		return readinessSnapshot{State: "unknown", Reason: "status-unavailable"}
	}
	if err := localNodeError(s); err != nil {
		reason := "tailnet-not-ready"
		if errors.Is(err, errKeyExpired) {
			reason = "node-key-expired"
		} else if s.BackendState == ipn.NeedsLogin.String() {
			reason = "needs-login"
		}
		return readinessSnapshot{State: "unavailable", Reason: reason}
	}
	if !slices.Contains(s.TailscaleIPs, *ip) {
		return readinessSnapshot{State: "unavailable", Reason: "address-unavailable"}
	}
	return readinessSnapshot{State: "ready"}
}

type observedListener struct {
	net.Listener
	readiness *listenerReadiness
}

func (r *listenerReadiness) observe(l net.Listener) net.Listener {
	// Both system TCP and tsnet listeners bind a numeric tailnet IP.
	if addr, err := netip.ParseAddrPort(l.Addr().String()); err == nil {
		ip := addr.Addr()
		r.bound.Store(&ip)
	}
	return &observedListener{l, r}
}

func (l *observedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		l.readiness.bound.Store(nil)
	}
	return conn, err
}

func (l *observedListener) Close() error {
	l.readiness.bound.Store(nil)
	return l.Listener.Close()
}
