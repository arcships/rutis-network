//go:build rutishost

package tailscale

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis/go/rutis/rutistest"
	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
	"tailscale.com/types/views"
)

type object = map[string]any

func TestHosts(t *testing.T) {
	host := os.Getenv("RUTIS_HOST")
	if host == "" {
		host = "rutis-host"
	}
	bin := filepath.Join(t.TempDir(), "go")
	for name, source := range map[string]string{"link-tailscale": "./cmd/link-tailscale", "tailnet-probe": "./testdata/probe"} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, name), source).CombinedOutput(); err != nil {
			t.Fatalf("build: %v: %s", err, out)
		}
	}
	t.Run("tsnet", func(t *testing.T) {
		s := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"), DNSConfig: &tailcfg.DNSConfig{Proxied: true}, MagicDNSDomain: "test.ts.net"}
		s.HTTPTestServer = httptest.NewServer(s)
		t.Cleanup(s.HTTPTestServer.Close)
		t.Setenv("TS_CONTROL_URL", s.HTTPTestServer.URL)
		t.Setenv("TS_AUTHKEY", "test-only")
		t.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")
		t.Run("pinned", func(t *testing.T) { exerciseHosts(t, host, bin, "alpha", "bravo", true) })
		t.Run("discovery", func(t *testing.T) { exerciseDiscovery(t, host, bin, s) })
		t.Run("same-node", func(t *testing.T) { exerciseSameNodeStreams(t, s) })
		t.Run("readiness", func(t *testing.T) { exerciseListenerReadiness(t, host, bin, s) })
	})
	t.Run("system", func(t *testing.T) {
		if os.Getenv("RUTIS_TAILSCALE_SYSTEM_TEST") != "1" {
			t.Skip("opt in on an enrolled local node")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		s, err := new(local.Client).Status(ctx)
		if err != nil || s.BackendState != "Running" || len(s.TailscaleIPs) == 0 {
			t.Fatalf("local tailscaled unavailable: %v", err)
		}
		ip := s.TailscaleIPs[0].String()
		exerciseHosts(t, host, bin, ip, ip, false)
	})
}

func startHost(t *testing.T, host, bin, id string, rows []object) (path, logfile string) {
	t.Helper()
	dir := t.TempDir()
	path = filepath.Join(dir, "rutis.json")
	config, err := json.Marshal(object{"id": id, "runtimes": object{"go": object{"dir": bin}}, "rows": rows})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, config, 0600); err != nil {
		t.Fatal(err)
	}
	logfile = filepath.Join(dir, "host.log")
	log, err := os.Create(logfile)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(host, "run", path)
	cmd.Stdout, cmd.Stderr = log, log
	if err = cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	log.Close()
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-exited:
			if err != nil {
				t.Errorf("%s exit: %v", id, err)
			}
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-exited
			t.Errorf("%s shutdown timed out", id)
		}
		if t.Failed() {
			data, _ := os.ReadFile(logfile)
			t.Logf("%s: %s", id, data)
		}
	})
	return path, logfile
}

