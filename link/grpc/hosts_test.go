package grpclink

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/grpc/wire"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func testIdentities(t *testing.T) (Identity, Identity, Identity) {
	t.Helper()
	issue := testIssuer(t)
	return issue("cloud.test", x509.ExtKeyUsageServerAuth), issue("device.test", x509.ExtKeyUsageClientAuth), issue("other.test", x509.ExtKeyUsageClientAuth)
}

func testIssuer(t *testing.T) func(string, x509.ExtKeyUsage) Identity {
	t.Helper()
	dir := t.TempDir()
	write := func(name, kind string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	key := func() *ecdsa.PrivateKey {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		return k
	}
	caKey := key()
	template := func(n int64) *x509.Certificate {
		return &x509.Certificate{SerialNumber: big.NewInt(n), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	}
	ca := template(1)
	ca.Subject = pkix.Name{CommonName: "test-root"}
	ca.IsCA = true
	ca.BasicConstraintsValid = true
	ca.KeyUsage = x509.KeyUsageCertSign
	cert := func(c *x509.Certificate, k *ecdsa.PrivateKey) []byte {
		b, e := x509.CreateCertificate(rand.Reader, c, ca, k.Public(), caKey)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	root := write("ca.pem", "CERTIFICATE", cert(ca, caKey))
	serial := int64(1)
	return func(name string, usage x509.ExtKeyUsage) Identity {
		serial++
		c := template(serial)
		c.DNSNames = []string{name}
		c.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		c.KeyUsage = x509.KeyUsageDigitalSignature
		k := key()
		der, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return Identity{CAFile: root, CertFile: write(name+".crt", "CERTIFICATE", cert(c, k)), KeyFile: write(name+".key", "EC PRIVATE KEY", der)}
	}
}

func testConn(t *testing.T, address string, id Identity) *grpc.ClientConn {
	t.Helper()
	cfg, err := id.TLSConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerName = "cloud.test"
	cc, err := grpc.NewClient("passthrough:///"+address, grpc.WithTransportCredentials(credentials.NewTLS(cfg)), grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(MaxWireSize), grpc.MaxCallRecvMsgSize(MaxWireSize)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	return cc
}

func TestEmbeddedCloudService(t *testing.T) {
	if testing.Short() {
		t.Skip("rutis-host integration")
	}
	host := os.Getenv("RUTIS_HOST")
	if host == "" || runtime.GOOS == "windows" {
		t.Skip("requires RUTIS_HOST 0.23 and Unix control sockets")
	}
	dir := t.TempDir()
	for _, binary := range []struct{ project, name, src string }{
		{"cloud", "cloud-service", "./example/cloud"},
		{"device", "link-grpc", "./cmd/link-grpc"},
		{"device", "device", "./example/device"},
		{"device", "fixture-identity", "./test/worker"},
	} {
		path := filepath.Join(dir, binary.project, "plugins", "go", binary.name)
		if out, err := exec.Command("go", "build", "-o", path, binary.src).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v %s", binary.name, err, out)
		}
	}
	server, client, other := testIdentities(t)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	type obj = map[string]any
	exampleRows := func(name, addressField string, id Identity) []obj {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("example", name, "rutis.json"))
		if err != nil {
			t.Fatal(err)
		}
		var project struct{ Rows []obj }
		if err := json.Unmarshal(data, &project); err != nil {
			t.Fatal(err)
		}
		cfg := project.Rows[0]["config"].(obj)
		cfg[addressField] = addr
		cfg["caFile"], cfg["certFile"], cfg["keyFile"] = id.CAFile, id.CertFile, id.KeyFile
		return project.Rows
	}
	t.Run("credential configuration schema", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			config obj
			valid  bool
		}{
			{"host TLS", obj{"tlsService": "tls"}, true},
			{"files with host bearer", obj{"caFile": "roots.pem", "credentialService": "tokens"}, true},
			{"TLS files", obj{"caFile": "roots.pem", "certFile": "device.pem", "keyFile": "device.key"}, true},
			{"cloud host bearer", obj{"tlsService": "tls", "credentialService": "tokens", "cloud": obj{"pair": "p", "target": "t"}}, true},
			{"mixed TLS", obj{"tlsService": "tls", "caFile": "roots.pem", "credentialService": "tokens"}, false},
			{"mixed cloud bearer", obj{"tlsService": "tls", "credentialService": "tokens", "cloud": obj{"pair": "p", "target": "t", "bearerFile": "token"}}, false},
			{"plaintext with provider", obj{"plaintext": true, "tlsService": "tls"}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tc.config["address"] = addr
				path := writeHostManifest(t, dir, "device", obj{"id": "link", "name": "go:link-grpc", "config": tc.config})
				out, err := exec.CommandContext(t.Context(), host, "check", path).CombinedOutput()
				// The 0.23 offline checker validates config, then can report the
				// built-in sessions service as missing. It is provided at runtime.
				accepted := err == nil || strings.Contains(string(out), "link (go:link-grpc): cannot run: nothing provides rutis/sessions\n")
				if accepted != tc.valid || (!tc.valid && !strings.Contains(string(out), "link (go:link-grpc): cannot run: config")) {
					t.Fatalf("check: %v: %s", err, out)
				}
			})
		}
	})
	cloudRows := exampleRows("cloud", "listen", server)
	app, embedded := cloudRows[0], cloudRows[1]
	manifest := func(id string, rows ...obj) string { return writeHostManifest(t, dir, id, rows...) }
	start := func(path string) func() { return startHost(t, host, dir, path) }
	cloudPath := manifest("cloud", app, embedded)
	stopCloud := start(cloudPath)
	devicePath := manifest("device", exampleRows("device", "address", client)...)
	start(devicePath)
	call := func() (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, host, "call", "--config", devicePath, "device.submit", `"build"`).CombinedOutput()
		return strings.TrimSpace(string(b)), err
	}
	wait := func(available bool) string {
		t.Helper()
		var out string
		var err error
		for until := time.Now().Add(15 * time.Second); time.Now().Before(until); {
			out, err = call()
			if available && err == nil {
				var r struct{ ID, Progress string }
				if err := json.Unmarshal([]byte(out), &r); err != nil || r.ID == "" || r.Progress != r.ID+" queued" {
					t.Fatalf("missing reverse callback: %s", out)
				}
				return r.ID
			}
			if !available && err != nil && strings.Contains(out, "no row provides") {
				return ""
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("available=%v: %s (%v)", available, out, err)
		return ""
	}
	if id := wait(true); id != "job-1" {
		t.Fatalf("first job %s", id)
	}
	probe := testConn(t, addr, other)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	stream, err := wire.NewLinkClient(probe).Tunnel(ctx)
	if err == nil {
		_, err = stream.Recv()
	}
	cancel()
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("foreign device: %v", err)
	}

	// Remove only the cloud plugin. The health RPC and in-process scheduler
	// survive, and the same device row reconnects when the plugin is rebound.
	manifest("cloud", app)
	wait(false)
	ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
	health, err := healthpb.NewHealthClient(probe).Check(ctx, &healthpb.HealthCheckRequest{})
	cancel()
	if err != nil || health.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		t.Fatalf("application health: %v %v", health, err)
	}
	manifest("cloud", app, embedded)
	if id := wait(true); id == "job-1" {
		t.Fatal("detaching the plugin restarted the application")
	}

	stopCloud()
	wait(false)
	start(cloudPath)
	if id := wait(true); id != "job-1" {
		t.Fatalf("fresh cloud process returned %s", id)
	}
	// Replace the file-backed device row with the same mTLS identity delivered by the host.
	rows := exampleRows("device", "address", client)
	cfg := rows[0]["config"].(obj)
	pem := map[string][]byte{}
	for name, field := range map[string]string{"ca": "caFile", "cert": "certFile", "key": "keyFile"} {
		data, err := os.ReadFile(cfg[field].(string))
		if err != nil {
			t.Fatal(err)
		}
		pem[name] = data
		delete(cfg, field)
	}
	manifest("device", rows[1])
	wait(false)
	cfg["tlsService"] = "identity"
	scope := obj{"identity": "device-local"}
	rows[0]["isolate"], rows[0]["inject"] = scope, []string{"identity"}
	provider := obj{"id": "creds", "name": "go:fixture-identity", "isolate": scope, "config": obj{"address": addr, "pem": pem}}
	manifest("device", append(rows, provider)...)
	wait(true)

}

func writeHostManifest(t *testing.T, dir, id string, rows ...map[string]any) string {
	t.Helper()
	type obj = map[string]any
	home := filepath.Join(dir, id)
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(obj{"id": id, "runtimes": obj{"go": obj{"dir": "./plugins/go"}}, "rows": rows})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "rutis.json")
	if err := os.WriteFile(path+".new", data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	return path
}
func startHost(t *testing.T, host, dir, path string) func() {
	t.Helper()
	log, err := os.CreateTemp(dir, "host-*.log")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(host, "run", "--watch-config", path)
	cmd.Dir = dir
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cmd.Process.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("host %s exited with %v", path, err)
			}
		// rutis-host gives row cleanup 10 seconds before reaping runtime processes.
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-done
			t.Error("host shutdown timed out")
		}
		log.Close()
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			b, _ := os.ReadFile(log.Name())
			t.Log(string(b))
		}
	})
	return stop
}
