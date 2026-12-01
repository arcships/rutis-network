// Package tcp frames an admitted byte stream for a rutis session.
package tcp

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"

	"github.com/arcships/rutis-network/link/lifecycle"
)

const maxFrame = 16 << 20

var (
	errTooLarge   = errors.New("frame-too-large")
	errTruncated  = errors.New("truncated-frame")
	errConcurrent = errors.New("concurrent-send")
	errFarClosed  = errors.New("session closed")
)

// Sessions binds the injected rutis/sessions service using the Go SDK.
type Sessions struct {
	Open func(context.Context, Far) (Near, error)
}

// Far gives the session access to the admitted connection.
type Far struct {
	Send           func([]byte) error `json:"send"`
	Close          func(CloseReason)  `json:"close"`
	ChannelBinding *ChannelBinding    `json:"channelBinding,omitempty"`
}

// ChannelBinding carries public, connection-specific input to the host's authentication mechanism.
type ChannelBinding struct {
	Type string `json:"type"`
	Data []byte `json:"data"`
}

func channelBinding(conn net.Conn) *ChannelBinding {
	secure, ok := conn.(*tls.Conn)
	if !ok {
		return nil
	}
	state := secure.ConnectionState()
	if !state.HandshakeComplete || state.Version != tls.VersionTLS13 {
		return nil
	}
	// RFC 9266 section 2 fixes the label, empty context and output length.
	data, err := state.ExportKeyingMaterial("EXPORTER-Channel-Binding", []byte{}, 32)
	if err != nil {
		return nil
	}
	return &ChannelBinding{Type: "tls-exporter", Data: data}
}

// CloseReason is the rutis channel close record. TCP closes both directions.
type CloseReason struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason,omitempty"`
}

// Near receives complete frames and the end of the connection.
type Near struct {
	Receive func(context.Context, []byte) error
	End     func(context.Context, CloseReason) error
}

func readFrame(r io.Reader) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTruncated
		}
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size > maxFrame {
		return nil, errTooLarge
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errTruncated
		}
		return nil, err
	}
	return body, nil
}

func writeFrame(conn net.Conn, body []byte) error {
	if len(body) > maxFrame {
		return errTooLarge
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(body)))
	if _, err := conn.Write(header[:]); err != nil {
		return err
	}
	if len(body) == 0 {
		return nil
	}
	_, err := conn.Write(body)
	return err
}

func receiveFrames(ctx context.Context, conn net.Conn, near Near) error {
	for ctx.Err() == nil {
		body, err := readFrame(conn)
		if err != nil {
			return err
		}
		if err := lifecycle.Check(ctx); err != nil {
			return err
		}
		if err := near.Receive(ctx, body); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Open takes ownership of conn after admission. Pass the row's lifetime context.
// The returned channel reports the result after transport shutdown and the end notification.
func Open(parent context.Context, conn net.Conn, sessions Sessions) (<-chan error, error) {
	return OpenManaged(parent, parent, conn, sessions)
}

// OpenManaged takes ownership of conn. Cancel parent to interrupt transport I/O.
// The row context stays alive so the bridge can notify the host that the old session ended.
func OpenManaged(parent, row context.Context, conn net.Conn, sessions Sessions) (<-chan error, error) {
	ctx, cancel := context.WithCancelCause(parent)
	closeConn := sync.OnceFunc(func() { conn.Close() })
	stopClose := context.AfterFunc(ctx, closeConn)
	finish := func() {
		stopClose()
		closeConn()
	}
	var writer sync.Mutex
	send := func(body []byte) error {
		var err error
		if !writer.TryLock() {
			err = errConcurrent
		} else {
			defer writer.Unlock()
			if err = lifecycle.Check(ctx); err == nil {
				err = writeFrame(conn, body)
			}
		}
		if err != nil {
			cancel(err)
			closeConn()
		}
		return err
	}
	far := Far{
		ChannelBinding: channelBinding(conn),
		Send:           send,
		Close: func(CloseReason) {
			cancel(errFarClosed)
			closeConn()
		},
	}
	// Opening mounts a child on the host. Keep the reply even if the transport
	// stops in flight so that the child still receives its terminal End.
	if err := lifecycle.Check(ctx); err != nil {
		cancel(err)
		finish()
		return nil, err
	}
	near, err := sessions.Open(row, far)
	if err != nil {
		cancel(err)
		finish()
		return nil, err
	}
	done := make(chan error, 1)
	go func() {
		// A failed send closes the socket too. Report its original error.
		cancel(receiveFrames(ctx, conn, near))
		err := context.Cause(ctx)
		finish()
		if errors.Is(err, errFarClosed) {
			err = nil
		} else {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			if row.Err() == nil {
				endErr := near.End(row, CloseReason{Kind: "done"})
				if err == nil {
					err = endErr
				}
			}
		}
		done <- err
		close(done)
	}()
	return done, nil
}
