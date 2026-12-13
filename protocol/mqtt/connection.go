package mqtt

import (
	"context"
	"crypto/tls"
	"net"
	"time"

	"github.com/eclipse/paho.golang/packets"
	"github.com/eclipse/paho.golang/paho"
	"github.com/eclipse/paho.golang/paho/session/state"
)

// Each row owns exactly one Paho session across transport reconnects.
type session struct {
	*service
	store      *state.State
	connected  bool
	subscribed bool
}

func (s *service) run(ctx context.Context) error {
	loop := session{service: s, store: state.NewInMemory()}
	defer loop.store.Close()
	for ctx.Err() == nil {
		code := loop.connect(ctx)
		s.mu.Lock()
		s.state.Phase = "retrying"
		s.state.LastError = code
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	return nil
}

// Paho writes control packets as well as user publications.
type boundedConn struct{ net.Conn }

func (c boundedConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

func (s *session) connect(ctx context.Context) string {
	dial := &net.Dialer{Timeout: 5 * time.Second}
	raw, err := dial.DialContext(ctx, "tcp", s.target.address)
	if err != nil {
		return "dial-failed"
	}
	defer raw.Close()
	conn := raw
	if s.target.tls != nil {
		tlsConn := tls.Client(raw, s.target.tls)
		handshake, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = tlsConn.HandshakeContext(handshake)
		cancel()
		if err != nil {
			return "tls-failed"
		}
		conn = tlsConn
	}
	client := paho.NewClient(paho.ClientConfig{
		ClientID:      s.cfg.ClientID,
		Conn:          packets.NewThreadSafeConn(boundedConn{conn}),
		Session:       s.store,
		PacketTimeout: 5 * time.Second,
		OnPublishReceived: []func(paho.PublishReceived) (bool, error){
			func(event paho.PublishReceived) (bool, error) {
				s.deliver(raw, event.Packet)
				return true, nil
			},
		},
	})
	receiveMax := uint16(cap(s.inbox))
	packetMax := uint32(1<<20 + 65536)
	ack, err := client.Connect(ctx, &paho.Connect{
		ClientID: s.cfg.ClientID, CleanStart: !s.connected && !s.cfg.ResumeOnStart, KeepAlive: 20,
		Username: s.cfg.Username, UsernameFlag: s.cfg.Username != "",
		Password: s.target.password, PasswordFlag: s.cfg.PasswordFile != "",
		Properties: &paho.ConnectProperties{
			SessionExpiryInterval: &s.cfg.Expiry,
			ReceiveMaximum:        &receiveMax,
			MaximumPacketSize:     &packetMax,
		},
	})
	if err != nil {
		if ack != nil && (ack.ReasonCode == packets.ConnackBadUsernameOrPassword || ack.ReasonCode == packets.ConnackNotAuthorized) {
			return "auth-rejected"
		}
		return "connect-failed"
	}
	s.connected = true
	defer func() {
		s.mu.Lock()
		s.active = nil
		s.mu.Unlock()
		select {
		case <-client.Done():
			return
		default:
		}
		d := &paho.Disconnect{Properties: &paho.DisconnectProperties{}}
		if ctx.Err() != nil && s.cfg.ClearOnUnload {
			zero := uint32(0)
			d.Properties.SessionExpiryInterval = &zero
		}
		// A slow broker must not keep an unloading row alive.
		timer := time.AfterFunc(time.Second, func() { raw.Close() })
		defer timer.Stop()
		_ = client.Disconnect(d)
	}()
	if !ack.SessionPresent {
		s.subscribed = false
	}
	subscribe := !s.subscribed && len(s.cfg.Subscriptions) > 0
	if subscribe {
		opts := make([]paho.SubscribeOptions, 0, len(s.cfg.Subscriptions))
		for _, item := range s.cfg.Subscriptions {
			// On a row restart the broker might already know this filter.
			opts = append(opts, paho.SubscribeOptions{Topic: item.Filter, QoS: item.QoS, RetainHandling: 1})
		}
		reply, err := client.Subscribe(ctx, &paho.Subscribe{Subscriptions: opts})
		if err != nil || len(reply.Reasons) != len(opts) {
			return "subscribe-failed"
		}
		for _, reason := range reply.Reasons {
			if reason > 1 {
				return "subscribe-rejected"
			}
		}
		s.subscribed = true
	}
	s.mu.Lock()
	s.active = client
	s.state.Connections++
	s.state.LastError = ""
	s.state.Phase = "ready"
	s.state.SessionPresent = ack.SessionPresent
	if subscribe {
		s.state.SubscribeCount++
	}
	s.mu.Unlock()
	select {
	case <-client.Done():
		return "connection-closed"
	case <-ctx.Done():
		return "stopped"
	}
}
