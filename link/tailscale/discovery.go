package tailscale

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/syncs"
	"tailscale.com/tailcfg"
	"tailscale.com/types/views"
)

type taggedPeer struct {
	addresses []netip.Addr
	cause     error
}

type tagMembership map[tailcfg.StableNodeID]taggedPeer

func taggedPeers(s *ipnstate.Status, tag string) tagMembership {
	if s == nil || s.Self == nil {
		return nil // No authoritative map. An empty valid map withdraws all peers.
	}
	peers := make(tagMembership)
	now := time.Now()
	for _, p := range s.Peer {
		if p == nil || !p.InNetworkMap || p.ID == "" || p.ID == s.Self.ID || p.Tags == nil || !views.SliceContains(*p.Tags, tag) {
			continue
		}
		switch {
		case p.Expired || p.KeyExpiry != nil && !p.KeyExpiry.IsZero() && !now.Before(*p.KeyExpiry):
			peers[p.ID] = taggedPeer{cause: lifecycle.ErrExpired}
		case len(p.TailscaleIPs) == 0:
			peers[p.ID] = taggedPeer{cause: lifecycle.ErrClosed}
		default:
			peers[p.ID] = taggedPeer{addresses: p.TailscaleIPs}
		}
	}
	return peers
}

func (m tagMembership) peer(id tailcfg.StableNodeID) taggedPeer {
	if m == nil {
		return taggedPeer{cause: lifecycle.ErrClosed}
	}
	if p, ok := m[id]; ok {
		return p
	}
	return taggedPeer{cause: lifecycle.ErrRevoked}
}

// Preserve the daemon's dial preference without restarting a live connection
// when the same IPv4 and IPv6 addresses are merely listed in a different order.
func sameAddresses(a, b []netip.Addr) bool {
	if len(a) != len(b) {
		return false
	}
	for _, ip := range a {
		if !slices.Contains(b, ip) {
			return false
		}
	}
	return true
}

// Notifications are invalidations. Coalesce bursts and always reconcile from
// the current network map, including after a watch reconnect or missed event.
func (n *tailnet) watchChanges(ctx context.Context, changes chan<- struct{}) {
	signal := func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	}
	for ctx.Err() == nil {
		w, err := n.api.WatchIPNBus(ctx, ipn.NotifyInitialState|ipn.NotifyPeerChanges|ipn.NotifyPeerPatches)
		if err == nil {
			for {
				msg, err := w.Next()
				if err != nil {
					break
				}
				if msg.State != nil || msg.SelfChange != nil || len(msg.PeersChanged)+len(msg.PeersRemoved) > 0 {
					signal()
				}
			}
			w.Close()
		}
		signal()
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

type incomingPeer struct {
	attempt *lifecycle.Attempt
	id      tailcfg.StableNodeID
	conn    net.Conn
}

func (n *tailnet) acceptTagged(ctx context.Context, listener net.Listener, tag string, incoming chan<- incomingPeer) {
	defer close(incoming)
	life := n.life
	if life == nil {
		life = lifecycle.New()
	}
	for ctx.Err() == nil {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "link/tailscale accept:", err)
			}
			return
		}
		a := life.Begin(ctx)
		check, cancel := context.WithTimeout(a, 5*time.Second)
		addr := conn.RemoteAddr()
		peer, err := n.identify(check, addr)
		if err == nil {
			err = lifecycle.Check(check)
		}
		cancel()
		if err == nil && !slices.Contains(peer.Tags, tag) {
			err = errors.New("peer-not-allowed")
		}
		if err == nil {
			err = a.Authorize(string(peer.StableID), peer.KeyExpiry)
		}
		if err != nil {
			a.Finish("peer-not-allowed")
			conn.Close()
			fmt.Fprintln(os.Stderr, "link/tailscale listen: peer-not-allowed", addr)
			continue
		}
		select {
		case incoming <- incomingPeer{a, peer.StableID, &verifiedConn{conn, peer}}:
		case <-a.Done():
			conn.Close()
			a.Complete(context.Cause(a))
		}
	}
}

func (p *incomingPeer) check(member taggedPeer) error {
	if err := p.attempt.Check(); err != nil {
		return err
	}
	if member.cause != nil {
		return member.cause
	}
	// WhoIs verified this source on accept. A refresh may have retired its
	// address while the previous session was releasing the replacement slot.
	source, err := netip.ParseAddrPort(p.conn.RemoteAddr().String())
	if err != nil || !slices.Contains(member.addresses, source.Addr().Unmap()) {
		return lifecycle.ErrClosed
	}
	return nil
}

func (p *incomingPeer) discard(cause error) {
	p.attempt.Interrupt(cause)
	p.conn.Close()
	p.attempt.Complete(cause)
}

type peerRun struct {
	addresses []netip.Addr
	cancel    context.CancelCauseFunc
	// Keep only the newest admitted connection while the previous session ends.
	pending     *incomingPeer
	stopPending func() bool
}

