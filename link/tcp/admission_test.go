package tcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/arcships/rutis-network/link/lifecycle"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func installInvite(t *testing.T, p AdmissionPolicy, proof []byte) {
	t.Helper()
	sum := sha256.Sum256(proof)
	body, _ := json.Marshal(diskGrant{ID: "device-A", Audience: p.Audience, Operation: p.Mode, ExpiresAt: time.Now().Add(time.Minute)})
	if err := os.WriteFile(filepath.Join(p.GrantDir, fmt.Sprintf("%x.json", sum)), body, 0600); err != nil {
		t.Fatal(err)
	}
}
func TestConcurrentRedemptionSurvivesLostReplyAndRestart(t *testing.T) {
	p := AdmissionPolicy{Mode: "invite", Audience: "office", GrantDir: t.TempDir()}
	proof := []byte("test-proof")
	installInvite(t, p, proof)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a := lifecycle.New().Begin(context.Background())
			defer a.Finish("closed")
			_, _, err := p.decide(a, nil, opInvite, proof)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	var accepted, rejected int
	for err := range results {
		switch err {
		case nil:
			accepted++
		case denied:
			rejected++
		default:
			t.Fatal(err)
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatal(accepted, rejected)
	}
	a := lifecycle.New().Begin(context.Background())
	defer a.Finish("closed")
	if _, _, err := p.decide(a, nil, opInvite, proof); err != denied {
		t.Fatal(err)
	}
	if _, _, err := p.decide(a, nil, opOpen, nil); err != denied {
		t.Fatal(err)
	}
}
func TestAdmissionRecordVectors(t *testing.T) {
	var suite struct {
		Vectors []struct{ Name, Direction, Hex, Expect string }
	}
	b, err := os.ReadFile("../../docs/design/vectors/tcp-admission-v1.json")
	if err != nil || json.Unmarshal(b, &suite) != nil {
		t.Fatal(err)
	}
	for _, v := range suite.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			raw, _ := hex.DecodeString(v.Hex)
			tag, payload, err := readRecord(bufio.NewReaderSize(bytes.NewReader(raw), 1))
			if err == nil {
				switch tag {
				case opOpen, ready:
					if len(payload) != 0 {
						err = malformed
					}
				case opInvite:
					if len(payload) == 0 || len(payload) > 4096 {
						err = malformed
					}
				case opEnroll:
					_, _, _, err = parseEnroll(payload)
				case issued:
					var chain []*x509.Certificate
					chain, err = parseChain(payload)
					if err == nil && len(chain) == 0 {
						t.Fatal("empty")
					}
				case reject:
					if len(payload) != 1 || payload[0] < 1 || payload[0] > 5 {
						err = malformed
					}
				default:
					err = incompatible
				}
			}
			invalid := v.Expect == "invalid-record" || v.Expect == "truncated" || v.Expect == "unsupported-operation"
			if (err != nil) != invalid {
				t.Fatal(v.Expect, err)
			}
		})
	}
}
func TestAdmissionLeavesFirstFrameAndRejectsUnacknowledgedPeer(t *testing.T) {
	c, s := net.Pipe()
	defer c.Close()
	defer s.Close()
	go func() { defer s.Close(); readRecord(s); s.Write([]byte{0, 0, 0, 1, ready, 0, 0, 0, 1, 'x'}) }()
	if err := (AdmissionPolicy{Mode: "open"}).dial(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	frame, err := readFrame(c)
	if err != nil || string(frame) != "x" {
		t.Fatal(frame, err)
	}
	if err := admissionSocket(context.Background(), c, func() error { panic("unexpected proof") }); err != incompatible {
		t.Fatal(err)
	}
}
