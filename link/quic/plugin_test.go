package quiclink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
)

func TestConfiguration(t *testing.T) {
	dial := config{Address: "[::1]:443", CredentialService: "keys"}
	if err := dial.validate(true); err != nil || dial.ServerName != "::1" {
		t.Fatalf("IPv6 server name %q: %v", dial.ServerName, err)
	}
	listen := config{Address: "127.0.0.1:0", Cert: "c", Key: "k", CA: "a"}
	if err := listen.validate(false); err != nil {
		t.Fatal(err)
	}
	if err := listen.validate(true); err == nil {
		t.Fatal("accepted a zero dial port")
	}
	if err := dial.validate(false); err == nil {
		t.Fatal("accepted serverName on listener")
	}
	for _, cfg := range []config{
		{Address: ":443", CredentialService: "keys"},
		{Address: "example.org:65536", CredentialService: "keys"},
		{Address: "example.org:443", CredentialService: "keys", CA: "roots"},
		{Address: "example.org:443", CredentialService: "keys", LifecycleService: "keys"},
		{Address: "example.org:443", Cert: "c", Key: "k"},
	} {
		if err := cfg.validate(true); err == nil {
			t.Errorf("accepted invalid config %+v", cfg)
		}
	}
}

func TestCredentialErrorDoesNotExposeProviderData(t *testing.T) {
	source := credentials{Acquire: func(context.Context, string) (material, error) {
		return material{}, errors.New("private provider detail")
	}}
	if _, err := source.identity(t.Context(), "dial"); err != errCredentials {
		t.Fatalf("provider error escaped: %v", err)
	}
}

// Revoke the verified key while the bridge is reading. Only the bridge can
// send the terminal End, and the same key must fail before the next open.
func TestVerifiedGrantEndsSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	life := lifecycle.New()
	leaf := &x509.Certificate{RawSubjectPublicKeyInfo: []byte("key")}
	state := tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
	a := life.Begin(ctx)
	if err := authorize(a, state); !errors.Is(err, errCredentials) {
		t.Fatal("trusted a certificate without a verified chain")
	}
	state.VerifiedChains = [][]*x509.Certificate{{leaf}}
	if err := authorize(a, state); err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	ended := 0
	link := adapter{row: ctx, life: life, sessions: tcp.Sessions{
		Open: func(context.Context, tcp.Far) (tcp.Near, error) {
			close(opened)
			return tcp.Near{End: func(context.Context, tcp.CloseReason) error {
				ended++
				return nil
			}}, nil
		},
	}}
	local, peer := net.Pipe()
	defer peer.Close()
	done := make(chan error, 1)
	go func() { done <- link.attach(a, local) }()
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	control := life.Control()
	batch, err := control.WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil || len(batch.Active) != 1 {
		t.Fatalf("active: %+v (%v)", batch, err)
	}
	grant := batch.Active[0].Grant
	if _, err := control.Revoke(ctx, batch.Cursor.Instance, grant, batch.Revision); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, lifecycle.ErrRevoked) || ended != 1 {
		t.Fatalf("terminal error %v, End calls %d", err, ended)
	}
	retry := life.Begin(ctx)
	defer retry.Finish("denied")
	if err := authorize(retry, state); !errors.Is(err, lifecycle.ErrRevoked) {
		t.Fatalf("revoked key accepted: %v", err)
	}
}
