package udp

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"
)

func TestBounds(t *testing.T) {
	for _, c := range []config{
		{Bind: "localhost:0"}, {Bind: "224.1.2.3:9"}, {Bind: "127.0.0.1:0", Queue: -1},
		{Bind: "0.0.0.0:0", Groups: []string{"239.0.0.1"}}, {Bind: "127.0.0.1:0", MaxBytes: 65508},
		{Bind: "0.0.0.0:0", Interface: "no-such-interface"}, {Bind: "127.0.0.1:0", SendPerSecond: -1},
	} {
		if s, err := open(c); err == nil {
			s.conn.Close()
			t.Fatalf("accepted %+v", c)
		}
	}
}

func TestQueueAndRate(t *testing.T) {
	s, err := open(config{Bind: "127.0.0.1:0", MaxBytes: 3, Queue: 1, SendPerSecond: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer s.conn.Close()
	to := s.Status().Local
	src := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8123}
	p := []byte{0, 1, 255}
	s.enqueue(nil, src, p)
	p[0] = 2
	s.enqueue(nil, src, p)
	s.enqueue(nil, src, append(p, 2))
	if st := s.Status(); st.Queued != 1 || st.QueueFull != 1 || st.Oversized != 1 {
		t.Fatal(st)
	}
	d, err := s.Receive(t.Context())
	if err != nil || !bytes.Equal(d.Payload, []byte{0, 1, 255}) || d.From != src.String() {
		t.Fatal(d, err)
	}
	if _, err := time.Parse(time.RFC3339Nano, d.ReceivedAt); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Send(to, append(p, 0)); err == nil {
		t.Fatal("accepted oversized payload")
	}
	if _, err = s.Send("127.0.0.1:0", p); err == nil {
		t.Fatal("accepted port zero")
	}
	if n, err := s.Send(to, p); n != 3 || err != nil {
		t.Fatal(n, err)
	}
	if _, err = s.Send(to, p); err == nil || s.Status().RateLimited != 1 {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = s.Receive(ctx); err == nil {
		t.Fatal("did not cancel")
	}
}

func TestSocket(t *testing.T) {
	s, err := open(config{Bind: "127.0.0.1:0", MaxBytes: 3})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.read(ctx) }()
	peer, err := net.Dial("udp4", s.Status().Local)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	for _, p := range [][]byte{make([]byte, 200), {1, 2, 3}, {}} {
		if _, err = peer.Write(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, size := range []int{3, 0} {
		d, err := s.Receive(ctx)
		if err != nil || len(d.Payload) != size || d.From != peer.LocalAddr().String() {
			t.Fatal(d, err)
		}
	}
	if s.Status().Oversized != 1 {
		t.Fatal(s.Status())
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = s.Receive(t.Context()); err == nil {
		t.Fatal("receive on stopped service")
	}
}
