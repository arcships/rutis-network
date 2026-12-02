package rcp

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
)

// Both sides install real services. Each initiates a 17 MiB echo and verifies the
// exact result and invocation count before either host is allowed to unload.
func TestRCPHostMatrix(t *testing.T) {
	cp := os.Getenv("RCP_HOST_KOTLIN_CLASSPATH")
	if cp == "" && os.Getenv("RCP_SIMULATOR_PEER") == "" {
		t.Skip("use make integration-rcp-host-matrix")
	}
	host := os.Getenv("RUTIS_HOST")
	if host == "" {
		t.Fatal("RUTIS_HOST missing")
	}
	bin := buildHostPlugins(t)
	for _, pair := range [][2]string{{"kotlin", "go"}, {"swift", "go"}, {"swift", "kotlin"}} {
		for _, path := range []string{"direct", "relay"} {
			t.Run(pair[0]+"-"+pair[1]+"/"+path, func(t *testing.T) {
				runHostPair(t, cp, host, bin, pair, path, false, nil)
			})
		}
	}
}

type hostPairRoute struct {
	client, daemon Credentials
	listen         string
}

func newHostPairRoute(t *testing.T, path, id string, goPeer bool) hostPairRoute {
	t.Helper()
	client, daemon := credentials(t)
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	client.PrivateKey, daemon.PeerKey = key.Bytes(), key.PublicKey().Bytes()
	client.Binding, daemon.Binding = []byte(id), []byte(id)
	listen := ""
	if path == "relay" {
		// The device probes use a 10-second heartbeat and tolerate three missed beats.
		// Give a slow receiver the same write budget as the endpoints.
		relay := testRelayWithWriteTimeout(t, daemon.PeerKey, daemon.Binding, 30*time.Second)
		client.Address = relay.url + "/client?ticket=test-private-ticket"
		daemon.Address = relay.url + "/daemon?ticket=test-private-ticket"
	} else if goPeer {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listen = "ws://" + l.Addr().String() + "/pair"
		l.Close()
		client.Address = listen
	}
	return hostPairRoute{client, daemon, listen}
}

// The issuer retains this public grant binding and the last observed cursor across process exit.
type revokedHostRow struct {
	Instance string `json:"instance"`
	Sequence uint64 `json:"sequence"`
	PID      int    `json:"pid"`
	Binding  []byte `json:"binding"`
}

