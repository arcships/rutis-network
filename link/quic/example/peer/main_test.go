package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

func TestFrameConversion(t *testing.T) {
	lines := []byte("one\n\n三\n")
	var wire, out bytes.Buffer
	if err := toQUIC(&wire, iotest.OneByteReader(bytes.NewReader(lines))); err != nil {
		t.Fatal(err)
	}
	if err := fromQUIC(&out, iotest.OneByteReader(&wire)); !errors.Is(err, io.EOF) || !bytes.Equal(lines, out.Bytes()) {
		t.Fatalf("lines %q: %v", out.Bytes(), err)
	}
}

func TestRejectMalformedFrame(t *testing.T) {
	for _, wire := range [][]byte{
		binary.BigEndian.AppendUint32(nil, maxFrame+1),
		{0, 0, 0, 3, 'a', '\n', 'b'},
		{0, 0, 0, 4, 'a'},
	} {
		var out bytes.Buffer
		if err := fromQUIC(&out, bytes.NewReader(wire)); err == nil || err == io.EOF || out.Len() != 0 {
			t.Fatalf("accepted malformed frame %x: %v", wire, err)
		}
	}
}
