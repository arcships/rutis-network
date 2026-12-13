package udp

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

type datagram struct {
	From       string `json:"from"`
	ReceivedAt string `json:"receivedAt"`
	Payload    []byte `json:"payload"`
}
type status struct {
	Local       string   `json:"local"`
	Groups      []string `json:"groups"`
	Queued      int      `json:"queued"`
	Oversized   uint64   `json:"oversized"`
	QueueFull   uint64   `json:"queueFull"`
	Filtered    uint64   `json:"filtered"`
	RateLimited uint64   `json:"rateLimited"`
	Closed      bool     `json:"closed"`
}

type endpoint struct {
	cfg      config
	iface    *net.Interface
	wildcard bool
	conn     *ipv4.PacketConn
	inbox    chan datagram
	done     chan struct{}
	mu       sync.Mutex
	groups   map[string]bool
	state    status
	next     time.Time
}

func (s *endpoint) Status() status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	st.Groups = slices.Sorted(maps.Keys(s.groups))
	st.Queued = len(s.inbox)
	return st
}

func (s *endpoint) Join(group string) error  { return s.membership(group, true) }
func (s *endpoint) Leave(group string) error { return s.membership(group, false) }

func (s *endpoint) membership(group string, join bool) error {
	ip, err := netip.ParseAddr(group)
	if err != nil || !ip.Is4() || !ip.IsMulticast() || !s.wildcard {
		return errors.New("IPv4 multicast requires a group, interface and 0.0.0.0 bind")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Closed {
		return net.ErrClosed
	}
	if s.groups[group] == join {
		return nil
	}
	target := &net.UDPAddr{IP: ip.AsSlice()}
	if join {
		if err = s.conn.JoinGroup(s.iface, target); err == nil {
			s.groups[group] = true
		}
	} else {
		if err = s.conn.LeaveGroup(s.iface, target); err == nil {
			delete(s.groups, group)
		}
	}
	return err
}

// Send reports the number of bytes submitted to the local socket.
func (s *endpoint) Send(to string, payload []byte) (int, error) {
	addr, err := netip.ParseAddrPort(to)
	if err != nil || !addr.Addr().Is4() || addr.Addr().IsUnspecified() || addr.Port() == 0 {
		return 0, errors.New("expected an IPv4 destination and nonzero port")
	}
	if addr.Addr().IsMulticast() && !s.wildcard {
		return 0, errors.New("multicast requires interface and 0.0.0.0 bind")
	}
	if len(payload) > s.cfg.MaxBytes {
		return 0, errors.New("datagram-too-large")
	}
	s.mu.Lock()
	if s.state.Closed {
		s.mu.Unlock()
		return 0, net.ErrClosed
	}
	now := time.Now()
	if now.Before(s.next) {
		s.state.RateLimited++
		s.mu.Unlock()
		return 0, errors.New("rate-limited")
	}
	s.next = now.Add(time.Second / time.Duration(s.cfg.SendPerSecond))
	s.mu.Unlock()
	return s.conn.WriteTo(payload, nil, net.UDPAddrFromAddrPort(addr))
}

func (s *endpoint) Receive(ctx context.Context) (datagram, error) {
	select {
	case <-ctx.Done():
		return datagram{}, ctx.Err()
	case <-s.done:
		return datagram{}, net.ErrClosed
	case msg := <-s.inbox:
		return msg, nil
	}
}

func (s *endpoint) read(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() { s.conn.Close() })
	defer func() {
		stop()
		s.conn.Close() // also drops every membership of this socket
		s.mu.Lock()
		s.state.Closed = true
		clear(s.groups)
		close(s.done)
		s.mu.Unlock()
	}()
	// One sentinel byte distinguishes an exact fit from a truncated packet.
	buf := make([]byte, s.cfg.MaxBytes+1)
	for {
		n, cm, src, err := s.conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		s.enqueue(cm, src, buf[:n])
	}
}

func (s *endpoint) enqueue(cm *ipv4.ControlMessage, src net.Addr, data []byte) {
	at := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.iface != nil && (cm == nil || cm.IfIndex != s.iface.Index || cm.Dst.IsMulticast() && !s.groups[cm.Dst.String()]) {
		s.state.Filtered++
		return
	}
	if len(data) > s.cfg.MaxBytes {
		s.state.Oversized++
		return
	}
	// Only this goroutine produces. Never block the reader behind a consumer.
	if len(s.inbox) == cap(s.inbox) {
		s.state.QueueFull++
		return
	}
	s.inbox <- datagram{From: src.String(), ReceivedAt: at.Format(time.RFC3339Nano), Payload: bytes.Clone(data)}
}
