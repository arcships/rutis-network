package libp2p

import (
	"context"
	"errors"
	"fmt"
	"github.com/arcships/rutis-network/link/lifecycle"
	"io"
	"os"
	"reflect"
	"sync"
	"time"

	"github.com/arcships/rutis/go/rutis"
	p2p "github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/protocol"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	ma "github.com/multiformats/go-multiaddr"
)

const protocolID = "/rutis/link/1"
const confirmedProtocol = "/rutis/link/2"
const admissionReady byte = 1

func (c *control) protocol() protocol.ID {
	if c.opts.confirm {
		return confirmedProtocol
	}
	return protocolID
}

// The v2 listener sends one byte after verifying the peer and reserving the
// slot. The next byte in either direction belongs to the ordinary frame stream.
func confirmStream(s network.Stream, listen bool) error {
	if err := s.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	var ack [1]byte
	if listen {
		ack[0] = admissionReady
		n, err := s.Write(ack[:])
		if err != nil {
			return err
		}
		if n != 1 {
			return io.ErrShortWrite
		}
	} else {
		if _, err := io.ReadFull(s, ack[:]); err != nil {
			return err
		}
		if ack[0] != admissionReady {
			return errors.New("invalid admission acknowledgement")
		}
	}
	return s.SetDeadline(time.Time{})
}

var Plugin = rutis.Define(rutis.Plugin[config]{
	Name:   "link-libp2p",
	Inject: []string{"rutis/sessions"},
	Schema: rowSchema(),
	Apply: func(row *rutis.Ctx, cfg config) error {
		if cfg.CredentialService != "" {
			if !lifecycle.Isolated(row, cfg.CredentialService) {
				return errors.New("credentialService requires isolate")
			}
			var s struct {
				Identity func(context.Context) ([]byte, error)
			}
			if err := row.Use(cfg.CredentialService, &s); err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(row, 10*time.Second)
			key, err := s.Identity(ctx)
			cancel()
			if err != nil {
				return errors.New("identity unavailable")
			}
			cfg.localKey = key
		}
		opts, err := cfg.parse()
		if err != nil {
			return err
		}
		if cfg.ControlService != "" && !isolatedService(row, cfg.ControlService) {
			return fmt.Errorf("controlService %q requires a matching row isolate", cfg.ControlService)
		}
		life, err := lifecycle.Bind(row, cfg.LifecycleService)
		if err != nil {
			return err
		}
		c := &control{row: row, opts: opts, life: life}
		if err := row.Use("rutis/sessions", &c.service); err != nil {
			return err
		}
		row.Effect(func(context.Context) error { return c.Stop() })
		if err := c.Start(); err != nil {
			return err
		}
		if cfg.ControlService != "" {
			row.Provide(cfg.ControlService, c)
		}
		return nil
	},
})

// rutis v0.23 has no public accessor for the effective rows.load isolation map.
// It validates these labels before Apply and never mutates them. Refuse to
// publish controls if a future SDK changes this layout.
func isolatedService(ctx *rutis.Ctx, name string) bool {
	row := reflect.ValueOf(ctx).Elem().FieldByName("row")
	if row.Kind() != reflect.Pointer || row.IsNil() || row.Elem().Kind() != reflect.Struct {
		return false
	}
	labels := row.Elem().FieldByName("isolate")
	if !labels.IsValid() || labels.Type() != reflect.TypeFor[map[string]string]() {
		return false
	}
	label := labels.MapIndex(reflect.ValueOf(name))
	return label.IsValid() && label.String() != ""
}

type snapshot struct {
	Phase       string   `json:"phase"`
	LocalPeer   string   `json:"localPeer,omitempty"`
	ListenAddrs []string `json:"listenAddrs,omitempty"`
	RelayReady  bool     `json:"relayReady"`
	Peer        string   `json:"peer,omitempty"`
	Path        string   `json:"path,omitempty"`
	LastError   string   `json:"lastError,omitempty"`
}

type control struct {
	life         *lifecycle.Row
	row          context.Context
	opts         settings
	service      sessions
	commands     sync.Mutex
	cancel       context.CancelFunc
	done         chan struct{}
	mu           sync.Mutex
	state        snapshot
	host         host.Host
	relayExpires time.Time
}

func (c *control) Status() snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.state
	if c.host != nil {
		for _, addr := range c.host.Addrs() {
			s.ListenAddrs = append(s.ListenAddrs, addr.String())
		}
		if relay := c.opts.relay; relay != nil && time.Now().Before(c.relayExpires) &&
			c.host.Network().Connectedness(relay.ID) == network.Connected {
			s.RelayReady = true
			s.ListenAddrs = append(s.ListenAddrs, c.opts.circuitAddr)
		}
	}
	return s
}

