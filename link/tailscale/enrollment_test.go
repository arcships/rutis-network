package tailscale

import (
	"context"
	"errors"
	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
	"testing"
)

func TestEmbeddedEnrollment(t *testing.T) {
	opts := &embeddedNode{Hostname: "test", StateDir: t.TempDir()}
	store := new(mem.Store)
	provider := func(ctx context.Context, host, dir string) (string, ipn.StateStore, error) {
		if host != opts.Hostname || dir != opts.StateDir {
			t.Fatal("wrong enrollment scope")
		}
		return "example-key", store, nil
	}
	s, err := embeddedServer(t.Context(), opts, provider)
	if err != nil || s.AuthKey != "example-key" || s.Store != store {
		t.Fatalf("missing enrollment material: %v", err)
	}
	failed := func(context.Context, string, string) (string, ipn.StateStore, error) {
		return "", nil, errors.New("private provider details")
	}
	if s, err := embeddedServer(t.Context(), opts, failed); s != nil || err == nil || err.Error() != "tsnet enrollment credentials unavailable" {
		t.Fatal("provider failure not isolated")
	}
	if _, err := openNetwork(t.Context(), nil, failed); err != nil {
		t.Fatal(err)
	}
}
