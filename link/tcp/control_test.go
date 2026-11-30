package tcp

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/arcships/rutis/go/rutis"
)

func TestDialTarget(t *testing.T) {
	port := 443
	for _, tc := range []struct{ host, override, address, tls string }{
		{"", "", "127.0.0.1:443", "localhost"},
		{"vpn.example", "", "vpn.example:443", "vpn.example"},
		{"::1", "", "[::1]:443", "::1"},
		{"fe80::1%lo0", "", "[fe80::1%lo0]:443", "fe80::1"},
		{"127.0.0.1", "vpn.example", "127.0.0.1:443", "vpn.example"},
	} {
		dest := target{Host: tc.host, ServerName: tc.override, Port: &port}
		if err := dest.validate(true); err != nil || dest.address() != tc.address || dest.tlsName() != tc.tls {
			t.Errorf("%+v: address %q, TLS name %q, error %v", tc, dest.address(), dest.tlsName(), err)
		}
	}
}

func TestInvalidPatchPreservesSnapshot(t *testing.T) {
	c := newControl(t.Context(), config{}, Sessions{}, true, settings{})
	err := c.Configure(map[string]any{"host": "localhost", "port": 443})
	if err != nil {
		t.Fatal(err)
	}
	before := c.snapshot()
	for _, patch := range []map[string]any{
		nil, {"port": nil}, {"port": "443"}, {"port": 2.5}, {"port": 0},
		{"host": "https://localhost"}, {"host": "fe80::1%bad\nzone"},
		{"host": "elsewhere", "servername": "[::1]"}, {"servername": "fe80::1%lo"},
		{"ca": "elsewhere"}, {"autoStart": false}, {"reconnect": "no"},
	} {
		if err := c.Configure(patch); err == nil || c.snapshot().Cursor != before.Cursor {
			t.Fatalf("unexpected change for %#v: %+v, %v", patch, c.snapshot(), err)
		}
	}
	// Go consumers in the same process also get an independent snapshot.
	*before.Config.Port = 0
	if *c.snapshot().Config.Port != 443 {
		t.Fatal("mutating a returned snapshot changed the configuration")
	}
}

func TestControlWaitCancellationAndConcurrentUpdates(t *testing.T) {
	row, unload := context.WithCancel(t.Context())
	defer unload()
	c := newControl(row, config{}, Sessions{}, true, settings{})
	initial := c.snapshot()
	cancelled, cancel := context.WithCancel(row)
	cancel()
	if _, err := c.WaitForChange(cancelled, initial.Cursor); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait returned %v", err)
	}
	var watchers sync.WaitGroup
	for range 12 {
		watchers.Add(1)
		go func() {
			defer watchers.Done()
			s, err := c.WaitForChange(row, initial.Cursor)
			if err != nil || s.Config.Port == nil || s.Cursor == initial.Cursor || s.Desired != "stopped" {
				t.Errorf("wait returned %+v, %v", s, err)
			}
		}()
	}
	var writers sync.WaitGroup
	for port := 1; port <= 6; port++ {
		writers.Add(1)
		go func() {
			defer writers.Done()
			if err := c.Configure(map[string]any{"port": port}); err != nil {
				t.Error(err)
			}
		}()
	}
	writers.Wait()
	watchers.Wait()
	cursor := c.snapshot().Cursor
	unload()
	if _, err := c.WaitForChange(context.Background(), cursor); !errors.Is(err, context.Canceled) {
		t.Fatalf("row unload returned %v", err)
	}
}

