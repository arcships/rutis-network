package wslink

import (
	"context"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/gorilla/websocket"
	"net/http"
	"net/http/httptest"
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
	}}, provider: &bearerService{Redeem: func(_ context.Context, path, token string) (decision, error) {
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
}