func runHostPair(t *testing.T, cp, host, bin string, pair [2]string, path string, siblings bool, restart *revokedHostRow) *revokedHostRow {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("/tmp", "rcp-sdk-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	type proc struct {
		done chan struct{}
		err  error
		log  string
	}
	var peers []*proc
	start := func(cmd *exec.Cmd) *proc {
		p := &proc{done: make(chan struct{})}
		p.log = filepath.Join(dir, fmt.Sprintf("process-%d.log", len(peers)))
		file, err := os.Create(p.log)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		cmd.Stdout = file
		cmd.Stderr = file
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { p.err = cmd.Wait(); close(p.done) }()
		peers = append(peers, p)
		return p
	}
	defer func() {
		if t.Failed() {
			for _, lang := range pair {
				var stages []string
				for _, stage := range []string{"connected", "installed", "done"} {
					if _, err := os.Stat(filepath.Join(dir, lang+"."+stage)); err == nil {
						stages = append(stages, stage)
					}
				}
				if lang != "go" {
					t.Logf("%s completed stages: %v", lang, stages)
				}
			}
		}
		cancel()
		for _, p := range peers {
			<-p.done
			if t.Failed() {
				b, _ := os.ReadFile(p.log)
				t.Log(string(b))
			}
		}
	}()
	wait := func(ready func() bool) {
		t.Helper()
		for !ready() {
			for _, p := range peers {
				select {
				case <-p.done:
					t.Fatalf("peer exited early: %v", p.err)
				default:
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(40 * time.Millisecond):
			}
		}
	}
	// The standalone matrix covers large transfers. Bound peak memory when one
	// simulator process hosts both rows for the lifecycle checks.
	smallProbe := restart != nil || (siblings && os.Getenv("RCP_SIMULATOR_PEER") != "")
	fixture := func(home, lang, id, other, service, mode string, c Credentials) string {
		file := filepath.Join(home, lang+".json")
		writeJSON(t, file, struct {
			mobileFixture
			Peer        string          `json:"peer"`
			ID          string          `json:"id"`
			PeerService string          `json:"peerService"`
			Isolation   bool            `json:"isolation,omitempty"`
			Restart     *revokedHostRow `json:"restart,omitempty"`
		}{mobileFixture{Credentials: c, Mode: mode, Ready: home}, other, id, service, smallProbe, restart})
		return file
	}
	mobile := func(lang string, files ...string) *proc {
		var cmd *exec.Cmd
		if runner := os.Getenv("RCP_SIMULATOR_PEER"); runner != "" {
			cmd = exec.CommandContext(ctx, runner, lang)
			cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
			cmd.WaitDelay = 10 * time.Second
		} else if lang == "kotlin" {
			cmd = exec.CommandContext(ctx, "java", "-Xmx2g", "-cp", cp, "arcships.rcp.host.HostPeerKt")
		} else {
			cmd = exec.CommandContext(ctx, "swift", "test", "-c", "release", "--skip-build", "--filter", "InteropTests.testHostPeer")
			cmd.Dir = os.Getenv("RCP_SWIFT_HOST")
			if cmd.Dir == "" {
				cmd.Dir = "swift-host"
			}
		}
		if siblings && lang == "swift" && os.Getenv("RCP_SIMULATOR_PEER") == "" {
			cmd = exec.CommandContext(ctx, "xcrun", "xctest", "-XCTest", "RutisRCPHostTests.InteropTests/testHostPeer", os.Getenv("RCP_XCTEST_BUNDLE"))
		}
		cmd.Env = append(os.Environ(), "RCP_FIXTURE="+files[0])
		if len(files) == 2 {
			cmd.Env = append(cmd.Env, "RCP_SIBLING_FIXTURE="+files[1])
		}
		return start(cmd)
	}
	var baseline lifecycle.Cursor
	var mobilePeers []*proc
	config := filepath.Join(dir, "rutis.json")
	var goHost *exec.Cmd
	snapshot := func(after lifecycle.Cursor) (lifecycle.Batch, error) {
		arg, err := json.Marshal(after)
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.CommandContext(ctx, host, "call", "--config", config, "record.snapshot", string(arg)).CombinedOutput()
		var batch lifecycle.Batch
		if err != nil {
			return batch, fmt.Errorf("record.snapshot: %w: %.500s", err, out)
		}
		err = json.Unmarshal(out, &batch)
		return batch, err
	}
	checkAttachments := func(after lifecycle.Cursor, want int) lifecycle.Cursor {
		t.Helper()
		batch, err := snapshot(after)
		if err != nil || batch.Gap || batch.Cursor.Instance != after.Instance || batch.Ended {
			t.Fatalf("Go lifecycle history unavailable: %+v (%v)", batch, err)
		}
		count := 0
		for _, event := range batch.Events {
			if event.Stage == "attached" {
				count++
			}
		}
		if count != want {
			t.Fatalf("Go attachments: got %d, want %d; events: %+v", count, want, batch.Events)
		}
		return batch.Cursor
	}

	// One addressable row per device, all on the same Go host.
	type device struct {
		home, id, service, driver string
		route                     hostPairRoute
	}
	var devices []device
	if pair[1] == "go" {
		suffixes := []string{""}
		grantName := "grant"
		if siblings {
			suffixes = []string{"-a", "-b"}
		} else if restart != nil {
			suffixes = []string{"-a"}
			grantName = "replacement"
		}
		type obj = map[string]any
		var rows []obj
		for _, suffix := range suffixes {
			home := dir
			if siblings {
				home = filepath.Join(dir, "device"+suffix)
				if err := os.Mkdir(home, 0700); err != nil {
					t.Fatal(err)
				}
			}
			d := device{home: home, id: pair[0] + suffix, service: "go" + suffix, driver: "driver" + suffix,
				route: newHostPairRoute(t, path, grantName+suffix, true)}
			devices = append(devices, d)
			grant := filepath.Join(home, "daemon.json")
			writeJSON(t, grant, d.route.daemon)
			link := obj{"linkId": d.id, "credentialFile": grant, "heartbeatMs": 10000}
			if d.route.listen != "" {
				link["listen"] = d.route.listen
			}
			linkRow := obj{"id": "link" + suffix, "name": "go:link-rcp", "config": link}
			if restart != nil {
				link["lifecycleService"] = "device-life"
				isolate := obj{"device-life": "private"}
				linkRow["isolate"] = isolate
				rows = append(rows, obj{"id": "manager", "name": "go:rcp-test-manager", "isolate": isolate, "inject": []string{"device-life"}})
			}
			rows = append(rows,
				linkRow,
				obj{"id": "probe" + suffix, "name": "go:rcp-witness", "config": obj{"service": d.service}},
				obj{"id": "caller" + suffix, "name": "go:rcp-test-caller", "inject": []string{d.id}, "config": obj{"service": d.id, "driver": d.driver}})
		}
		writeJSON(t, config, obj{"id": "go", "runtimes": obj{"go": obj{"dir": bin}}, "rows": rows})
		goHost = exec.CommandContext(ctx, host, "run", "--watch-config", config)
		start(goHost)
		var fixtures []string
		for _, d := range devices {
			if d.route.listen != "" {
				wait(func() bool {
					conn, err := net.DialTimeout("tcp", strings.TrimSuffix(strings.TrimPrefix(d.route.listen, "ws://"), "/pair"), 100*time.Millisecond)
					if err != nil {
						return false
					}
					conn.Close()
					return true
				})
			}
			fixtures = append(fixtures, fixture(d.home, pair[0], d.id, "go", d.service, "dial", d.route.client))
		}
		if restart != nil {
			// Observe this deployment before the restarted mobile app can dial.
			wait(func() bool {
				initial, err := snapshot(lifecycle.Cursor{})
				if err != nil {
					return false
				}
				baseline = initial.Cursor
				return baseline.Instance != ""
			})
		}
		if os.Getenv("RCP_SIMULATOR_PEER") != "" {
			// One instrumentation/XCTest process holds both independent rows.
			mobilePeers = append(mobilePeers, mobile(pair[0], fixtures...))
		} else {
			for _, file := range fixtures {
				mobilePeers = append(mobilePeers, mobile(pair[0], file))
			}
		}
	} else {
		route := newHostPairRoute(t, path, "grant", false)
		mode := "dial"
		if path == "direct" {
			mode = "listen"
		}
		mobilePeers = append(mobilePeers, mobile(pair[1], fixture(dir, pair[1], pair[1], pair[0], pair[0], mode, route.daemon)))
		if path == "direct" {
			wait(func() bool {
				b, _ := os.ReadFile(filepath.Join(dir, "address"))
				route.client.Address = string(b)
				return route.client.Address != ""
			})
		}
		mobilePeers = append(mobilePeers, mobile(pair[0], fixture(dir, pair[0], pair[0], pair[1], pair[1], "dial", route.client)))
	}
	mark := func(home, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	stopMobile := func() {
		t.Helper()
		if len(devices) == 0 {
			mark(dir, "stop")
		}
		for _, d := range devices {
			mark(d.home, "stop")
		}
		for _, p := range mobilePeers {
			select {
			case <-p.done:
				if p.err != nil {
					t.Fatalf("SDK unload: %v", p.err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	marked := func(home, name string) bool {
		_, err := os.Stat(filepath.Join(home, name))
		return err == nil
	}
	var receipt *revokedHostRow
	if goHost == nil {
		wait(func() bool { return marked(dir, pair[0]+".done") })
		mark(dir, "turn")
		wait(func() bool { return marked(dir, pair[1]+".done") })
	} else {
		call := func(method string) ([]byte, error) {
			return exec.CommandContext(ctx, host, "call", "--config", config, method).CombinedOutput()
		}
		for _, d := range devices {
			if restart != nil {
				wait(func() bool { return marked(d.home, "denied") })
				data, err := os.ReadFile(filepath.Join(d.home, "denied"))
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(string(data))
				if err != nil || pid <= 0 || pid == restart.PID {
					t.Fatalf("expected a new %s process, got %q after PID %d", pair[0], data, restart.PID)
				}
				t.Logf("%s host PID %d -> %d: old cursor gap, no active connection, withdrawn grant attachments=0", pair[0], restart.PID, pid)
				out, err := call(d.driver + ".ready")
				if err == nil || !strings.Contains(string(out), "no row provides "+d.driver) {
					t.Fatalf("withdrawn grant mounted on Go: %s (%v)", out, err)
				}
				baseline = checkAttachments(baseline, 0)
				mark(d.home, "reissue")
			}
			wait(func() bool { return marked(d.home, pair[0]+".done") })
			wait(func() bool {
				b, err := call(d.driver + ".ready")
				return err == nil && strings.TrimSpace(string(b)) == "true"
			})
			method := ".check"
			if smallProbe {
				method = ".ping"
			}
			b, err := call(d.driver + method)
			if err != nil || strings.TrimSpace(string(b)) != "true" {
				t.Fatalf("Go RPC %s: %v: %.500s", d.id, err, b)
			}
			if restart != nil {
				checkAttachments(baseline, 1)
				t.Logf("%s and Go each observed zero withdrawn-grant attachments and one replacement-grant attachment; bidirectional RPC passed", pair[0])
			}
		}
		if siblings {
			a, b := devices[0], devices[1]
			mark(a.home, "revoke-A")
			wait(func() bool { return marked(a.home, "A-ended") })
			data, err := os.ReadFile(filepath.Join(a.home, "A-ended"))
			receipt = new(revokedHostRow)
			if err != nil || json.Unmarshal(data, receipt) != nil || receipt.PID <= 0 || receipt.Instance == "" || receipt.Sequence == 0 || string(receipt.Binding) != string(a.route.client.Binding) {
				t.Fatal("missing process, cursor or grant binding after revocation")
			}
			// Wait until the common host has unmounted A before checking B's saved handle.
			wait(func() bool {
				out, err := call(a.driver + ".ready")
				return err != nil && strings.Contains(string(out), "no row provides "+a.driver)
			})
			mark(b.home, "check-B")
			wait(func() bool { return marked(b.home, "B-passed") })
			out, err := call(b.driver + ".ping")
			if err != nil || strings.TrimSpace(string(out)) != "true" {
				t.Fatalf("Go sibling RPC: %v: %.500s", err, out)
			}
		}
	}
	stopMobile()
	if goHost != nil {
		goHost.Process.Signal(os.Interrupt)
		p := peers[0]
		select {
		case <-p.done:
			if p.err != nil {
				t.Fatal(p.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	return receipt
}

func buildHostPlugins(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	for name, src := range map[string]string{"link-rcp": "./cmd/link-rcp", "rcp-witness": "./testdata/witness"} {
		if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, name), src).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v: %s", name, err, out)
		}
	}
	return bin
}

func TestMobileHostRevokeKeepsSiblingOnline(t *testing.T) {
	if os.Getenv("RCP_SIMULATOR_PEER") == "" && (os.Getenv("RCP_XCTEST_BUNDLE") == "" || os.Getenv("RCP_HOST_KOTLIN_CLASSPATH") == "") {
		t.Skip("run the desktop or simulator host matrix")
	}
	if os.Getenv("RUTIS_HOST") == "" {
		t.Fatal("RUTIS_HOST missing")
	}
	bin := buildHostPlugins(t)
	for _, lang := range []string{"kotlin", "swift"} {
		for _, path := range []string{"direct", "relay"} {
			t.Run(lang+"/"+path, func(t *testing.T) {
				cp, host, pair := os.Getenv("RCP_HOST_KOTLIN_CLASSPATH"), os.Getenv("RUTIS_HOST"), [2]string{lang, "go"}
				previous := runHostPair(t, cp, host, bin, pair, path, true, nil)
				runHostPair(t, cp, host, bin, pair, path, false, previous)
			})
		}
	}
}
