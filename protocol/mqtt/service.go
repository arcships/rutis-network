package mqtt

import (
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/eclipse/paho.golang/paho"
)

// Publication and message keep transport acknowledgments separate from
// device replies. Correlation data and the payload are opaque binary values.
type publication struct {
	Topic           string `json:"topic"`
	QoS             byte   `json:"qos"`
	Retain          bool   `json:"retain"`
	Payload         []byte `json:"payload"`
	ResponseTopic   string `json:"responseTopic,omitempty"`
	CorrelationData []byte `json:"correlationData,omitempty"`
}

type message struct {
	Topic           string `json:"topic"`
	QoS             byte   `json:"qos"`
	Retained        bool   `json:"retained"`
	Duplicate       bool   `json:"duplicate"`
	PacketID        uint16 `json:"packetID"`
	ReceivedAt      string `json:"receivedAt"`
	Payload         []byte `json:"payload"`
	ResponseTopic   string `json:"responseTopic,omitempty"`
	CorrelationData []byte `json:"correlationData,omitempty"`
}

type receipt struct {
	BrokerAck  bool `json:"brokerAck"`
	ReasonCode byte `json:"reasonCode"`
}

type status struct {
	Phase          string `json:"phase"`
	LastError      string `json:"lastError"`
	Connections    uint64 `json:"connections"`
	SessionPresent bool   `json:"sessionPresent"`
	SubscribeCount uint64 `json:"subscribeCount"`
	Queued         int    `json:"queued"`
	QueueFull      uint64 `json:"queueFull"`
	Filtered       uint64 `json:"filtered"`
}

type service struct {
	row    context.Context
	cfg    config
	target target
	inbox  chan message
	mu     sync.Mutex
	state  status
	active *paho.Client
}

func newService(row context.Context, c config) (*service, error) {
	if c.Queue == 0 {
		c.Queue = 32
	}
	t, err := c.prepare()
	if err != nil {
		return nil, err
	}
	return &service{
		row: row, cfg: c, target: t,
		inbox: make(chan message, c.Queue),
		state: status{Phase: "connecting"},
	}, nil
}

func (s *service) Status() status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.state
	st.Queued = len(s.inbox)
	return st
}

func (s *service) Receive(ctx context.Context) (message, error) {
	if len(s.cfg.Subscriptions) == 0 {
		return message{}, errors.New("no-subscriptions")
	}
	select {
	case <-ctx.Done():
		return message{}, ctx.Err()
	case <-s.row.Done():
		return message{}, s.row.Err()
	case msg := <-s.inbox:
		return msg, nil
	}
}

func (s *service) Publish(ctx context.Context, p publication) (receipt, error) {
	if p.QoS > 1 || !slices.Contains(s.cfg.PublishTopics, p.Topic) || len(p.Payload) > 1<<20 ||
		(p.ResponseTopic != "" && !validTopic(p.ResponseTopic)) || len(p.CorrelationData) > 65535 {
		return receipt{}, errors.New("invalid or disallowed publication")
	}
	s.mu.Lock()
	client := s.active
	s.mu.Unlock()
	if client == nil || s.row.Err() != nil {
		return receipt{}, errors.New("mqtt-offline")
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	stop := context.AfterFunc(s.row, cancel)
	defer stop()
	result, err := client.Publish(ctx, &paho.Publish{
		Topic: p.Topic, Payload: p.Payload, QoS: p.QoS, Retain: p.Retain,
		Properties: &paho.PublishProperties{ResponseTopic: p.ResponseTopic, CorrelationData: p.CorrelationData},
	})
	if err != nil {
		return receipt{}, errors.New("mqtt-publish-failed")
	}
	return receipt{BrokerAck: p.QoS == 1, ReasonCode: result.ReasonCode}, nil
}

func (s *service) deliver(conn net.Conn, p *paho.Publish) {
	if p.QoS > 1 || !s.cfg.accepts(p.Topic) {
		s.mu.Lock()
		s.state.Filtered++
		s.mu.Unlock()
		return
	}
	m := message{Topic: p.Topic, QoS: p.QoS, Retained: p.Retain, Duplicate: p.Duplicate(), PacketID: p.PacketID,
		ReceivedAt: time.Now().UTC().Format(time.RFC3339Nano), Payload: p.Payload}
	if p.Properties != nil {
		m.ResponseTopic = p.Properties.ResponseTopic
		m.CorrelationData = p.Properties.CorrelationData
	}
	select {
	case s.inbox <- m:
	default:
		s.mu.Lock()
		s.state.QueueFull++
		s.mu.Unlock()
		// Paho sends PUBACK after the callback returns. Withhold it on
		// overflow so a persistent broker session can retry the publication.
		if p.QoS == 1 {
			conn.Close()
		}
	}
}
