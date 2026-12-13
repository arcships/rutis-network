package transport_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/quic/internal/transport"
	quic "github.com/quic-go/quic-go"
)

func credentials(t *testing.T) *tls.Config {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	return &tls.Config{RootCAs: roots, ClientCAs: roots, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
		ClientAuth: tls.RequireAndVerifyClientCert, NextProtos: []string{"rutis-quic/1"}}
}

// The other endpoint uses quic-go directly and writes its own frame header.
func independentPeer(t *testing.T, security *tls.Config, adapterDials bool) (net.Conn, *quic.Conn, *quic.Stream) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)

	var listener *quic.Listener
	var err error
	if adapterDials {
		// A deliberately small receive window also exercises bridge backpressure.
		listener, err = quic.ListenAddr("127.0.0.1:0", security, &quic.Config{
			InitialStreamReceiveWindow: 4096, MaxStreamReceiveWindow: 4096,
		})
	} else {
		listener, err = transport.Listen("127.0.0.1:0", security)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	dial := make(chan net.Conn, 1)
	failed := make(chan error, 1)
	go func() {
		if adapterDials {
			c, e := transport.Dial(ctx, listener.Addr().String(), security)
			if e != nil {
				failed <- e
				return
			}
			dial <- c
			return
		}
		c, e := listener.Accept(ctx)
		if e != nil {
			failed <- e
			return
		}
		session, e := transport.Accept(ctx, c)
		if e != nil {
			failed <- e
			return
		}
		dial <- session
	}()
	var native *quic.Conn
	if adapterDials {
		native, err = listener.Accept(ctx)
	} else {
		native, err = quic.DialAddr(ctx, listener.Addr().String(), security, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { native.CloseWithError(0, "") })
	var raw *quic.Stream
	if adapterDials {
		raw, err = native.AcceptStream(ctx)
	} else {
		raw, err = native.OpenStreamSync(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
	raw.SetDeadline(time.Now().Add(5 * time.Second))
	preface := []byte{1}
	if !adapterDials {
		if _, err = raw.Write(preface); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = io.ReadFull(raw, preface); err != nil || preface[0] != 1 {
		t.Fatalf("preface %x: %v", preface, err)
	}
	if adapterDials {
		if _, err = raw.Write(preface); err != nil {
			t.Fatal(err)
		}
	}
	var conn net.Conn
	select {
	case conn = <-dial:
	case err = <-failed:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	return conn, native, raw
}

func TestIndependentPeer(t *testing.T) {
	for _, adapterDials := range []bool{false, true} {
		role := "listen"
		if adapterDials {
			role = "dial"
		}
		t.Run(role, func(t *testing.T) {
			conn, _, raw := independentPeer(t, credentials(t), adapterDials)
			frame := binary.BigEndian.AppendUint32(nil, 3)
			frame = append(frame, "abc"...)
			for _, leg := range []struct {
				in  io.Reader
				out io.Writer
			}{{conn, raw}, {raw, conn}} {
				// Deliberately split the header across two stream writes.
				if _, err := leg.out.Write(frame[:2]); err != nil {
					t.Fatal(err)
				}
				if _, err := leg.out.Write(frame[2:]); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, len(frame))
				if _, err := io.ReadFull(leg.in, got); err != nil || string(got) != string(frame) {
					t.Fatalf("frame %x: %v", got, err)
				}
			}
		})
	}
}

func TestRejectBeforeStream(t *testing.T) {
	for _, reason := range []string{"wrong-alpn", "missing-client-cert", "untrusted-server", "dynamic-missing-client-cert", "dynamic-missing-roots"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			cfg := credentials(t)
			var listener *quic.Listener
			var err error
			switch reason {
			case "dynamic-missing-client-cert", "dynamic-missing-roots":
				listener, err = transport.ListenWithCredentials("127.0.0.1:0", func(context.Context) (*tls.Config, error) {
					current := cfg.Clone()
					current.ClientAuth = tls.NoClientCert
					if reason == "dynamic-missing-roots" {
						current.ClientCAs = nil
					}
					return current, nil
				})
			default:
				listener, err = transport.Listen("127.0.0.1:0", cfg)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			peer := cfg.Clone()
			switch reason {
			case "wrong-alpn":
				peer.NextProtos = []string{"other"}
			case "missing-client-cert", "dynamic-missing-client-cert":
				peer.Certificates = nil
			case "untrusted-server":
				peer.RootCAs = x509.NewCertPool()
			}
			c, err := quic.DialAddr(ctx, listener.Addr().String(), peer, nil)
			if err == nil {
				defer c.CloseWithError(0, "")
				select {
				case <-c.Context().Done():
				case <-ctx.Done():
					t.Fatal("connection survived TLS rejection")
				}
			}
			wait, stop := context.WithTimeout(ctx, 100*time.Millisecond)
			defer stop()
			if _, err := listener.Accept(wait); err == nil {
				t.Fatal("inadmissible peer reached accept")
			}
		})
	}
}

func TestListenerWaitsForClientRoots(t *testing.T) {
	security := credentials(t)
	roots := security.ClientCAs
	security.ClientCAs = nil
	if listener, err := transport.Listen("127.0.0.1:0", security); err == nil {
		listener.Close()
		t.Fatal("listened before client trust roots arrived")
	}
	security.ClientCAs = roots
	independentPeer(t, security, false)
}

func TestRemoteClose(t *testing.T) {
	for _, mode := range []string{"frame-boundary", "partial-frame", "application-error", "stream-reset"} {
		t.Run(mode, func(t *testing.T) {
			conn, peer, stream := independentPeer(t, credentials(t), true)
			reader := bufio.NewReader(conn)
			if mode == "frame-boundary" {
				frame := []byte{0, 0, 0, 1, 42}
				if _, err := stream.Write(frame); err != nil {
					t.Fatal(err)
				}
				var got [5]byte
				if _, err := io.ReadFull(reader, got[:]); err != nil || !bytes.Equal(got[:], frame) {
					t.Fatalf("final complete frame: %x (%v)", got, err)
				}
			}
			if mode == "partial-frame" {
				if _, err := stream.Write([]byte{0, 0}); err != nil {
					t.Fatal(err)
				}
				// Establish that part of the frame header arrived before peer shutdown.
				if _, err := reader.Peek(2); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "stream-reset":
				stream.CancelWrite(7)
			case "application-error":
				peer.CloseWithError(7, "ended")
			default:
				peer.CloseWithError(0, "")
			}
			var header [4]byte
			_, err := io.ReadFull(reader, header[:])
			var appErr *quic.ApplicationError
			var streamErr *quic.StreamError
			switch mode {
			case "frame-boundary":
				if err != io.EOF {
					t.Fatalf("clean close: %v", err)
				}
			case "partial-frame":
				if err != io.ErrUnexpectedEOF {
					t.Fatalf("partial header: %v", err)
				}
			case "application-error":
				if !errors.As(err, &appErr) || appErr.ErrorCode != 7 {
					t.Fatalf("application error: %v", err)
				}
			case "stream-reset":
				if !errors.As(err, &streamErr) || streamErr.ErrorCode != 7 {
					t.Fatalf("reset: %v", err)
				}
			}
		})
	}
}
