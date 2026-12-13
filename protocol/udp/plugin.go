// Package udp exposes IPv4 datagrams as a local rutis service.
package udp

import (
	"errors"
	"net"
	"net/netip"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis/go/rutis"
	"golang.org/x/net/ipv4"
)

type config struct {
	Service       string   `json:"service"`
	Bind          string   `json:"bind"`
	Interface     string   `json:"interface,omitempty"`
	Groups        []string `json:"groups,omitempty"`
	MaxBytes      int      `json:"maxBytes,omitempty"`
	Queue         int      `json:"queue,omitempty"`
	SendPerSecond int      `json:"sendPerSecond,omitempty"`
}

var Plugin = rutis.Define(rutis.Plugin[config]{
	Name: "protocol-udp", Schema: schema(),
	Apply: func(row *rutis.Ctx, c config) error {
		if !lifecycle.Isolated(row, c.Service) {
			return errors.New("UDP service requires a local isolate")
		}
		s, err := open(c)
		if err != nil {
			return err
		}
		row.Go(s.read)
		row.Provide(c.Service, s)
		return nil
	},
})

func schema() map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	limit := func(n int) any { return map[string]any{"type": "integer", "minimum": 1, "maximum": n} }
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"service", "bind"},
		"properties": map[string]any{
			"service": text, "bind": text, "interface": text,
			"groups":   map[string]any{"type": "array", "items": text, "uniqueItems": true},
			"maxBytes": limit(65507), "queue": limit(4096), "sendPerSecond": limit(100000),
		}}
}

func open(c config) (*endpoint, error) {
	if c.MaxBytes == 0 {
		c.MaxBytes = 1472
	}
	if c.Queue == 0 {
		c.Queue = 64
	}
	if c.SendPerSecond == 0 {
		c.SendPerSecond = 100
	}
	if c.MaxBytes < 1 || c.MaxBytes > 65507 || c.Queue < 1 || c.Queue > 4096 || c.SendPerSecond < 1 || c.SendPerSecond > 100000 {
		return nil, errors.New("invalid UDP size, queue or send rate")
	}
	addr, err := netip.ParseAddrPort(c.Bind)
	if err != nil || !addr.Addr().Is4() || addr.Addr().IsMulticast() || addr.Addr() == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return nil, errors.New("bind must be an IPv4 address:port")
	}
	var iface *net.Interface
	if c.Interface != "" {
		iface, err = net.InterfaceByName(c.Interface)
		if err != nil {
			return nil, err
		}
		if !addr.Addr().IsUnspecified() {
			owned, err := iface.Addrs()
			if err != nil {
				return nil, err
			}
			found := false
			for _, ip := range owned {
				if a, ok := ip.(*net.IPNet); ok && a.IP.Equal(net.IP(addr.Addr().AsSlice())) {
					found = true
				}
			}
			if !found {
				return nil, errors.New("bind address does not belong to interface")
			}
		}
	}
	sock, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return nil, err
	}
	s := &endpoint{
		cfg: c, iface: iface, conn: ipv4.NewPacketConn(sock),
		inbox: make(chan datagram, c.Queue), done: make(chan struct{}),
		groups: make(map[string]bool),
	}
	s.state.Local = sock.LocalAddr().String()
	if iface != nil {
		// Filtering by ingress interface also covers a wildcard multicast bind.
		err = s.conn.SetControlMessage(ipv4.FlagInterface|ipv4.FlagDst, true)
		if err == nil && addr.Addr().IsUnspecified() {
			err = s.conn.SetMulticastInterface(iface)
		}
		if err != nil {
			sock.Close()
			return nil, err
		}
		s.wildcard = addr.Addr().IsUnspecified()
	}
	for _, group := range c.Groups {
		if err := s.Join(group); err != nil {
			sock.Close()
			return nil, err
		}
	}
	return s, nil
}
