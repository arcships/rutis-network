// Package transport opens one mutually authenticated QUIC v1 byte stream.
// The session bridge owns framing after the stream setup has completed.
package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	quic "github.com/quic-go/quic-go"
)

const ALPN = "rutis-quic/1"
const hello byte = 1

func config(server bool) *quic.Config {
	streams := int64(-1)
	if server {
		streams = 1
	}
	return &quic.Config{
		Versions:           []quic.Version{quic.Version1},
		MaxIncomingStreams: streams, MaxIncomingUniStreams: -1,
		KeepAlivePeriod: 10 * time.Second,
	}
}

func secure(config *tls.Config) (*tls.Config, error) {
	if config == nil {
		return nil, errors.New("missing TLS configuration")
	}
	next := config.Clone()
	next.MinVersion, next.NextProtos = tls.VersionTLS13, []string{ALPN}
	return next, nil
}

func listenerConfig(security *tls.Config) (*tls.Config, error) {
	next, err := secure(security)
	if err != nil {
		return nil, err
	}
	if next.GetConfigForClient != nil {
		return nil, errors.New("dynamic TLS config can override client admission; use GetCertificate")
	}
	if next.ClientCAs == nil {
		return nil, errors.New("client trust roots are required")
	}
	next.ClientAuth = tls.RequireAndVerifyClientCert
	return next, nil
}

func Listen(address string, security *tls.Config) (*quic.Listener, error) {
	next, err := listenerConfig(security)
	if err != nil {
		return nil, err
	}
	return quic.ListenAddr(address, next, config(true))
}

// ListenWithCredentials refreshes the key pair and trust roots together at
// ClientHello. The provider cannot change ALPN or disable client verification.
func ListenWithCredentials(address string, load func(context.Context) (*tls.Config, error)) (*quic.Listener, error) {
	base := &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{ALPN},
		ClientAuth: tls.RequireAndVerifyClientCert, SessionTicketsDisabled: true,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			security, err := load(hello.Context())
			if err != nil {
				return nil, err
			}
			return listenerConfig(security)
		},
	}
	return quic.ListenAddr(address, base, config(true))
}

func Dial(ctx context.Context, address string, security *tls.Config) (net.Conn, error) {
	next, err := secure(security)
	if err != nil {
		return nil, err
	}
	if next.InsecureSkipVerify {
		return nil, errors.New("server certificate verification is required")
	}
	conn, err := quic.DialAddr(ctx, address, next, config(false))
	if err != nil {
		return nil, err
	}
	return sessionStream(ctx, conn, false)
}

// Accept takes ownership of a completed TLS handshake from Listen. The caller
// can keep accepting other connections while this peer introduces its stream.
func Accept(ctx context.Context, conn *quic.Conn) (net.Conn, error) {
	return sessionStream(ctx, conn, true)
}

type streamConn struct {
	*quic.Stream
	conn *quic.Conn
}

// The session bridge interprets EOF at a frame boundary as orderly peer
// shutdown and EOF inside a frame as truncation. Keep reset and local errors.
func (s *streamConn) Read(p []byte) (int, error) {
	n, err := s.Stream.Read(p)
	if err == nil {
		return n, nil
	}
	var appErr *quic.ApplicationError
	if errors.As(err, &appErr) && appErr.Remote && appErr.ErrorCode == 0 {
		return n, io.EOF
	}
	return n, err
}

func (s *streamConn) LocalAddr() net.Addr  { return s.conn.LocalAddr() }
func (s *streamConn) RemoteAddr() net.Addr { return s.conn.RemoteAddr() }
func (s *streamConn) Close() error         { return s.conn.CloseWithError(0, "") }

func sessionStream(parent context.Context, conn *quic.Conn, server bool) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.CloseWithError(1, "stream setup canceled") })
	defer stop()
	var s *quic.Stream
	var err error
	if server {
		s, err = conn.AcceptStream(ctx)
	} else {
		s, err = conn.OpenStreamSync(ctx)
	}
	if err == nil && s.StreamID() != 0 {
		err = errors.New("expected client stream zero")
	}
	if err == nil {
		if server {
			err = readHello(s)
		} else {
			_, err = s.Write([]byte{hello})
		}
	}
	if err == nil {
		if server {
			_, err = s.Write([]byte{hello})
		} else {
			err = readHello(s)
		}
	}
	if err != nil {
		conn.CloseWithError(1, "stream setup failed")
		return nil, err
	}
	if !stop() {
		return nil, ctx.Err()
	}
	return &streamConn{s, conn}, nil
}

func readHello(r io.Reader) error {
	var preface [1]byte
	if _, err := io.ReadFull(r, preface[:]); err != nil {
		return err
	}
	if preface[0] != hello {
		return fmt.Errorf("unexpected stream preface %#x", preface[0])
	}
	return nil
}