func TestClaimAwaitingListener(t *testing.T) {
	c := newControl(t.Context(), config{Security: &SecurityPolicy{Mode: "plain"}}, Sessions{}, false, settings{})
	defer c.stop()
	c.setRunning()
	patch := map[string]any{"port": 0}
	if err := c.Claim("one", "dial", patch); err == nil {
		t.Fatal("claimed wrong role")
	}
	if err := c.Claim("one", "listen", patch); err != nil {
		t.Fatal(err)
	}
	if err := c.Claim("two", "listen", patch); err == nil {
		t.Fatal("claimed twice")
	}
	if err := c.Release("two"); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(); err == nil {
		t.Fatal("detached active wrapper")
	}
	if err := c.Release("one"); err != nil {
		t.Fatal(err)
	}
	if s := c.snapshot(); s.Phase != "stopped" || s.BoundPort != 0 {
		t.Fatal(s)
	}
	if err := c.Claim("two", "listen", patch); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverClaimAfterOwnerExit(t *testing.T) {
	c := newControl(t.Context(), config{BindHost: "127.0.0.1", Security: &SecurityPolicy{Mode: "plain"}}, Sessions{}, false, settings{})
	defer c.stop()
	patch := map[string]any{"port": 0}
	alive := true
	var probeError error
	calls := 0
	old := func(context.Context) (bool, error) {
		calls++
		return alive, probeError
	}
	fresh := func(context.Context) (bool, error) { return true, nil }
	claim := func(row, token string, p func(context.Context) (bool, error)) error {
		return c.ClaimForRow(t.Context(), row, token, "listen", patch, p)
	}
	if err := claim("site/cloud", "first", old); err != nil {
		t.Fatal(err)
	}
	if err := claim("other/cloud", "second", fresh); err == nil || calls != 0 {
		t.Fatal("another row contacted or replaced the owner")
	}
	if err := claim("site/cloud", "second", fresh); err == nil {
		t.Fatal("live owner replaced")
	}
	probeError = context.DeadlineExceeded
	if err := claim("site/cloud", "second", fresh); err == nil {
		t.Fatal("inconclusive probe allowed takeover")
	}
	probeError = &rutis.RemoteError{Code: "peer-gone"}
	if err := claim("other/cloud", "second", fresh); err == nil {
		t.Fatal("unrelated row adopted orphan")
	}
	if err := c.ClaimForRow(t.Context(), "site/cloud", "second", "listen", map[string]any{"port": -1}, fresh); err == nil || c.owner.token != "first" {
		t.Fatal("bad recovery patch changed ownership")
	}
	if err := claim("site/cloud", "second", fresh); err != nil {
		t.Fatal(err)
	}
	if err := c.Release("first"); err != nil || c.owner.token != "second" {
		t.Fatal("stale release cleared replacement")
	}
	if err := c.Claim("first", "listen", patch); err == nil {
		t.Fatal("legacy claim took over a managed row")
	}
	if err := c.Release("second"); err != nil {
		t.Fatal(err)
	}
	alive, probeError = false, nil
	if err := claim("site/cloud", "third", old); err != nil {
		t.Fatal(err)
	}
	if err := claim("site/cloud", "fourth", fresh); err != nil {
		t.Fatalf("retired row prevented replacement: %v", err)
	}
}

func TestLateOwnerProbeCannotReplaceNewClaim(t *testing.T) {
	c := newControl(t.Context(), config{BindHost: "127.0.0.1", Security: &SecurityPolicy{Mode: "plain"}}, Sessions{}, false, settings{})
	defer c.stop()
	probing, finish := make(chan struct{}), make(chan struct{})
	slow := func(ctx context.Context) (bool, error) {
		close(probing)
		select {
		case <-finish:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	live := func(context.Context) (bool, error) { return true, nil }
	claim := func(row, token string, probe func(context.Context) (bool, error)) error {
		return c.ClaimForRow(t.Context(), row, token, "listen", map[string]any{"port": 0}, probe)
	}
	if err := claim("a", "old", slow); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- claim("a", "replacement", live) }()
	<-probing
	if err := c.Release("old"); err != nil {
		t.Fatal(err)
	}
	if err := claim("b", "current", live); err != nil {
		t.Fatal(err)
	}
	close(finish)
	if err := <-result; err == nil || c.owner.token != "current" {
		t.Fatal("stale probe displaced the current owner")
	}
}
