package grpclink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis/go/rutis"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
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
		parent := metadata.AppendToOutgoingContext(t.Context(), "authorization", "unrelated")
		token, err := c.directoryBearer(parent)
		ctx := directoryAuth(parent, token)
		if err != nil {
			t.Fatal(err)
		}
		md, _ := metadata.FromOutgoingContext(ctx)
		if got := md.Get("authorization"); len(got) != 1 || got[0] != want {
			t.Fatal(got)
		}
	}
}

func TestCredentialFailureBeforeOpeningTunnel(t *testing.T) {
	_, trust, _ := testIdentities(t)
	for _, tc := range []struct {
		name, token string
		err         error
		reason      string
	}{
		{"unavailable", "", errors.New("temporary"), "provider-unavailable"},
		{"withdrawn", "", nil, "revoked"},
		{"explicit denial", "", status.Error(codes.PermissionDenied, "denied"), "revoked"},
		{"host RPC withdrawal", "", &rutis.RemoteError{Code: "credential-revoked"}, "revoked"},
		{"malformed", "bad\nvalue", nil, "invalid-credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := lifecycle.New()
			mark := initialEvents(t, r)
			c := Client{life: r, row: t.Context(), config: ClientConfig{Address: "127.0.0.1:1", Identity: Identity{CAFile: trust.CAFile}},
				acquire: func(context.Context, string) (string, error) { return tc.token, tc.err }}
			if err := c.connect(t.Context(), nil); err == nil {
				t.Fatal("unexpected admission")
			}
			if event := waitForEnd(t, r, mark); event.Reason != tc.reason {
				t.Fatalf("event reason %q, want %q", event.Reason, tc.reason)
			}
		})
	}
}

func TestRegionalCredentialFailure(t *testing.T) {
	x := cloudFixture(t, time.Second)
	r := lifecycle.New()
	mark := initialEvents(t, r)
	var region string
	c := Client{row: t.Context(), life: r, config: ClientConfig{Address: x.address, Cloud: &CloudConfig{Pair: "jobs", Target: "worker", Region: "east"}},
		tlsProvider: &tlsProvider{Material: func(_ context.Context, _, address string) (tlsMaterial, error) {
			region = address
			return tlsMaterial{}, nil
		}}}
	err := c.connect(t.Context(), testConn(t, x.address, x.a))
	if region == "" || region == x.address || status.Code(err) != codes.FailedPrecondition {
		t.Fatal(region, err)
	}
	if ended := waitForEnd(t, r, mark); ended.Reason != "invalid-credentials" {
		t.Fatal(ended)
	}
}

func TestCloudBearerLimitsAcrossSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bearer")
	for _, size := range []int{4096, 4097, 5000, maxDirectoryBearer, maxDirectoryBearer + 1} {
		token := strings.Repeat("a", size)
		if err := os.WriteFile(path, []byte(token+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		file := Client{config: ClientConfig{Cloud: &CloudConfig{BearerFile: path}}}
		host := Client{config: ClientConfig{Cloud: &CloudConfig{}}, acquire: func(context.Context, string) (string, error) { return token, nil }}
		for _, c := range []*Client{&file, &host} {
			got, err := c.directoryBearer(t.Context())
			if size <= maxDirectoryBearer && (err != nil || got != token) || size > maxDirectoryBearer && err != errInvalidBearer {
				t.Fatalf("size %d: %v", size, err)
			}
		}
		_, err := host.bearerContext(t.Context())
		if (err == nil) != (size <= 4096) {
			t.Fatalf("direct bearer size %d: %v", size, err)
		}
	}
}
