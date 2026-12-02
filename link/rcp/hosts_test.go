package rcp

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis/go/rutis/rutistest"
	"github.com/gorilla/websocket"
)

const probeText = "visible-only-at-the-rutis-endpoints"

func TestHosts(t *testing.T) {
	host := os.Getenv("RUTIS_HOST")
	if testing.Short() || host == "" || runtime.GOOS == "windows" {
		t.Skip("requires RUTIS_HOST and Unix control sockets")
	}
	dir := t.TempDir()
	// Unix control socket paths must also fit when macOS TMPDIR is deeply nested.
	short, err := os.MkdirTemp("/tmp", "rcph-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	bin := filepath.Join(dir, "go")
	for name, src := range map[string]string{"link-rcp": "./cmd/link-rcp", "rcp-witness": "./testdata/witness"} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, name), src).CombinedOutput(); err != nil {
			t.Fatalf("go build: %s %v", out, err)
		}
	}
	listen, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "ws://" + listen.Addr().String() + "/pair"
	listen.Close()
	client, daemon := credentials(t)

	deskListen := daemon
	client.Address = address
	remote, deskRelay := credentials(t)
	remoteKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	remote.PrivateKey = remoteKey.Bytes()
	deskRelay.PeerKey = remoteKey.PublicKey().Bytes()
	relay := testRelay(t, deskRelay.PeerKey)
	remote.Binding = []byte("second-grant")
	deskRelay.Binding = remote.Binding
	remote.Address = relay.url + "/client?ticket=test-private-ticket"
	deskRelay.Address = relay.url + "/daemon?ticket=test-private-ticket"
	type obj = map[string]any
	row := func(id string, cred Credentials, listen string) obj {
		path := filepath.Join(dir, id+".json")
		writeJSON(t, path, cred)
		return obj{"id": id, "name": "go:link-rcp", "config": obj{"linkId": id, "credentialFile": path, "listen": listen, "heartbeatMs": 1000}}
	}
	directRow := row("direct", deskListen, address)
	relayRow := row("via-relay", deskRelay, "")
	manifest := func(id string, rows ...obj) string {
		home := filepath.Join(short, id)
		if err := os.MkdirAll(home, 0700); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, obj{"id": "app", "name": "go:rcp-witness", "config": obj{"service": id}})
		path := filepath.Join(home, "rutis.json")
		writeJSON(t, path, obj{"id": id, "runtimes": obj{"go": obj{"dir": bin}}, "rows": rows})
		return path
	}
	logs := map[string]string{}
	start := func(path string) func() {
		run := exec.Command(host, "run", "--watch-config", path)
		log, err := os.CreateTemp(dir, "host-log-")
		if err != nil {
			t.Fatal(err)
		}
		logs[path] = log.Name()
		run.Stdout = log
		run.Stderr = log
		if err := run.Start(); err != nil {
			t.Fatal(err)
		}
		t.Logf("started host %s, PID %d", filepath.Base(filepath.Dir(path)), run.Process.Pid)
		stop := sync.OnceFunc(func() {
			run.Process.Signal(os.Interrupt)
			waited := make(chan error, 1)
			go func() { waited <- run.Wait() }()
			select {
			case err := <-waited:
				if err != nil {
					t.Errorf("host shutdown: %v", err)
				}
			case <-time.After(15 * time.Second):
				run.Process.Kill()
				<-waited
				t.Error("host failed to drain")
			}
			log.Close()
			b, _ := os.ReadFile(log.Name())
			if t.Failed() {
				t.Log(string(b))
			}
			for _, secret := range []string{probeText, "test-private-ticket", base64.StdEncoding.EncodeToString(client.PrivateKey), base64.StdEncoding.EncodeToString(daemon.PrivateKey)} {
				if bytes.Contains(b, []byte(secret)) {
					t.Error("host output contains test secret or plaintext")
				}
			}
		})
		t.Cleanup(stop)
		return stop
	}
	betaRow := row("to-desk-b", remote, "")
	betaGrant := betaRow["config"].(obj)["credentialFile"].(string)
	if err := os.Rename(betaGrant, betaGrant+".pending"); err != nil {
		t.Fatal(err)
	}
	b := manifest("beta", betaRow)
	start(b)
	for deadline := time.Now().Add(10 * time.Second); ; {
		log, _ := os.ReadFile(logs[b])
		if bytes.Count(log, []byte("stage=close reason=credential-provider-unavailable")) >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dialer did not retry missing grant: %s", log)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := os.Rename(betaGrant+".pending", betaGrant); err != nil {
		t.Fatal(err)
	}
	select {
	case <-relay.droppedOffer:
	case <-time.After(10 * time.Second):
		t.Fatal("client did not offer before the daemon joined")
	}
	desktop := manifest("desk", directRow, relayRow)
	stopDesktop := start(desktop)
	client.GrantID = "original"
	aRow := row("to-desk-a", client, "")
	aCfg := aRow["config"].(obj)
	path := aCfg["credentialFile"].(string)
	delete(aCfg, "credentialFile")
	aCfg["credentialService"] = "device-issuer"
	aCfg["lifecycleService"] = "device-life"
	isolate := obj{"device-issuer": "private", "device-life": "private"}
	aRow["inject"] = []string{"device-issuer"}
	aRow["isolate"] = isolate
	issuerRow := obj{"name": "go:rcp-test-issuer", "id": "issuer", "isolate": isolate, "config": obj{"path": path, "linkId": "to-desk-a", "unavailableAttempts": 2}}
	manager := obj{"name": "go:rcp-test-manager", "id": "manager", "isolate": isolate, "inject": []string{"device-life"}}
	a := manifest("alpha", issuerRow, aRow, manager)
	stopA := start(a)
	call := func(path, method, arg string, timeout time.Duration) ([]byte, error) {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		return exec.CommandContext(ctx, host, "call", "--config", path, method, arg).CombinedOutput()
	}
	echo := func(path, peer string) {
		t.Helper()
		until := time.Now().Add(18 * time.Second)
		var last []byte
		for time.Now().Before(until) {
			out, err := call(path, peer+".echo", `"`+probeText+`"`, 10*time.Second)
			last = out
			var got string
			if err == nil && json.Unmarshal(out, &got) == nil && got == peer+" "+probeText {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("service %s from %s: %.1000s", peer, path, last)
	}
	waitForRemoval := func(path, peer string) {
		t.Helper()
		deadline := time.Now().Add(18 * time.Second)
		for {
			out, err := call(path, peer+".echo", `""`, 3*time.Second)
			if err != nil && bytes.Contains(out, []byte("no row provides "+peer+" ")) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("service %s still registered on %s: %v %.300s", peer, path, err, out)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	echo(a, "desk")
	echo(desktop, "alpha")
	echo(b, "desk")
	echo(desktop, "beta")
	for _, role := range []string{"client", "daemon"} {
		relay.disconnect(role)
		echo(b, "desk")
		echo(desktop, "beta")
	}
	if relay.packets.Load() < 4 {
		t.Fatal("missing capture of relay records")
	}
	// A second connect to the occupied row must not replace the addressable session.
	if conn, err := dial(t.Context(), address); err != unavailable {
		if conn != nil {
			conn.Close()
		}
		t.Fatalf("duplicate dial: %v", err)
	}
	// Every successful RCP pairing emits ready. A redial during a large call
	// (or before the small follow-up) must not pass as an intact session.
	readyCount := func(path string) int {
		b, err := os.ReadFile(logs[path])
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Count(b, []byte("stage=ready reason=ok"))
	}
	before := map[string]int{a: readyCount(a), b: readyCount(b), desktop: readyCount(desktop)}
	// Exercise both directions. A single CLI call per value also catches a lost
	// in-flight request. Use a small call afterwards without polling for reconnect.
	for _, request := range []struct{ from, peer string }{{a, "desk"}, {desktop, "alpha"}, {b, "desk"}, {desktop, "beta"}} {
		out, err := call(request.from, request.peer+".blob", "17825792", 60*time.Second)
		var got string
		if err != nil || json.Unmarshal(out, &got) != nil || got != strings.Repeat("a", 17<<20) {
			t.Fatalf("%s: 17 MiB result: %v (%d bytes): %.100s", request.peer, err, len(out), out)
		}
		out, err = call(request.from, request.peer+".echo", `"after-chunk"`, 5*time.Second)
		if err != nil || json.Unmarshal(out, &got) != nil || got != request.peer+" after-chunk" {
			t.Fatalf("follow-up on %s: %v %.200s", request.peer, err, out)
		}
	}
	for path, n := range before {
		if n == 0 || readyCount(path) != n {
			t.Fatal("session changed during chunked transfer", path)
		}
	}
	manifest("desk", relayRow)
	deadline := time.Now().Add(6 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", strings.TrimPrefix(strings.TrimSuffix(address, "/pair"), "ws://"), 100*time.Millisecond)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("removed row kept its socket")
		}
		time.Sleep(50 * time.Millisecond)
	}
	echo(desktop, "beta")
	manifest("desk", directRow, relayRow)
	echo(a, "desk")
	// Withdraw at the issuer before revoking the live row. Only the issuer's
	// durable policy survives the host process; an old cursor must report a gap.
	if err := os.WriteFile(path+".revoked", []byte(client.GrantID), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := call(a, "record.withdraw", `"original"`, 5*time.Second)
	var old lifecycle.Cursor
	if err != nil || json.Unmarshal(out, &old) != nil || old.Instance == "" {
		t.Fatalf("withdraw: %s (%v)", out, err)
	}
	waitForRemoval(desktop, "alpha")
	stopA()
	start(a)
	deadline = time.Now().Add(12 * time.Second)
	for {
		data, err := os.ReadFile(logs[a])
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(data, []byte("stage=close reason=credential-rejected")) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fresh host did not refuse the withdrawn grant")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cursor, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	out, err = call(a, "record.snapshot", string(cursor), 5*time.Second)
	var current lifecycle.Batch
	if err != nil || json.Unmarshal(out, &current) != nil || !current.Gap || current.Cursor.Instance == old.Instance || current.Cursor.Instance == "" || len(current.Active) != 0 || readyCount(a) != 0 {
		t.Fatalf("unexpected restarted snapshot: %s (%v)", out, err)
	}
	waitForRemoval(desktop, "alpha")
	// A terminal credential refusal requires reloading the deployment row.
	// Keep the host and issuer alive, and observe removal before restoring it.
	manifest("alpha", issuerRow, manager)
	deadline = time.Now().Add(12 * time.Second)
	for {
		out, err := call(a, "record.snapshot", "{}", 3*time.Second)
		if err != nil && strings.Contains(string(out), "no row provides record ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("old row still mounted: %.500s (%v)", out, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	client.GrantID = "replacement"
	writeJSON(t, path, client)
	manifest("alpha", issuerRow, aRow, manager)
	echo(a, "desk")
	echo(desktop, "alpha")
	reloaded, err := json.Marshal(current.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	out, err = call(a, "record.snapshot", string(reloaded), 5*time.Second)
	var live lifecycle.Batch
	if err != nil || json.Unmarshal(out, &live) != nil || !live.Gap || live.Cursor.Instance == "" ||
		live.Cursor.Instance == current.Cursor.Instance || len(live.Active) != 1 ||
		live.Active[0].Stage != "attached" || live.Active[0].Grant != client.GrantID || readyCount(a) != 1 {
		t.Fatalf("replacement grant on reloaded row: %s (%v)", out, err)
	}
	echo(desktop, "beta")
	// Shut the two-session host down while both peers can still acknowledge
	// its teardown. Each live peer must withdraw the desk service afterwards.
	stopDesktop()
	waitForRemoval(a, "desk")
	waitForRemoval(b, "desk")
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path+".tmp", b, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
}

type relayFixture struct {
	url          string
	packets      atomic.Int64
	clientStatus atomic.Int32 // HTTP admission failure to inject before the client upgrades
	droppedOffer chan struct{}
	disconnect   func(string)
}

// Each relay slot has its own lifetime. Frames sent before the other role
// joins are dropped, and replacing one role leaves the other socket alive.
func testRelay(t *testing.T, publicClientKey []byte) *relayFixture {
	return testRelayWithWriteTimeout(t, publicClientKey, []byte("second-grant"), time.Second)
}

func testRelayWithWriteTimeout(t *testing.T, publicClientKey, binding []byte, writeTimeout time.Duration) *relayFixture {
	relay := &relayFixture{droppedOffer: make(chan struct{})}
	markDropped := sync.OnceFunc(func() { close(relay.droppedOffer) })
	var duplicateOffer sync.Once
	upgrader := websocket.Upgrader{}
	sockets := map[string]*websocket.Conn{}
	var mu sync.Mutex
	relay.disconnect = func(role string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if sockets[role] == nil {
			t.Fatalf("missing %s relay slot", role)
		}
		sockets[role].Close()
		delete(sockets, role)
	}
	// Give the observer public routing context and the real client's public key,
	// but only its own private key. Authentication of the captured offer must fail.
	observerKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	observer := Credentials{Role: "daemon", Binding: binding, PrivateKey: observerKey.Bytes(), PeerKey: publicClientKey}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role := strings.TrimPrefix(r.URL.Path, "/")
		if (role != "client" && role != "daemon") || r.URL.Query().Get("ticket") != "test-private-ticket" {
			w.WriteHeader(403)
			return
		}
		if status := relay.clientStatus.Load(); role == "client" && status != 0 {
			w.WriteHeader(int(status))
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		mu.Lock()
		if previous := sockets[role]; previous != nil {
			previous.Close()
		}
		sockets[role] = conn
		mu.Unlock()
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			conn.Close()
			if sockets[role] == conn {
				delete(sockets, role)
			}
		}()
		other := "client"
		if role == "client" {
			other = "daemon"
		}
		for {
			kind, b, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if bytes.Contains(b, []byte(probeText)) || bytes.Contains(b, []byte("rutis/sessions")) {
				t.Error("plaintext in relay capture")
				return
			}
			if kind != websocket.BinaryMessage {
				t.Error("unexpected relay frame type")
				return
			}
			if bytes.HasPrefix(b, []byte(version)) {
				if role == "client" {
					state, err := pairState(observer, nil)
					if err != nil {
						t.Error(err)
						return
					}
					if _, _, _, err = state.ReadMessage(nil, b[len(version):]); err == nil {
						t.Error("relay authenticated encrypted handshake payload")
						return
					}
				}
			} else if string(b) != rejectVersion && string(b) != rejectCredential {
				if len(b) < overhead {
					t.Error("truncated encrypted record")
					return
				}
				relay.packets.Add(1)
			}
			mu.Lock()
			if dst := sockets[other]; dst != nil && sockets[role] == conn {
				dst.SetWriteDeadline(time.Now().Add(writeTimeout))
				if err := dst.WriteMessage(kind, b); err != nil {
					t.Logf("relay %s -> %s write failed (%d bytes): %v", role, other, len(b), err)
					dst.Close()
				} else if role == "client" && isPair(b) {
					// Deliver one duplicate before READY, as on a delayed pairing response.
					duplicateOffer.Do(func() {
						if dst.WriteMessage(kind, b) != nil {
							dst.Close()
						}
					})
				}
			} else if role == "client" && isPair(b) {
				markDropped()
			}
			mu.Unlock()
		}
	}))
	t.Cleanup(func() {
		mu.Lock()
		for _, c := range sockets {
			c.Close()
		}
		mu.Unlock()
		srv.Close()
	})
	relay.url = wsURL(srv.URL)
	return relay
}

func TestListenerSeparatesIssuerOutageFromDenial(t *testing.T) {
	if testing.Short() || os.Getenv("RUTIS_HOST") == "" || runtime.GOOS == "windows" {
		t.Skip("requires RUTIS_HOST and Unix control sockets")
	}
	socket, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "ws://" + socket.Addr().String() + "/pair"
	socket.Close()
	var revoked atomic.Bool
	provide := func(context.Context, string) (Credentials, error) {
		if revoked.Load() {
			return Credentials{}, credential
		}
		return Credentials{}, ErrProviderUnavailable
	}
	rutistest.Load(t, Plugin(provide), config{LinkID: "test", Listen: address}, nil)
	for _, want := range []failure{unavailable, credential} {
		if conn, err := dial(t.Context(), address); err != want {
			if conn != nil {
				conn.Close()
			}
			t.Fatalf("got %v, want %v", err, want)
		}
		revoked.Store(true)
	}
}

func TestUnloadDuringDialBackoff(t *testing.T) {
	if testing.Short() || os.Getenv("RUTIS_HOST") == "" || runtime.GOOS == "windows" {
		t.Skip("requires RUTIS_HOST and Unix control sockets")
	}
	calls := make(chan time.Time, 4)
	provider := func(ctx context.Context, _ string) (Credentials, error) {
		select {
		case calls <- time.Now():
		case <-ctx.Done():
		}
		return Credentials{}, ErrProviderUnavailable
	}
	row := rutistest.Load(t, Plugin(provider), config{LinkID: "unload-backoff"}, nil)
	nextCall := func() time.Time {
		t.Helper()
		select {
		case at := <-calls:
			return at
		case <-time.After(5 * time.Second):
			t.Fatal("missing credential request")
			return time.Time{}
		}
	}
	first, second := nextCall(), nextCall()
	if second.Sub(first) < 250*time.Millisecond {
		t.Fatal("row started another dial before its first backoff elapsed")
	}
	row.Unload()
	select {
	case <-calls:
		t.Fatal("unloaded row requested credentials again")
	case <-time.After(600 * time.Millisecond): // past the pending 500 ms retry
	}
}