// While queued, the candidate owns no session. Its control handle can finish
// immediately, even while the event loop reads the map or the old Near ends.
func (r *peerRun) queue(p *incomingPeer) {
	done := make(chan struct{})
	stop := context.AfterFunc(p.attempt, func() {
		defer close(done)
		p.discard(context.Cause(p.attempt))
	})
	r.pending = p
	r.stopPending = func() bool {
		if stop() {
			return true
		}
		<-done
		return false
	}
}

// Transfer cleanup to the next owner, or join the cancellation that won.
func (r *peerRun) takePending() *incomingPeer {
	p := r.pending
	if p != nil {
		if !r.stopPending() {
			p = nil
		}
		r.pending, r.stopPending = nil, nil
	}
	return p
}

func (r *peerRun) discardPending(cause error) {
	if p := r.takePending(); p != nil {
		p.discard(cause)
	}
}

func (r *peerRun) checkPending(member taggedPeer) {
	if r.pending != nil {
		if err := r.pending.check(member); err != nil {
			r.discardPending(err)
		}
	}
}

// A single owner serializes membership changes and inbound replacement.
// Each authorized stable node gets its own retry and session lifetime.
func (n *tailnet) runTagged(row context.Context, sessions tcp.Sessions, tag string, port uint16, listener net.Listener) {
	ctx, cancel := context.WithCancel(row)
	changes := make(chan struct{}, 1)
	var background sync.WaitGroup
	background.Go(func() { n.watchChanges(ctx, changes) })
	var incoming chan incomingPeer
	if listener != nil {
		incoming = make(chan incomingPeer)
		background.Go(func() { n.acceptTagged(ctx, listener, tag, incoming) })
	}
	// Replacement and discovery share one slot per node. Independent listeners
	// track each admitted attempt separately, including its completion.
	type runKey struct {
		id      tailcfg.StableNodeID
		attempt *lifecycle.Attempt
	}
	active := make(map[runKey]*peerRun)
	finished := make(chan runKey)
	defer func() {
		cancel()
		if listener != nil {
			listener.Close()
		}
		for _, run := range active {
			run.discardPending(lifecycle.ErrClosed)
		}
		background.Wait()
	}()
	// The owner publishes immutable maps. Each retry reads the current address
	// preference without interrupting a stream on the same set of addresses.
	var members syncs.AtomicValue[tagMembership]
	start := func(key runKey, ips []netip.Addr, peer *incomingPeer) {
		id := key.id
		run := &peerRun{addresses: ips}
		var runCtx context.Context
		if peer == nil {
			runCtx, run.cancel = context.WithCancelCause(ctx)
		} else {
			runCtx, run.cancel = peer.attempt, peer.attempt.Interrupt
		}
		active[key] = run
		background.Go(func() {
			if peer == nil {
				defer run.cancel(nil)
				n.dialLoop(runCtx, row, sessions, string(id), func(attempt context.Context) (net.Conn, error) {
					member := members.Load().peer(id)
					if member.cause != nil {
						return nil, member.cause
					}
					return n.dialPeer(attempt, id, member.addresses, port, tag)
				})
			} else {
				err := n.carry(runCtx, row, sessions, peer.conn, string(id))
				if err != nil && runCtx.Err() == nil {
					fmt.Fprintln(os.Stderr, "link/tailscale session:", err)
				}
				peer.attempt.Complete(err)
			}
			select {
			case finished <- key:
			case <-ctx.Done():
			}
		})
	}
	refresh := func() {
		check, end := context.WithTimeout(ctx, 5*time.Second)
		s, err := n.status(check)
		end()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "link/tailscale discovery:", err)
		}
		next := taggedPeers(s, tag)
		for key, run := range active {
			member := next.peer(key.id)
			if member.cause != nil {
				run.cancel(member.cause)
			} else if !sameAddresses(member.addresses, run.addresses) {
				run.cancel(lifecycle.ErrClosed)
			}
			run.checkPending(member)
		}
		members.Store(next)
		if listener != nil {
			return
		}
		for id, member := range next {
			key := runKey{id: id}
			if _, ok := active[key]; ok || member.cause != nil {
				continue
			}
			start(key, member.addresses, nil)
		}
	}
	refresh() // Establish initial membership before processing queued accepts.
	// Also reconcile expiry and support system daemons without peer-change notifications.
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
			refresh()
		case <-ticker.C:
			refresh()
		case key := <-finished:
			run := active[key]
			delete(active, key)
			member := members.Load().peer(key.id)
			run.checkPending(member)
			pending := run.takePending()
			if member.cause == nil && (listener == nil || pending != nil) {
				start(key, member.addresses, pending)
			}
		case peer, ok := <-incoming:
			if !ok {
				return
			}
			member := members.Load().peer(peer.id)
			if err := peer.check(member); err != nil {
				peer.discard(err)
				continue
			}
			key := runKey{id: peer.id}
			if n.independent {
				key.attempt = peer.attempt
			}
			if previous := active[key]; previous != nil {
				previous.cancel(lifecycle.ErrReplaced)
				previous.discardPending(lifecycle.ErrReplaced)
				previous.queue(&peer)
				continue
			}
			start(key, member.addresses, &peer)
		}
	}
}
