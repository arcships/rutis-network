package mqtt

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/packets"
	"github.com/eclipse/paho.golang/paho"
)

func sample() config {
	return config{
		ClientID: "collector", Broker: "mqtt://127.0.0.1:1883",
		Subscriptions: []subscription{{"lab/+/temperature", 1}},
		PublishTopics: []string{"lab/sample"}, Queue: 1,
	}
}

func TestConfiguration(t *testing.T) {
	for _, invalid := range []func(*config){
		func(c *config) { c.Broker = "mqtt://user:secret@localhost:1883" },
		func(c *config) { c.Broker = "http://localhost:1883" },
		func(c *config) { c.Broker = "mqtt://localhost" },
		func(c *config) { c.ClientID = "" },
		func(c *config) { c.Queue = 257 },
		func(c *config) { c.Username = "user"; c.PasswordFile = filepath.Join(t.TempDir(), "missing") },
		func(c *config) { c.CA = "file" },
		func(c *config) { c.Subscriptions[0].QoS = 2 },
		func(c *config) { c.Subscriptions = append(c.Subscriptions, c.Subscriptions[0]) },
		func(c *config) { c.PublishTopics = []string{"lab/+"} },
		func(c *config) { c.Subscriptions = nil; c.PublishTopics = nil },
	} {
		c := sample()
		invalid(&c)
		if _, err := c.prepare(); err == nil {
			t.Fatal("accepted invalid configuration")
		}
	}
	for _, f := range []string{"", "a#", "a/#/x", "ab+", "$share/group/topic", "a\x00b"} {
		if validFilter(f) {
			t.Fatal("accepted", f)
		}
	}
}

func TestFilters(t *testing.T) {
	for _, tc := range []struct {
		filter, topic string
		want          bool
	}{
		{"lab/+/temperature", "lab//temperature", true},
		{"lab/+", "lab", false}, {"lab/#", "lab", true},
		{"lab/+", "lab/device/extra", false}, {"lab/#", "lab/device/extra", true},
		{"#", "$SYS/state", false}, {"+/x", "$SYS/x", false}, {"$SYS/+", "$SYS/x", true},
		{"lab/x", "lab/x/", false}, {"lab/x", "lab/x", true},
	} {
		c := config{Subscriptions: []subscription{{tc.filter, 1}}}
		if !validFilter(tc.filter) || c.accepts(tc.topic) != tc.want {
			t.Fatal(tc)
		}
	}
}

func TestQueueAndOffline(t *testing.T) {
	row, stop := context.WithCancel(t.Context())
	defer stop()
	s, err := newService(row, sample())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []publication{
		{Topic: "lab/sample"}, {Topic: "other"}, {Topic: "lab/sample", QoS: 2}, {Topic: "lab/sample", ResponseTopic: "#"},
	} {
		if _, err = s.Publish(row, p); err == nil {
			t.Fatal("unexpected publish")
		}
	}
	c, d := net.Pipe()
	defer c.Close()
	defer d.Close()
	s.deliver(c, &paho.Publish{Topic: "old/topic"})
	p := &paho.Publish{Topic: "lab/1/temperature", Payload: []byte{0, 255}}
	s.deliver(c, p)
	s.deliver(c, p)
	p.QoS = 1
	s.deliver(c, p)
	if st := s.Status(); st.QueueFull != 2 || st.Filtered != 1 || st.Queued != 1 {
		t.Fatal(st)
	}
	d.SetReadDeadline(time.Now().Add(time.Second))
	if _, err = d.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("QoS 1 did not close the full connection", err)
	}
	m, err := s.Receive(row)
	if err != nil || m.QoS != 0 || !bytes.Equal(m.Payload, p.Payload) {
		t.Fatal(m, err)
	}
	stop()
	if _, err = s.Receive(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCancelDuringConnect(t *testing.T) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c := sample()
	c.Broker = "mqtt://" + l.Addr().String()
	row, stop := context.WithCancel(t.Context())
	defer stop()
	s, err := newService(row, c)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.run(row) }()
	l.SetDeadline(time.Now().Add(4 * time.Second))
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if cp, err := packets.ReadPacket(conn); err != nil || cp.Type != packets.CONNECT {
		t.Fatal(err)
	}
	stop()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked waiting for CONNACK")
	}
}

// A local TLS transport validates the configured CA and file bytes.
func TestTLSCredentials(t *testing.T) {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	dir := t.TempDir()
	c := sample()
	c.Broker = "mqtts://" + srv.Listener.Addr().String()
	c.CA = filepath.Join(dir, "ca.pem")
	c.Username = "client"
	c.PasswordFile = filepath.Join(dir, "pass")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(c.CA, cert, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.PasswordFile, []byte{65, 0, 10}, 0600); err != nil {
		t.Fatal(err)
	}
	target, err := c.prepare()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(target.password, []byte{65, 0, 10}) {
		t.Fatal("password modified")
	}
	conn, err := tls.Dial("tcp", target.address, target.tls)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
