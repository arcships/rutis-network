package wslink

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/gorilla/websocket"
)

type socketRow struct {
	r     *lifecycle.Row
	mark  lifecycle.Batch
	opens atomic.Int32
	near  chan tcp.CloseReason
	far   chan tcp.Far
	conn  *websocket.Conn
	addr  string
	d     websocket.Dialer
}

func startSocketRow(t *testing.T, id string) *socketRow {
	t.Helper()
	a := &socketRow{r: lifecycle.New(), near: make(chan tcp.CloseReason, 2), far: make(chan tcp.Far, 1)}
	a.mark = initialEvents(t, a.r)
	l := &listener{life: a.r, path: "/", ctx: t.Context(), row: t.Context(), pingInterval: time.Second, provider: &bearerIssuer{Redeem: func(_ context.Context, _, proof string) (decision, error) {
		if proof != id {
			return decision{}, fmt.Errorf("invalid grant")
		}
		return decision{Grant: id}, nil
	}}, sessions: tcp.Sessions{Open: func(_ context.Context, f tcp.Far) (tcp.Near, error) {
		a.opens.Add(1)
		a.far <- f
		return tcp.Near{Receive: func(_ context.Context, p []byte) error { return f.Send(p) }, End: func(_ context.Context, e tcp.CloseReason) error { a.near <- e; return nil }}, nil
	}}}
	srv := httptest.NewTLSServer(l)
	t.Cleanup(srv.Close)
	a.d = websocket.Dialer{TLSClientConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig, Subprotocols: []string{protocol}}
	a.addr = "wss" + strings.TrimPrefix(srv.URL, "https")
	var err error
	a.conn, _, err = a.d.Dial(a.addr, http.Header{"Authorization": {"Bearer " + id}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.conn.Close() })
	checkEcho(t, a.conn, id)
	return a
}

func checkEcho(t *testing.T, c *websocket.Conn, msg string) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if err := c.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
		t.Fatal(err)
	}
	_, data, err := c.ReadMessage()
	if err != nil || string(data) != msg {
		t.Fatal(string(data), err)
	}
}

func TestWebSocketEndReasonAndSiblingIsolation(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		want string
		near string
	}{
		{"revoke", 0, "revoked", "done"},
		{"close4002", 4002, "replaced", "replaced"},
		{"close4003", 4003, "rejected", "rejected"},
		{"ordinary close", websocket.CloseNormalClosure, "closed", "done"},
		{"connection lost", -1, "transport-loss", "done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := startSocketRow(t, "A"), startSocketRow(t, "B")
			if tc.code == 0 {
				if _, err := a.r.Control().Revoke(t.Context(), a.mark.Cursor.Instance, "A", a.mark.Revision); err != nil {
					t.Fatal(err)
				}
			} else if tc.code < 0 {
				a.conn.Close()
			} else {
				if err := a.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(tc.code, "fixture"), time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			e := waitForEnd(t, a.r, a.mark)
			var end tcp.CloseReason
			select {
			case end = <-a.near:
			case <-time.After(time.Second):
				t.Fatal("no Near.End")
			}
			checkEcho(t, b.conn, "B-after-A")
			if tc.code == 0 {
				_, resp, err := a.d.Dial(a.addr, http.Header{"Authorization": {"Bearer A"}})
				if err == nil || resp == nil || resp.StatusCode != 403 {
					t.Fatal("replay", err)
				}
				resp.Body.Close()
			}
			if a.opens.Load() != 1 || b.opens.Load() != 1 {
				t.Fatal("open count", a.opens.Load(), b.opens.Load())
			}
			history, err := a.r.Control().WaitEvents(t.Context(), a.mark.Cursor)
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, v := range history.Events {
				if v.Connection == e.Connection && v.Stage == "ended" {
					n++
				}
			}
			if n != 1 {
				t.Fatal("end count", n)
			}
			if end.Kind != tc.near {
				t.Fatal("Near.End", end)
			}

			if e.Reason != tc.want {
				t.Errorf("lifecycle reason=%s want %s", e.Reason, tc.want)
			}
		})
	}
}

func TestHostClosePreservesReasonOnBothEnds(t *testing.T) {
	for _, tc := range []struct {
		kind string
		code int
		want string
	}{{"replaced", 4002, "replaced"}, {"rejected", 4003, "rejected"}, {"done", 1000, "closed"}} {
		t.Run(tc.kind, func(t *testing.T) {
			row := startSocketRow(t, "A")
			far := <-row.far
			far.Close(tcp.CloseReason{Kind: tc.kind})
			far.Close(tcp.CloseReason{Kind: "done"})
			_, _, err := row.conn.ReadMessage()
			if !websocket.IsCloseError(err, tc.code) {
				t.Fatalf("wire close: %v, want %d", err, tc.code)
			}
			event := waitForEnd(t, row.r, row.mark)
			if event.Reason != tc.want || len(row.near) != 0 {
				t.Fatalf("local close: %+v, Near.End calls: %d", event, len(row.near))
			}
		})
	}
}