func callHost(t *testing.T, host, path, method string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, host, append([]string{"call", "--config", path, method}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func wire(cfg object) object { return object{"id": "wire", "name": "go:link-tailscale", "config": cfg} }

func exerciseHosts(t *testing.T, host, bin, aPeer, bPeer string, embedded bool) {
	t.Helper()
	listen := object{"listen": ":0", "allowPeer": aPeer}
	dial := object{}
	if embedded {
		listen["tsnet"] = object{"stateDir": t.TempDir(), "hostname": "bravo"}
		dial["tsnet"] = object{"stateDir": t.TempDir(), "hostname": "alpha"}
	}
	b, log := startHost(t, host, bin, "bravo", []object{wire(listen), {"id": "echo", "name": "go:tailnet-probe"}})
	var port string
	bound := regexp.MustCompile(`link/tailscale listening [^\s]+:(\d+)`)
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); {
		data, _ := os.ReadFile(log)
		if m := bound.FindSubmatch(data); m != nil {
			port = string(m[1])
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if port == "" {
		t.Fatal("listener did not publish its port")
	}
	dial["dial"] = net.JoinHostPort(bPeer, port)
	a, _ := startHost(t, host, bin, "alpha", []object{wire(dial)})
	waitEcho := func(want bool) { t.Helper(); waitRPC(t, host, a, "witness", want) }
	waitEcho(true)
	remove := func(path string) {
		t.Helper()
		if out, err := callHost(t, host, path, "rutis/loader.remove", `"wire"`); err != nil {
			t.Fatalf("remove: %v %s", err, out)
		}
	}
	create := func(path string, cfg object) {
		t.Helper()
		row, err := json.Marshal(wire(cfg))
		if err != nil {
			t.Fatal(err)
		}
		if out, err := callHost(t, host, path, "rutis/loader.create", string(row)); err != nil {
			t.Fatalf("create: %v %s", err, out)
		}
	}
	remove(a)
	waitEcho(false)
	create(a, dial)
	waitEcho(true)
	// Keep the dialing row running while replacing the listener.
	remove(b)
	waitEcho(false)
	listen["listen"] = ":" + port
	listen["allowPeer"] = "unlisted.test.ts.net"
	create(b, listen)
	rejected := false
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		data, _ := os.ReadFile(log)
		if strings.Contains(string(data), "peer-not-allowed") {
			rejected = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !rejected {
		t.Fatal("listener did not report an unlisted peer")
	}
	waitEcho(false)
	remove(b)
	listen["allowPeer"] = aPeer
	create(b, listen)
	waitEcho(true)
}

// Real WhoIs, tag membership and transport, with an echo consumer that owns
// each accepted stream independently (as an embedding application would).
func exerciseSameNodeStreams(t *testing.T, control *testcontrol.Server) {
	openNode := func(name string) *tailnet {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		n, err := openNetwork(ctx, &embeddedNode{Hostname: name, StateDir: t.TempDir()}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.close() })
		return n
	}
	server := openNode("multi-server")
	client := openNode("multi-client")
	const tag = "tag:multi-client"
	var clientID tailcfg.StableNodeID
	for _, peer := range control.AllNodes() {
		if peer.Hostinfo.Hostname() == "multi-client" {
			clientID = peer.StableID
			peer.Tags = []string{tag}
			control.UpdateNode(peer)
		}
	}
	var ip netip.Addr
	for deadline := time.Now().Add(20 * time.Second); ; {
		s, err := server.status(t.Context())
		if err == nil && taggedPeers(s, tag).peer(clientID).cause == nil {
			ip = s.TailscaleIPs[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client's tag did not reach server")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, mode := range []string{"allowPeer", "allowTag"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			server.life = lifecycle.New()
			server.independent, server.tagged = true, mode == "allowTag"
			ln, err := server.bindListener(ctx, ip.String(), defaultPort, []netip.Addr{ip})
			if err != nil {
				t.Fatal(err)
			}
			opened := make(chan struct{}, 1)
			sessions := streamEchoService(opened)
			done := make(chan struct{})
			go func() {
				defer close(done)
				if server.tagged {
					server.runTagged(ctx, sessions, tag, defaultPort, ln)
				} else {
					server.accept(ctx, sessions, ln, "multi-client")
				}
			}()
			defer func() { cancel(); <-done }()
			dial := func() net.Conn {
				t.Helper()
				c, err := client.dialIP(ctx, ip.String(), defaultPort)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.Close() })
				select {
				case <-opened:
				case <-ctx.Done():
					t.Fatal("listener did not admit client", ctx.Err())
				}
				return c
			}
			first := dial()
			checkStreamEcho(t, first, 'a')
			dial().Close()
			checkStreamEcho(t, first, 'b')
			second := dial()
			checkStreamEcho(t, second, 'c')
			checkStreamEcho(t, first, 'd')
			second.Close()
			checkStreamEcho(t, first, 'e')
		})
	}
}

func exerciseListenerReadiness(t *testing.T, host, bin string, control *testcontrol.Server) {
	const hostname = "readiness-node"
	path, _ := startHost(t, host, bin, hostname, []object{wire(object{
		"listen": ":7443", "allowPeer": "some-client", "readinessService": "tailnet-health",
		"tsnet": object{"hostname": hostname, "stateDir": t.TempDir()},
	})})
	wait := func(want readinessSnapshot) {
		t.Helper()
		var out string
		var err error
		for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); {
			out, err = callHost(t, host, path, "tailnet-health.status")
			var got readinessSnapshot
			if err == nil && json.Unmarshal([]byte(out), &got) == nil && got == want {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("want listener %+v, last status %s (%v)", want, out, err)
	}
	ready := readinessSnapshot{State: "ready"}
	wait(ready)
	for _, node := range control.AllNodes() {
		if node.Hostinfo.Hostname() != hostname {
			continue
		}
		// Keep the same mounted row, server and bound listener throughout.
		node.KeyExpiry = time.Now().Add(-time.Minute)
		control.UpdateNode(node)
		wait(readinessSnapshot{State: "unavailable", Reason: "node-key-expired"})
		node.KeyExpiry = time.Now().Add(time.Hour)
		control.UpdateNode(node)
		wait(ready)
		return
	}
	t.Fatal("listener node never enrolled")
}

func waitRPC(t *testing.T, host, path, service string, want bool) {
	t.Helper()
	var out string
	var err error
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); {
		out, err = callHost(t, host, path, service+".echo", `"tailnet"`)
		if want && err == nil && out == `"tailnet"` || !want && err != nil && strings.Contains(out, "no row provides") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("remote %s available=%t: %v %s", service, want, err, out)
}

func exerciseDiscovery(t *testing.T, host, bin string, control *testcontrol.Server) {
	const workerTag, controllerTag = "tag:rutis-worker", "tag:rutis-controller"
	startLeaf := func(id, service string, ipv6Only bool) string {
		t.Helper()
		opts := &embeddedNode{Hostname: id, StateDir: t.TempDir()}
		cfg := object{"allowTag": controllerTag, "tsnet": opts}
		if ipv6Only {
			// Enroll once to learn the IPv6 address assigned by test control.
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			n, err := openNetwork(ctx, opts, nil)
			if err != nil {
				t.Fatal(err)
			}
			status, err := n.status(ctx)
			closeErr := n.close()
			if err != nil || closeErr != nil {
				t.Fatalf("pre-enroll leaf: status=%v close=%v", err, closeErr)
			}
			for _, addr := range status.TailscaleIPs {
				if addr.Is6() {
					cfg["listen"] = netip.AddrPortFrom(addr, defaultPort).String()
					break
				}
			}
			if cfg["listen"] == nil || !status.TailscaleIPs[0].Is4() {
				t.Fatal("expected dual-stack leaf with IPv4 first for the fallback test")
			}
		}
		_, log := startHost(t, host, bin, id, []object{
			wire(cfg),
			{"id": "echo", "name": "go:tailnet-probe", "config": object{"service": service}},
		})
		return log
	}
	node := func(hostname string) *tailcfg.Node {
		t.Helper()
		for deadline := time.Now().Add(35 * time.Second); time.Now().Before(deadline); {
			for _, p := range control.AllNodes() {
				if p.Hostinfo.Hostname() == hostname {
					return p
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("node %s did not enroll", hostname)
		return nil
	}
	tag := func(hostname, tag string) {
		t.Helper()
		p := node(hostname)
		p.Tags = []string{tag}
		control.UpdateNode(p)
	}
	controller, _ := startHost(t, host, bin, "controller", []object{})
	logOne := startLeaf("worker-one", "one", true)
	logTwo := startLeaf("worker-two", "two", false)
	tag("worker-one", workerTag)
	tag("worker-two", workerTag)
	wait := func(service string, want bool) { t.Helper(); waitRPC(t, host, controller, service, want) }
	wait("one", false)
	discovery, err := json.Marshal(object{
		"id": "leaves", "name": "go:link-tailscale",
		"config": object{"discover": object{"tag": workerTag}, "tsnet": object{"hostname": "controller", "stateDir": t.TempDir()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	loader := func(method string, args ...string) string {
		t.Helper()
		out, err := callHost(t, host, controller, "rutis/loader."+method, args...)
		if err != nil {
			t.Fatalf("loader.%s: %v %s", method, err, out)
		}
		return out
	}
	id := loader("create", string(discovery))
	if id != `"leaves"` {
		t.Fatalf("create returned %s, want the configured row ID", id)
	}
	checkStatus := func(running bool) {
		t.Helper()
		var snapshot struct{ Rows []struct{ ID, State string } }
		if err := json.Unmarshal([]byte(loader("status")), &snapshot); err != nil {
			t.Fatal(err)
		}
		for _, row := range snapshot.Rows {
			if row.ID == "leaves" {
				if !running || row.State != "running" {
					t.Fatalf("unexpected discovery row %+v, want running=%t", row, running)
				}
				return
			}
		}
		if running {
			t.Fatal("discovery row missing from loader.status")
		}
	}
	// Discovery alone cannot admit a controller without an approved tag.
	for _, path := range []string{logOne, logTwo} {
		for deadline := time.Now().Add(40 * time.Second); ; {
			data, _ := os.ReadFile(path)
			if strings.Contains(string(data), "peer-not-allowed") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("untagged controller never reached admission")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	wait("one", false)
	checkStatus(true)
	tag("controller", controllerTag)
	wait("one", true)
	wait("two", true)
	loader("reload", id)
	wait("one", true)
	wait("two", true)
	checkStatus(true)
	connections := func() int {
		t.Helper()
		data, err := os.ReadFile(logOne)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(data), "link/tailscale connected ")
	}
	beforeRename := connections()
	worker := node("worker-one")
	worker.Name = "renamed.test.ts.net."
	control.UpdateNode(worker)
	tag("worker-two", "tag:retired")
	wait("two", false)
	wait("one", true)
	if connections() != beforeRename {
		t.Fatal("renaming the worker replaced its connection")
	}
	tag("worker-two", workerTag)
	wait("two", true)
	// Only the listeners see their inbound peer lose its required tag.
	tag("controller", "tag:retired")
	wait("one", false)
	wait("two", false)
	tag("controller", controllerTag)
	wait("one", true)
	wait("two", true)
	// Withdraw just one visible node from the controller's map.
	hostKey := node("controller").Key
	leaf := node("worker-two")
	if !control.AddRawMapResponse(hostKey, &tailcfg.MapResponse{PeersRemoved: []tailcfg.NodeID{leaf.ID}}) {
		t.Fatal("controller is disconnected from control")
	}
	wait("two", false)
	wait("one", true)
	if !control.AddRawMapResponse(hostKey, &tailcfg.MapResponse{PeersChanged: []*tailcfg.Node{leaf}}) {
		t.Fatal("could not restore worker in controller's map")
	}
	wait("two", true)
	loader("remove", id)
	wait("one", false)
	wait("two", false)
	checkStatus(false)
}

func TestDiscoveryWaitsForSystemDaemon(t *testing.T) {
	const tag = "tag:worker"
	starting, ready, discovered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	sawStarting := sync.OnceFunc(func() { close(starting) })
	sawLeaf := sync.OnceFunc(func() { close(discovered) })
	client := testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/localapi/v0/watch-ipn-bus":
			state := ipn.Running
			serveTestNotification(w, r, ready, ipn.Notify{State: &state})
		case "/localapi/v0/status":
			select {
			case <-ready:
				tags := views.SliceOf([]string{tag})
				leaf := &ipnstate.PeerStatus{ID: "leaf", InNetworkMap: true, Tags: &tags, TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.2")}}
				serveTestStatus(w, leaf)
			default:
				json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Starting"})
				sawStarting()
			}
		case "/localapi/v0/whois":
			if r.URL.Query().Get("addr") == "100.64.0.2:7443" {
				sawLeaf()
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})
	previous := systemAPI
	systemAPI = client
	t.Cleanup(func() { systemAPI = previous })
	rutistest.Load(t, Plugin, config{Discover: &discovery{Tag: tag}}, nil)
	select {
	case <-starting:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery did not check the starting daemon")
	}
	close(ready)
	select {
	case <-discovered:
	case <-time.After(5 * time.Second):
		t.Fatal("discovery missed the daemon's transition to Running")
	}
}

func TestFixedRowsWaitForSystemDaemon(t *testing.T) {
	for _, mode := range []string{"dial", "allowPeer", "allowTag", "unload"} {
		t.Run(mode, func(t *testing.T) {
			starting, ready, verified := make(chan struct{}), make(chan struct{}), make(chan struct{})
			sawStarting := sync.OnceFunc(func() { close(starting) })
			sawWhoIs := sync.OnceFunc(func() { close(verified) })
			ip := netip.MustParseAddr("127.0.0.1")
			client := testLocalAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/localapi/v0/status":
					select {
					case <-ready:
						self := &ipnstate.PeerStatus{ID: "host", TailscaleIPs: []netip.Addr{ip}}
						json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Running", Self: self, TailscaleIPs: self.TailscaleIPs})
					default:
						json.NewEncoder(w).Encode(ipnstate.Status{BackendState: "Starting"})
						sawStarting()
					}
				case "/localapi/v0/whois":
					sawWhoIs()
					http.NotFound(w, r)
				default:
					http.NotFound(w, r)
				}
			})
			old := systemAPI
			systemAPI = client
			t.Cleanup(func() { systemAPI = old })
			probe, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := probe.Addr().String()
			probe.Close()
			cfg := config{Listen: addr, AllowPeer: "worker"}
			switch mode {
			case "allowTag":
				cfg = config{Listen: addr, AllowTag: "tag:worker"}
			case "dial":
				cfg = config{Dial: addr}
			}
			loaded := rutistest.Load(t, Plugin, cfg, nil)
			select {
			case <-starting:
			case <-time.After(5 * time.Second):
				t.Fatal("no status request")
			}
			if mode == "unload" {
				done := make(chan struct{})
				go func() { loaded.Unload(); close(done) }()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatal("unload blocked waiting for daemon")
				}
				return
			}
			close(ready)
			if mode == "dial" {
				select {
				case <-verified:
				case <-time.After(5 * time.Second):
					t.Fatal("dial never reached peer verification")
				}
				return
			}
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
				conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
				if err == nil {
					conn.Close()
					return
				}
				time.Sleep(25 * time.Millisecond)
			}
			t.Fatal("listener did not bind after the daemon became ready")
		})
	}
}
