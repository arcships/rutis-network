package linkssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"golang.org/x/crypto/ssh"
)

func TestHostKeyRejectionEndsAttemptBeforeOpen(t *testing.T) {
	signer := func() ssh.Signer {
		_, k, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	server := &ssh.ServerConfig{NoClientAuth: true}
	server.AddHostKey(signer())
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		raw, err := ln.Accept()
		if err == nil {
			defer raw.Close()
			raw.SetDeadline(time.Now().Add(3 * time.Second))
			ssh.NewServerConn(raw, server)
		}
	}()
	id := signer()
	p := profile{
		User: "fixture", Inner: &tcp.StreamPolicy{Security: &tcp.SecurityPolicy{Mode: "plain"}},
		HostKeySHA256: ssh.FingerprintSHA256(id.PublicKey()),
		signer:        func(context.Context) (ssh.Signer, error) { return id, nil },
	}
	r := lifecycle.New()
	mark := initialEvents(t, r)
	var opens atomic.Int32
	c := &control{
		row: t.Context(), role: dialRole, life: r, changed: make(chan struct{}), profiles: map[string]profile{"office": p},
		sessions: tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
			opens.Add(1)
			return tcp.Near{}, context.Canceled
		}},
	}
	_, err = c.open(t.Context(), endpoint{SSHAddress: ln.Addr().String(), Profile: "office"})
	<-done
	e := waitForEnd(t, r, mark)
	if !errors.Is(err, errHostKey) || opens.Load() != 0 {
		t.Fatal(err, opens.Load())
	}

	if e.Reason != "ssh-host-key-rejected" {
		t.Fatalf("ended reason = %q, want ssh-host-key-rejected", e.Reason)
	}
}

func initialEvents(t *testing.T, r *lifecycle.Row) lifecycle.Batch {
	t.Helper()
	b, err := r.Control().WaitEvents(t.Context(), lifecycle.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func waitForEnd(t *testing.T, r *lifecycle.Row, mark lifecycle.Batch) lifecycle.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		b, err := r.Control().WaitEvents(ctx, mark.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		mark = b
		for _, e := range b.Events {
			if e.Stage == "ended" {
				return e
			}
		}
	}
}
