package wslink

import (
	"context"
	"crypto/tls"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestScopedBearerRevokeAndLostUpgrade(t *testing.T) {
	r := lifecycle.New()
	var redemptions atomic.Int32
	entered := make(chan struct{}, 1)
	l := &listener{life: r, path: "/", ctx: t.Context(), row: t.Context(), pingInterval: time.Second, sessions: tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
		entered <- struct{}{}
		return tcp.Near{End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
	}}, provider: &bearerIssuer{Redeem: func(_ context.Context, path, token string) (decision, error) {
		if token != "invite" || path != "/" || !redemptions.CompareAndSwap(0, 1) {
			return decision{}, errors.New("denied")
		}
		return decision{Grant: "A"}, nil
	}}}
	srv := httptest.NewTLSServer(l)
	defer srv.Close()
	h := http.Header{"Authorization": []string{"Bearer invite"}, "Sec-WebSocket-Protocol": []string{protocol}}
	req, _ := http.NewRequest("GET", srv.URL, nil)
	req.Header = h
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if redemptions.Load() != 0 {
		t.Fatal("malformed upgrade spent proof")
	}
	dialer := websocket.Dialer{TLSClientConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig}
	addr := "wss" + strings.TrimPrefix(srv.URL, "https")
	c, _, err := dialer.Dial(addr, h)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	<-entered
	snap, _ := r.Control().WaitEvents(t.Context(), lifecycle.Cursor{})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err = r.Control().Revoke(ctx, snap.Cursor.Instance, "A", snap.Revision); err != nil {
		t.Fatal(err)
	}
	if _, _, err = c.ReadMessage(); err == nil {
		t.Fatal("revoked socket open")
	}
	_, resp, err = dialer.Dial(addr, h)
	if err == nil || resp.StatusCode != 403 {
		t.Fatal("replay", err)
	}
	resp.Body.Close()
	history, err := r.Control().WaitEvents(ctx, snap.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range history.Events {
		if e.Stage == "ended" && e.Reason == "admission-denied" {
			return
		}
	}
	t.Fatalf("rejected redemption missing from history: %+v", history.Events)
}

func TestDialResumesAfterReauthorizationAndTemporaryProviderFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	life := lifecycle.New()
	before, err := life.Control().WaitEvents(ctx, lifecycle.Cursor{})
	if err != nil {
		t.Fatal(err)
	}
	revision, err := life.Control().Revoke(ctx, before.Cursor.Instance, "bearer", before.Revision)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	provider := &bearerClient{Acquire: func(context.Context, string) (string, error) {
		if calls.Add(1) == 1 {
			return "", errors.New("temporarily offline")
		}
		return "invite", nil
	}}
	up := websocket.Upgrader{Subprotocols: []string{protocol}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer invite" {
			http.Error(w, "denied", 403)
			return
		}
		conn, e := up.Upgrade(w, r, nil)
		if e == nil {
			defer conn.Close()
			conn.ReadMessage()
		}
	}))
	defer srv.Close()
	address, _ := url.Parse("wss" + strings.TrimPrefix(srv.URL, "https"))
	opened := make(chan struct{}, 1)
	sessions := tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
		opened <- struct{}{}
		return tcp.Near{End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
	}}
	done := make(chan error, 1)
	go func() {
		done <- runDial(ctx, ctx, life, address, "", provider, func(context.Context) (*tls.Config, error) {
			return srv.Client().Transport.(*http.Transport).TLSClientConfig, nil
		}, sessions)
	}()
	select {
	case err := <-done:
		t.Fatalf("dialer exited while revoked: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if calls.Load() != 0 {
		t.Fatal("provider called while revoked")
	}
	if _, err := life.Control().SetGrant(ctx, before.Cursor.Instance, "bearer", revision, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-opened:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	cancel()
	<-done
}
