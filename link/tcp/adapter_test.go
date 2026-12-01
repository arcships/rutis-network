package tcp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/arcships/rutis-network/link/lifecycle"
	"io"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func testTLSConfigs(t *testing.T) (server, client *tls.Config) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	identity := []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}
	return &tls.Config{Certificates: identity, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert},
		&tls.Config{Certificates: identity, RootCAs: roots, ServerName: "example.com"}
}

func TestAdmitTLSRequiresMutualTLSConfiguration(t *testing.T) {
	server, _ := testTLSConfigs(t)
	server.ClientAuth = tls.NoClientCert
	local, peer := net.Pipe()
	defer peer.Close()
	if conn, err := AdmitTLS(t.Context(), local, server); conn != nil || !errors.Is(err, errCredentials) {
		t.Fatalf("expected invalid credentials, got %v, %v", conn, err)
	}
	peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("expected stream closure, got %v", err)
	}
}

func TestListenerDeniesMissingClientCertificateBeforeOpen(t *testing.T) {
	server, clientConfig := testTLSConfigs(t)
	clientConfig.Certificates = nil
	clientConfig.MaxVersion = tls.VersionTLS12
	local, peer := net.Pipe()
	defer peer.Close()
	result := make(chan error, 1)
	go func() {
		_, err := AdmitTLS(t.Context(), local, server)
		result <- err
	}()
	peer.SetDeadline(time.Now().Add(3 * time.Second))
	client := tls.Client(peer, clientConfig)
	if err := client.Handshake(); err == nil {
		t.Fatal("missing client certificate was accepted")
	}
	if err := <-result; err == nil {
		t.Fatal("server accepted missing client certificate")
	}
}

func TestPlainRequiresExplicitPolicy(t *testing.T) {
	for _, cfg := range []config{{}, {Security: &SecurityPolicy{Mode: "plain", Pin: &ServerPin{}}}, {Security: &SecurityPolicy{Mode: "tls"}}, {CA: "ca", Security: &SecurityPolicy{Mode: "plain"}}} {
		if cfg.validateSecurity(true) == nil {
			t.Fatal("accepted ambiguous TCP security mode")
		}
	}
	if err := (config{Security: &SecurityPolicy{Mode: "plain"}}).validateSecurity(true); err != nil {
		t.Fatal(err)
	}
}

func TestRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want time.Duration
	}{
		{&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, 30 * time.Second},
		{&net.OpError{Op: "remote error", Err: tls.AlertError(116)}, 30 * time.Second},
		{&net.OpError{Op: "remote error", Err: tls.AlertError(70)}, 0},
		{tls.RecordHeaderError{}, 0},
		{errors.New("disconnected"), 2 * time.Second},
	} {
		if got := retryDelay(TransportErrorCode(tc.err), 2*time.Second); got != tc.want {
			t.Errorf("got %v, want %v", got, tc.want)
		}
	}
}

type countedListener struct {
	net.Listener
	accepted chan struct{}
}

func (l countedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepted <- struct{}{}
	}
	return conn, err
}

func TestPlainListenerBoundsActiveSessions(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	opened := make(chan struct{}, 2)
	c := newControl(t.Context(), config{Security: &SecurityPolicy{Mode: "plain"}}, Sessions{Open: func(context.Context, Far) (Near, error) {
		opened <- struct{}{}
		return Near{End: func(context.Context, CloseReason) error { return nil }}, nil
	}}, false, settings{})
	stopped := make(chan struct{})
	go func() { c.accept(ctx, ln, nil, 1); close(stopped) }()
	defer func() { cancel(); <-stopped }()
	open := func() net.Conn {
		conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	open()
	select {
	case <-opened:
	case <-time.After(3 * time.Second):
		t.Fatal("first socket did not attach")
	}
	extra := open()
	extra.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err = extra.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("busy socket: %v", err)
	}
	select {
	case <-opened:
		t.Fatal("busy listener opened another session")
	default:
	}
}

func TestListenerBoundsPendingHandshakesOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server, clientConfig := testTLSConfigs(t)
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := countedListener{ln, make(chan struct{}, 3)}
	opened := make(chan struct{}, 1)
	c := newControl(t.Context(), config{}, Sessions{Open: func(context.Context, Far) (Near, error) {
		opened <- struct{}{}
		return Near{End: func(context.Context, CloseReason) error { return nil }}, nil
	}}, false, settings{})
	stopped := make(chan struct{})
	go func() { c.accept(ctx, listener, server, 1); close(stopped) }()
	dial := func() net.Conn {
		conn, err := net.DialTimeout("tcp", ln.Addr().String(), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	await := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for listener")
		}
	}
	first := dial()
	await(listener.accepted)
	second := dial()
	select {
	case <-listener.accepted:
		t.Fatal("accepted another socket while the handshake slot was occupied")
	case <-time.After(50 * time.Millisecond):
	}
	first.Close()
	await(listener.accepted)
	client := tls.Client(second, clientConfig)
	connect, end := context.WithTimeout(ctx, 3*time.Second)
	defer end()
	if err := client.HandshakeContext(connect); err != nil {
		t.Fatal(err)
	}
	await(opened)
	// An established session releases its admission slot. Stop while the
	// next socket is negotiating and the only slot is occupied.
	third := dial()
	await(listener.accepted)
	cancel()
	await(stopped)
	third.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := third.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("pending socket: %v", err)
	}
}