func (c *control) Start() error {
	c.commands.Lock()
	defer c.commands.Unlock()
	if err := c.row.Err(); err != nil {
		return err
	}
	if c.done != nil {
		select {
		case <-c.done:
		default:
			return nil
		}
	}
	c.mu.Lock()
	c.state = snapshot{Phase: "starting"}
	c.mu.Unlock()
	h, err := c.newHost()
	if err != nil {
		c.mu.Lock()
		c.state = snapshot{Phase: "failed", LastError: err.Error()}
		c.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(c.row)
	c.cancel = cancel
	done := make(chan struct{})
	c.done = done
	c.mu.Lock()
	c.host = h
	c.state.LocalPeer = h.ID().String()
	c.mu.Unlock()
	go func() {
		defer cancel()
		// Closing the host interrupts a reservation or stream waiting for I/O.
		closeHost := sync.OnceFunc(func() { h.Close() })
		interrupt := context.AfterFunc(ctx, closeHost)
		err := c.run(ctx, h)
		interrupt()
		closeHost()
		c.mu.Lock()
		defer c.mu.Unlock()
		defer close(done)
		c.host = nil
		c.relayExpires = time.Time{}
		c.state = snapshot{Phase: "disconnected"}
		if err != nil && ctx.Err() == nil {
			c.state.Phase = "failed"
			c.state.LastError = err.Error()
			fmt.Fprintln(os.Stderr, "link/libp2p:", err)
		}
	}()
	return nil
}

func (c *control) Stop() error {
	c.commands.Lock()
	defer c.commands.Unlock()
	if c.done != nil {
		c.cancel()
		<-c.done
		c.done = nil
	}
	c.mu.Lock()
	c.state = snapshot{Phase: "stopped"}
	c.mu.Unlock()
	return nil
}

func (c *control) newHost() (host.Host, error) {
	opts := []p2p.Option{p2p.Identity(c.opts.key), p2p.NoTransports, p2p.Transport(quic.NewTransport), p2p.NoListenAddrs}
	if c.opts.listen != nil {
		opts = append(opts, p2p.ListenAddrs(c.opts.listen))
	}
	if c.opts.relay != nil || c.opts.circuit {
		opts = append(opts, p2p.EnableRelay())
	} else {
		opts = append(opts, p2p.DisableRelay())
	}
	return p2p.New(opts...)
}

func (c *control) run(ctx context.Context, h host.Host) error {
	if c.opts.listen != nil {
		return c.listen(ctx, h)
	}
	if !c.opts.reconnect {
		return c.dialOnce(ctx, h)
	}
	delay := 500 * time.Millisecond
	for {
		if err := c.life.WaitAllowed(ctx, c.opts.dial.ID.String()); err != nil {
			return err
		}
		err := c.dialOnce(ctx, h)
		if ctx.Err() != nil {
			return err
		}
		c.mu.Lock()
		if c.state.Phase == "connected" {
			delay = 500 * time.Millisecond
		}
		c.state.Phase, c.state.Path, c.state.Peer, c.state.LastError = "retrying", "", "", ""
		if err != nil {
			c.state.LastError = err.Error()
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(2*delay, 30*time.Second)
	}
}

func (c *control) dialOnce(ctx context.Context, h host.Host) error {
	c.mu.Lock()
	c.state.Phase = "dialing"
	c.mu.Unlock()
	dialing, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if c.opts.circuit {
		dialing = network.WithAllowLimitedConn(dialing, "configured circuit address")
	}
	if err := h.Connect(dialing, *c.opts.dial); err != nil {
		return err
	}
	stream, err := h.NewStream(dialing, c.opts.dial.ID, c.protocol())
	if err != nil {
		return err
	}
	cancel()

	if err := ctx.Err(); err != nil {
		stream.Reset()
		return err
	}
	return c.attach(ctx, stream)
}

func (c *control) attach(ctx context.Context, stream network.Stream) (result error) {
	a, err := lifecycle.Start(ctx, c.life, stream.Conn().RemotePeer().String())
	if err != nil {
		stream.Reset()
		return err
	}
	defer func() { a.Complete(result) }()
	stop := context.AfterFunc(a, func() { stream.Reset() })
	defer stop()
	if c.opts.confirm {
		if err = confirmStream(stream, c.opts.listen != nil); err != nil {
			stream.Reset()
			return err
		}
	}
	if err = a.Check(); err != nil {
		stream.Reset()
		return err
	}
	ctx = a
	return bridge(ctx, c.row, stream, c.service, func() {
		lifecycle.Attached(ctx)
		path := "direct"
		if _, err := stream.Conn().RemoteMultiaddr().ValueForProtocol(ma.P_CIRCUIT); err == nil {
			path = "relay"
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.state.Phase = "connected"
		c.state.Peer = stream.Conn().RemotePeer().String()
		c.state.Path = path
		c.state.LastError = ""
	})
}

func (c *control) listen(ctx context.Context, h host.Host) error {
	// The token covers admission, session open and cleanup. A racing second
	// stream cannot replace the active one, including during shutdown.
	slot := make(chan struct{}, 1)
	slot <- struct{}{}
	c.mu.Lock()
	h.SetStreamHandler(c.protocol(), func(s network.Stream) {
		if s.Conn().RemotePeer() != c.opts.allowed {
			attempt := c.life.Begin(ctx)
			_ = s.ResetWithError(network.StreamGated)
			attempt.Finish("admission-denied")
			return
		}
		select {
		case <-slot:
			defer func() { slot <- struct{}{} }()
		default:
			attempt := c.life.Begin(ctx)
			_ = s.ResetWithError(network.StreamResourceLimitExceeded)
			attempt.Finish("busy")
			return
		}
		if ctx.Err() != nil {
			_ = s.Reset()
			return
		}

		err := c.attach(ctx, s)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.state.Phase, c.state.Peer, c.state.Path = "listening", "", ""
		if err != nil && !errors.Is(err, context.Canceled) {
			c.state.LastError = err.Error()
			fmt.Fprintln(os.Stderr, "link/libp2p:", err)
		}
	})
	c.state.Phase = "listening"
	c.mu.Unlock()
	if c.opts.relay != nil {
		c.maintainRelay(ctx, h)
	} else {
		<-ctx.Done()
	}
	h.RemoveStreamHandler(c.protocol())
	<-slot
	return ctx.Err()
}
