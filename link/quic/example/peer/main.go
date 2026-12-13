// Command peer serves a single rutis session over a standard quic-go stream.
// The only application dependency is the public rutis Go SDK.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/arcships/rutis/go/rutis"
	"github.com/arcships/rutis/go/rutis/advanced"
	quic "github.com/quic-go/quic-go"
)

type echo struct{}

func (*echo) Reply(message string) (map[string]any, error) {
	return map[string]any{"pid": os.Getpid(), "message": message}, nil
}

var plugin = rutis.Define(rutis.Plugin[rutis.NoConfig]{
	Name:     "quic-echo",
	Provides: rutis.Provides{"echo": rutis.MethodsOf[*echo]()},
	Apply: func(row *rutis.Ctx, _ rutis.NoConfig) error {
		row.Provide("echo", &echo{})
		return nil
	},
})

const maxFrame = 16 << 20

// ServeConn uses one JSON message per line. Convert only the framing, with
// one synchronous write at a time. No session messages are decoded here.
func toQUIC(stream io.Writer, lines io.Reader) error {
	input := bufio.NewScanner(lines)
	input.Buffer(nil, maxFrame+1)
	var header [4]byte
	for input.Scan() {
		frame := input.Bytes()
		binary.BigEndian.PutUint32(header[:], uint32(len(frame)))
		if _, err := stream.Write(header[:]); err != nil {
			return err
		}
		if _, err := stream.Write(frame); err != nil {
			return err
		}
	}
	return input.Err()
}

func fromQUIC(lines io.Writer, stream io.Reader) error {
	var header [4]byte
	for {
		if _, err := io.ReadFull(stream, header[:]); err != nil {
			return err
		}
		size := binary.BigEndian.Uint32(header[:])
		if size > maxFrame {
			return errors.New("frame too large")
		}
		frame := make([]byte, size+1)
		if _, err := io.ReadFull(stream, frame[:size]); err != nil {
			return err
		}
		if bytes.IndexByte(frame, '\n') >= 0 {
			return errors.New("line break in a single message")
		}
		frame[size] = '\n'
		if _, err := lines.Write(frame); err != nil {
			return err
		}
	}
}

func serve(conn *quic.Conn, stream *quic.Stream) error {
	sdk, wire := net.Pipe()
	var first sync.Once
	var result error
	finish := func(err error) {
		first.Do(func() {
			result = err
			wire.Close()
			conn.CloseWithError(0, "")
		})
	}
	var transfers sync.WaitGroup
	transfers.Go(func() { finish(toQUIC(stream, wire)) })
	transfers.Go(func() { finish(fromQUIC(wire, stream)) })
	finish(advanced.ServeConn(sdk, "sample", plugin))
	transfers.Wait()
	var app *quic.ApplicationError
	if errors.Is(result, io.EOF) || errors.As(result, &app) && app.ErrorCode == 0 {
		return nil
	}
	return result
}

func introduce(conn *quic.Conn, listen bool) (*quic.Stream, error) {
	deadline := time.Now().Add(10 * time.Second)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var stream *quic.Stream
	var err error
	if listen {
		stream, err = conn.AcceptStream(ctx)
	} else {
		stream, err = conn.OpenStreamSync(ctx)
	}
	if err != nil {
		return nil, err
	}
	if stream.StreamID() != 0 {
		return nil, errors.New("expected client stream 0")
	}
	stream.SetDeadline(deadline)
	defer stream.SetDeadline(time.Time{})
	if !listen {
		if _, err := stream.Write([]byte{1}); err != nil {
			return nil, err
		}
	}
	var hello [1]byte
	if _, err := io.ReadFull(stream, hello[:]); err != nil {
		return nil, err
	}
	if hello[0] != 1 {
		return nil, errors.New("unexpected stream preface")
	}
	if listen {
		_, err = stream.Write([]byte{1})
	}
	return stream, err
}

func run() error {
	listen := flag.Bool("listen", false, "accept one connection instead of dialing")
	address := flag.String("address", "127.0.0.1:7443", "UDP address")
	serverName := flag.String("server-name", "localhost", "server certificate name when dialing")
	ca := flag.String("ca", "ca.pem", "trusted peer CA")
	cert := flag.String("cert", "", "certificate chain")
	key := flag.String("key", "", "private key")
	flag.Parse()
	pem, err := os.ReadFile(*ca)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("invalid CA certificate")
	}
	pair, err := tls.LoadX509KeyPair(*cert, *key)
	if err != nil {
		return err
	}
	security := &tls.Config{
		MinVersion: tls.VersionTLS13, NextProtos: []string{"rutis-quic/1"},
		Certificates: []tls.Certificate{pair},
	}
	cfg := &quic.Config{
		Versions: []quic.Version{quic.Version1}, MaxIncomingStreams: -1, MaxIncomingUniStreams: -1,
		KeepAlivePeriod: 10 * time.Second,
	}
	var conn *quic.Conn
	if *listen {
		security.ClientAuth, security.ClientCAs = tls.RequireAndVerifyClientCert, pool
		cfg.MaxIncomingStreams = 1
		listener, err := quic.ListenAddr(*address, security, cfg)
		if err != nil {
			return err
		}
		defer listener.Close()
		fmt.Println("peer listening", listener.Addr())
		conn, err = listener.Accept(context.Background())
		if err != nil {
			return err
		}
	} else {
		security.RootCAs, security.ServerName = pool, *serverName
		conn, err = quic.DialAddr(context.Background(), *address, security, cfg)
		if err != nil {
			return err
		}
	}
	stream, err := introduce(conn, *listen)
	if err != nil {
		conn.CloseWithError(1, "stream setup failed")
		return err
	}
	return serve(conn, stream)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
