package transport_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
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
func TestIndependentPeer(t *testing.T) {
	for _, adapterDials := range []bool{false, true} {
		role := "listen"
		if adapterDials {
			role = "dial"
		}
		t.Run(role, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			security := credentials(t)
			var listener *quic.Listener
			var err error
			if adapterDials {
				listener, err = quic.ListenAddr("127.0.0.1:0", security, nil)
			} else {
				listener, err = transport.Listen("127.0.0.1:0", security)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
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
			defer native.CloseWithError(0, "")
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
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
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
	for _, reason := range []string{"wrong-alpn", "missing-client-cert", "untrusted-server"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			cfg := credentials(t)
			listener, err := transport.Listen("127.0.0.1:0", cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			peer := cfg.Clone()
			switch reason {
			case "wrong-alpn":
				peer.NextProtos = []string{"other"}
			case "missing-client-cert":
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
