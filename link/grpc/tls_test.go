package grpclink

import (
	"context"
	"errors"
	"google.golang.org/grpc/metadata"
	"os"
	"testing"
	"time"
)

func TestProvidedTLSRequiresFreshRoleCredentials(t *testing.T) {
	server, device, _ := testIdentities(t)
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	m := tlsMaterial{CA: read(server.CAFile)}
	c := Client{config: ClientConfig{Address: "directory.test:443"}, tlsProvider: &tlsProvider{Material: func(_ context.Context, role, address string) (tlsMaterial, error) {
		if role != "dial" || address != "regional.test:443" {
			t.Fatalf("wrong scope: %s %s", role, address)
		}
		return m, nil
	}}}
	connect := func(ok bool) {
		t.Helper()
		cc, err := c.dialTLS(t.Context(), "regional.test:443", "regional.test")
		if cc != nil {
			cc.Close()
		}
		if (err == nil) != ok {
			t.Fatalf("TLS material accepted=%t want=%t: %v", err == nil, ok, err)
		}
	}
	connect(false)
	m.Cert, m.Key = read(device.CertFile), read(device.KeyFile)
	connect(true)
	c.acquire = func(context.Context, string) (string, error) { return "token", nil }
	connect(false)
	m.Cert, m.Key = nil, nil
	connect(true)
	m.CA = []byte("invalid")
	connect(false)
	c.tlsProvider.Material = func(context.Context, string, string) (tlsMaterial, error) {
		return tlsMaterial{}, errors.New("private provider detail")
	}
	if _, err := c.newConn(t.Context()); err == nil || err.Error() != "TLS credentials unavailable" {
		t.Fatal(err)
	}
}

func TestStopCancelsPendingTLSProvider(t *testing.T) {
	called := make(chan struct{})
	c := Client{row: t.Context(), config: ClientConfig{Address: "127.0.0.1:1"},
		tlsProvider: &tlsProvider{Material: func(ctx context.Context, _, _ string) (tlsMaterial, error) {
			close(called)
			<-ctx.Done()
			return tlsMaterial{}, ctx.Err()
		}}}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("provider never called")
	}
	done := make(chan struct{})
	go func() { c.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not cancel provider")
	}
}

func TestDirectoryRefreshScopesHostBearer(t *testing.T) {
	c := Client{config: ClientConfig{Address: "directory.test:443", Cloud: &CloudConfig{Pair: "p"}}}
	calls := 0
	c.acquire = func(_ context.Context, a string) (string, error) {
		if a != c.config.Address {
			t.Fatal(a)
		}
		calls++
		if calls == 1 {
			return "first", nil
		}
		return "second", nil
	}
	for _, want := range []string{"Bearer first", "Bearer second"} {
		ctx, err := c.directoryContext(metadata.AppendToOutgoingContext(t.Context(), "authorization", "unrelated"))
		if err != nil {
			t.Fatal(err)
		}
		md, _ := metadata.FromOutgoingContext(ctx)
		if got := md.Get("authorization"); len(got) != 1 || got[0] != want {
			t.Fatal(got)
		}
	}
}
