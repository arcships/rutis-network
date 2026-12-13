package transport_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/arcships/rutis-network/link/tcp"
)

func TestBridgeReceivesInOrderAndRejectsOversize(t *testing.T) {
	stream, _, peer := independentPeer(t, credentials(t), false)
	var received []string
	var ended int
	done, err := tcp.Open(t.Context(), stream, tcp.Sessions{
		Open: func(context.Context, tcp.Far) (tcp.Near, error) {
			return tcp.Near{
				Receive: func(_ context.Context, frame []byte) error {
					received = append(received, string(frame))
					return nil
				},
				End: func(context.Context, tcp.CloseReason) error {
					ended++
					return nil
				},
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{"one", "", "二", "three"}
	var wire []byte
	for _, message := range expected {
		wire = binary.BigEndian.AppendUint32(wire, uint32(len(message)))
		wire = append(wire, message...)
	}
	// A split header, several frames in one write, then a length alone.
	// Reject the length without waiting for an oversized body.
	wire = binary.BigEndian.AppendUint32(wire, (16<<20)+1)
	for _, part := range [][]byte{wire[:2], wire[2:]} {
		if _, err := peer.Write(part); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-done:
		if tcp.TransportErrorCode(err) != "frame-too-large" || ended != 1 || !slices.Equal(received, expected) {
			t.Fatalf("received %q, ends %d, error %v", received, ended, err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bridge waited for oversized frame body")
	}
}

func TestBridgeWaitsForQUICReceiveWindow(t *testing.T) {
	stream, _, peer := independentPeer(t, credentials(t), true)
	var sender tcp.Far
	done, err := tcp.Open(t.Context(), stream, tcp.Sessions{
		Open: func(_ context.Context, far tcp.Far) (tcp.Near, error) {
			sender = far
			return tcp.Near{End: func(context.Context, tcp.CloseReason) error { return nil }}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sender.Close(tcp.CloseReason{Kind: "done"})
		if err := <-done; err != nil {
			t.Errorf("closing sender: %v", err)
		}
	}()
	body := bytes.Repeat([]byte("backpressure"), 8192)
	sent := make(chan error, 1)
	go func() { sent <- sender.Send(body) }()
	var header [4]byte
	if _, err := io.ReadFull(peer, header[:]); err != nil || int(binary.BigEndian.Uint32(header[:])) != len(body) {
		t.Fatalf("header %x: %v", header, err)
	}
	// Reading just the header leaves the payload blocked by the 4 KiB window.
	select {
	case err := <-sent:
		t.Fatalf("send returned before the receiver drained its window: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	got := make([]byte, len(body))
	if _, err := io.ReadFull(peer, got); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("payload mismatch: %v", err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}