func TestDialChecksServerGrantBeforeInvitationOrEnrollment(t *testing.T) {
	server, client := testTLSConfigs(t)
	server.NextProtos = []string{admissionALPN}
	client.NextProtos = server.NextProtos
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	tlsClient := tls.Client(left, client)
	done := make(chan error, 1)
	go func() { done <- tls.Server(right, server).HandshakeContext(t.Context()) }()
	if err := tlsClient.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	row := lifecycle.New()
	state, _ := row.Control().WaitEvents(t.Context(), lifecycle.Cursor{})
	sum := sha256.Sum256(tlsClient.ConnectionState().PeerCertificates[0].RawSubjectPublicKeyInfo)
	if _, err := row.Control().Revoke(t.Context(), state.Cursor.Instance, fmt.Sprintf("spki:%x", sum), state.Revision); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"invite", "enroll"} {
		a := row.Begin(t.Context())
		cfg := config{Admission: &AdmissionPolicy{Mode: mode, ProofFile: "missing"}}
		if err := cfg.confirm(a, a, tlsClient, true); !errors.Is(err, lifecycle.ErrRevoked) {
			t.Fatalf("%s: %v", mode, err)
		}
		a.Finish("done")
	}
}
func TestEncryptionOnlyNeverAcceptsAcknowledgedAdmission(t *testing.T) {
	p := &SecurityPolicy{Mode: "tls", VerifyServer: "none"}
	for _, mode := range []string{"open", "invite", "enroll"} {
		if err := (config{Security: p, Admission: &AdmissionPolicy{Mode: mode}}).validateSecurity(true); err == nil {
			t.Fatal(mode)
		}
	}
	s := (snapshot{Phase: "connected", SecurityMode: "tls", Role: "dial"}).clone(config{Security: p})
	if s.PeerAuth != "none" || s.Protection != "tls" {
		t.Fatal(s)
	}
}

func TestListenerReportsHandshakeFailureWhileRowIsRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server, client := testTLSConfigs(t)
	client.Certificates = nil
	client.MaxVersion = tls.VersionTLS12
	c := newControl(ctx, config{}, Sessions{}, false, settings{})
	done := make(chan struct{})
	go func() { defer close(done); c.accept(ctx, ln, server, 1) }()
	defer func() { cancel(); <-done }()
	socket, err := tls.Dial("tcp", ln.Addr().String(), client)
	if err == nil {
		socket.Close()
		t.Fatal("expected certificate rejection")
	}
	s, err := c.Status()
	for err == nil && s.LastError == "" {
		s, err = c.WaitForChange(ctx, s.Cursor)
	}
	if err != nil || s.LastError == "" {
		t.Fatalf("listener error was lost: %v %v", s, err)
	}
}

func TestListenerWaitsForDynamicIdentityAtHandshake(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy *SecurityPolicy
	}{
		{"legacy", nil},
		{"explicit", &SecurityPolicy{Mode: "tls", ClientAuth: "require"}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkDynamicListenerIdentity(t, tc.policy) })
	}
}

func checkDynamicListenerIdentity(t *testing.T, policy *SecurityPolicy) {
	t.Helper()
	server, client := testTLSConfigs(t)
	cert := server.Certificates[0]
	der, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	chain := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	material := tlsMaterial{CA: chain, Cert: chain, Key: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})}
	c := newControl(t.Context(), config{BindHost: "127.0.0.1", Security: policy}, Sessions{}, false, settings{})
	var revision atomic.Int32
	c.credentials = func(ctx context.Context, role string) (tlsMaterial, error) {
		if revision.Load() == 2 {
			return tlsMaterial{CA: []byte("invalid material")}, nil
		}
		if role != "listen" || revision.Load() != 1 {
			return tlsMaterial{}, errCredentials
		}
		return material, nil
	}
	port := 0
	listener, identity, err := c.bind(t.Context(), target{Port: &port})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for _, version := range []int32{0, 1, 2, 0} {
		available := version == 1
		revision.Store(version)
		done := make(chan error, 1)
		go func() {
			raw, err := listener.Accept()
			if err == nil {
				var conn *tls.Conn
				conn, err = AdmitTLS(t.Context(), raw, identity)
				if conn != nil {
					conn.Close()
				}
			}
			done <- err
		}()
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", listener.Addr().String(), client)
		if conn != nil {
			conn.Close()
		}
		admission := <-done
		if (err == nil) != available || (admission == nil) != available {
			t.Fatalf("ready=%t, dial=%v, admission=%v", available, err, admission)
		}
	}
}

func TestUnloadCancelsPendingListenerCredentialRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := newControl(ctx, config{BindHost: "127.0.0.1"}, Sessions{}, false, settings{})
	entered := make(chan struct{})
	c.credentials = func(ctx context.Context, role string) (tlsMaterial, error) {
		close(entered)
		<-ctx.Done()
		return tlsMaterial{}, ctx.Err()
	}
	port := 0
	listener, identity, err := c.bind(ctx, target{Port: &port})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); c.accept(ctx, listener, identity, 1) }()
	_, client := testTLSConfigs(t)
	dialed := make(chan error, 1)
	go func() {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", listener.Addr().String(), client)
		if conn != nil {
			conn.Close()
		}
		dialed <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("provider never received ClientHello")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("listener still waiting for credentials after unload")
	}
	if err := <-dialed; err == nil {
		t.Fatal("pending credential request admitted")
	}
}