func TestLostUpgradeConsumesInvitationOnce(t *testing.T) {
	var calls, opens atomic.Int32
	r := lifecycle.New()
	mark := initialEvents(t, r)
	l := &listener{life: r, path: "/", ctx: t.Context(), row: t.Context(), pingInterval: time.Second, provider: &bearerIssuer{Redeem: func(_ context.Context, _, proof string) (decision, error) {
		if proof != "invite" || calls.Add(1) != 1 {
			return decision{}, fmt.Errorf("consumed")
		}
		return decision{Grant: "A"}, nil
	}}, sessions: tcp.Sessions{Open: func(context.Context, tcp.Far) (tcp.Near, error) {
		opens.Add(1)
		return tcp.Near{End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
	}}}
	origin := httptest.NewServer(l)
	defer origin.Close()
	u, err := url.Parse(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	p := httputil.NewSingleHostReverseProxy(u)
	p.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		c, _, e := w.(http.Hijacker).Hijack()
		if e == nil {
			c.Close()
		}
	}
	var dropped atomic.Int32
	p.ModifyResponse = func(r *http.Response) error {
		if r.StatusCode == 101 && dropped.Add(1) == 1 {
			return fmt.Errorf("discard fixture response")
		}
		return nil
	}
	edge := httptest.NewTLSServer(p)
	defer edge.Close()
	d := websocket.Dialer{TLSClientConfig: edge.Client().Transport.(*http.Transport).TLSClientConfig, Subprotocols: []string{protocol}}
	addr := "wss" + strings.TrimPrefix(edge.URL, "https")
	h := http.Header{"Authorization": {"Bearer invite"}}
	if c, resp, err := d.Dial(addr, h); c != nil || resp != nil || err == nil {
		t.Fatal("client saw upgrade", resp, err)
	}
	e := waitForEnd(t, r, mark)
	if dropped.Load() != 1 || opens.Load() != 1 {
		t.Fatal("expected one committed server admission", e, opens.Load())
	}
	l.active.Lock()
	l.active.Unlock()
	if c, resp, err := d.Dial(addr, h); err == nil || c != nil || resp == nil || resp.StatusCode != 403 {
		t.Fatal("unexpected replay", err)
	} else {
		resp.Body.Close()
	}
	if opens.Load() != 1 {
		t.Fatal("second mount")
	}
}

func TestConcurrentInvitationPreservesWinner(t *testing.T) {
	r := lifecycle.New()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	var calls, opens atomic.Int32
	l := &listener{life: r, path: "/", ctx: t.Context(), row: t.Context(), pingInterval: time.Second, provider: &bearerIssuer{Redeem: func(ctx context.Context, _, _ string) (decision, error) {
		if calls.Add(1) != 1 {
			return decision{}, fmt.Errorf("consumed")
		}
		close(entered)
		select {
		case <-ctx.Done():
			return decision{}, ctx.Err()
		case <-release:
			return decision{Grant: "A"}, nil
		}
	}}, sessions: tcp.Sessions{Open: func(_ context.Context, f tcp.Far) (tcp.Near, error) {
		opens.Add(1)
		return tcp.Near{Receive: func(_ context.Context, p []byte) error { return f.Send(p) }, End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
	}}}
	srv := httptest.NewTLSServer(l)
	defer srv.Close()
	d := websocket.Dialer{TLSClientConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig, Subprotocols: []string{protocol}}
	addr := "wss" + strings.TrimPrefix(srv.URL, "https")
	h := http.Header{"Authorization": {"Bearer invite"}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	type outcome struct {
		conn *websocket.Conn
		err  error
	}
	first := make(chan outcome, 1)
	go func() { c, _, e := d.DialContext(ctx, addr, h); first <- outcome{c, e} }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	c, resp, err := d.DialContext(ctx, addr, h)
	once.Do(func() { close(release) })
	if err == nil || c != nil || resp == nil || resp.StatusCode != 503 {
		t.Fatal("slot not busy", err)
	}
	resp.Body.Close()
	winner := <-first
	if winner.err != nil {
		t.Fatal(winner.err)
	}
	defer winner.conn.Close()
	checkEcho(t, winner.conn, "winner")
	if calls.Load() != 1 || opens.Load() != 1 {
		t.Fatal(calls.Load(), opens.Load())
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
