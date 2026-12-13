package tcp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

const admissionALPN = "rutis-admit/1"
const (
	opOpen   byte = 1
	opInvite byte = 2
	opEnroll byte = 3
	ready    byte = 0x81
	issued   byte = 0x82
	reject   byte = 0xff
)

var denied = errors.New("admission-denied")
var unavailable = errors.New("admission-unavailable")
var malformed = errors.New("admission-malformed")
var incompatible = errors.New("incompatible-admission")
var enrolled = errors.New("enrollment-complete")

type AdmissionPolicy struct {
	Mode           string `json:"mode"`
	Audience       string `json:"audience,omitempty"`
	GrantDir       string `json:"grantDir,omitempty"`
	ProofFile      string `json:"proofFile,omitempty"`
	IssuerCert     string `json:"issuerCert,omitempty"`
	IssuerKey      string `json:"issuerKey,omitempty"`
	EnrollmentKey  string `json:"enrollmentKey,omitempty"`
	CertificateOut string `json:"certificateOut,omitempty"`
}

func (p AdmissionPolicy) validate(dial bool) error {
	switch p.Mode {
	case "open", "invite", "enroll":
	default:
		return incompatible
	}
	if dial {
		if p.GrantDir != "" || p.Audience != "" || p.IssuerKey != "" || (p.ProofFile != "") != (p.Mode != "open") {
			return malformed
		}
		if p.Mode == "enroll" {
			if p.IssuerCert == "" || p.EnrollmentKey == "" || p.CertificateOut == "" {
				return malformed
			}
		} else if p.IssuerCert != "" || p.EnrollmentKey != "" || p.CertificateOut != "" {
			return malformed
		}
	} else {
		if p.ProofFile != "" || p.EnrollmentKey != "" || p.CertificateOut != "" {
			return malformed
		}
		if (p.Audience == "") != (p.GrantDir == "") || (p.Mode != "open" && p.GrantDir == "") || (p.IssuerCert != "") != (p.Mode == "enroll") || (p.IssuerKey != "") != (p.Mode == "enroll") {
			return malformed
		}
	}
	return nil
}
func readRecord(r io.Reader) (byte, []byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	size := binary.BigEndian.Uint32(h[:])
	if size == 0 || size > 65536 {
		return 0, nil, malformed
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return 0, nil, err
	}
	return data[0], data[1:], nil
}
func writeRecord(w io.Writer, tag byte, data []byte) error {
	if len(data) > 65535 {
		return malformed
	}
	buf := make([]byte, 5+len(data))
	binary.BigEndian.PutUint32(buf, uint32(len(data)+1))
	buf[4] = tag
	copy(buf[5:], data)
	n, err := w.Write(buf)
	if err == nil && n != len(buf) {
		return io.ErrShortWrite
	}
	return err
}
func certGrant(conn net.Conn) string {
	s, ok := conn.(*tls.Conn)
	if !ok {
		return ""
	}
	peer := s.ConnectionState().PeerCertificates
	if len(peer) == 0 {
		return ""
	}
	sum := sha256.Sum256(peer[0].RawSubjectPublicKeyInfo)
	return "spki:" + hex.EncodeToString(sum[:])
}
func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, malformed
	}
	return b, nil
}

type diskGrant struct {
	ID          string    `json:"id"`
	Audience    string    `json:"audience"`
	Operation   string    `json:"operation"`
	ExpiresAt   time.Time `json:"expiresAt"`
	OnlineUntil time.Time `json:"onlineUntil,omitempty"`
}

func (p AdmissionPolicy) grant(proof []byte) (diskGrant, string, error) {
	sum := sha256.Sum256(proof)
	return p.lookup(hex.EncodeToString(sum[:]), p.Mode)
}
func (p AdmissionPolicy) lookup(digest, operation string) (diskGrant, string, error) {
	var g diskGrant
	raw, err := hex.DecodeString(digest)
	if err != nil || len(raw) != 32 {
		return g, "", denied
	}
	stem := filepath.Join(p.GrantDir, digest)
	b, err := readLimited(stem+".json", 8192)
	if os.IsNotExist(err) {
		return g, "", denied
	}
	if err != nil {
		return g, "", unavailable
	}
	if json.Unmarshal(b, &g) != nil || g.ID == "" || len(g.ID) > 128 || g.Operation != operation || g.Audience != p.Audience || !time.Now().Before(g.ExpiresAt) {
		return g, "", denied
	}
	return g, stem + ".spent", nil
}

// Publish a fully written result with create-if-absent semantics. A lost reply
// never restores the proof. All listener processes share the issuer directory.
func commitFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".rutis-claim-*")
	if err != nil {
		return unavailable
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return unavailable
	}
	return publishFile(f.Name(), path)

}
func chainPayload(chain [][]byte) ([]byte, error) {
	if len(chain) < 1 || len(chain) > 8 {
		return nil, malformed
	}
	var out []byte
	for _, der := range chain {
		n := len(der)
		if n == 0 || len(out)+3+n > 65535 {
			return nil, malformed
		}
		out = append(out, byte(n>>16), byte(n>>8), byte(n))
		out = append(out, der...)
	}
	return out, nil
}
func parseChain(data []byte) ([]*x509.Certificate, error) {
	var out []*x509.Certificate
	for len(data) > 0 {
		if len(out) == 8 || len(data) < 3 {
			return nil, malformed
		}
		n := int(data[0])<<16 | int(data[1])<<8 | int(data[2])
		data = data[3:]
		if n == 0 || n > len(data) {
			return nil, malformed
		}
		cert, err := x509.ParseCertificate(data[:n])
		if err != nil {
			return nil, malformed
		}
		out = append(out, cert)
		data = data[n:]
	}
	if len(out) == 0 {
		return nil, malformed
	}
	return out, nil
}
func (p AdmissionPolicy) issue(g diskGrant, receiptID string, csr *x509.CertificateRequest) ([]byte, error) {
	ca, err := tls.LoadX509KeyPair(p.IssuerCert, p.IssuerKey)
	if err != nil {
		return nil, unavailable
	}
	parent, err := x509.ParseCertificate(ca.Certificate[0])
	if err != nil || !parent.IsCA || parent.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, unavailable
	}
	now := time.Now()
	end := g.ExpiresAt
	if parent.NotAfter.Before(end) {
		end = parent.NotAfter
	}
	if now.Before(parent.NotBefore) || !now.Before(end) {
		return nil, denied
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, unavailable
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: g.ID, SerialNumber: receiptID}, NotBefore: now.Add(-time.Minute), NotAfter: end, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true}
	leaf, err := x509.CreateCertificate(rand.Reader, template, parent, csr.PublicKey, ca.PrivateKey)
	if err != nil {
		return nil, unavailable
	}
	return chainPayload(append([][]byte{leaf}, ca.Certificate...))
}
func parseEnroll(data []byte) (id, proof []byte, csr *x509.CertificateRequest, err error) {
	if len(data) < 19 || bytes.Equal(data[:16], make([]byte, 16)) {
		err = malformed
		return
	}
	n := int(binary.BigEndian.Uint16(data[16:18]))
	if n < 1 || n > 4096 || len(data) <= 18+n {
		err = malformed
		return
	}
	csr, err = x509.ParseCertificateRequest(data[18+n:])
	if err != nil || csr.CheckSignature() != nil {
		err = malformed
		return
	}
	return data[:16], data[18 : 18+n], csr, nil
}
func (p AdmissionPolicy) decide(a *lifecycle.Attempt, conn net.Conn, tag byte, payload []byte) (byte, []byte, error) {
	var id, proof []byte
	var csr *x509.CertificateRequest
	var err error
	switch tag {
	case opOpen:
		if len(payload) != 0 {
			return 0, nil, malformed
		}
		if p.Mode != "open" {
			return 0, nil, denied
		}
		if p.GrantDir != "" {
			secure, ok := conn.(*tls.Conn)
			if !ok || len(secure.ConnectionState().VerifiedChains) == 0 {
				return 0, nil, denied
			}
			leaf := secure.ConnectionState().PeerCertificates[0]
			g, path, err := p.lookup(leaf.Subject.SerialNumber, "enroll")
			if err != nil {
				return 0, nil, err
			}
			b, err := readLimited(path, 128<<10)
			var receipt struct {
				ID    string
				Chain []byte
			}
			if err != nil || json.Unmarshal(b, &receipt) != nil || receipt.ID != g.ID || leaf.Subject.CommonName != g.ID {
				return 0, nil, denied
			}
			chain, err := parseChain(receipt.Chain)
			if err != nil || !bytes.Equal(chain[0].Raw, leaf.Raw) {
				return 0, nil, denied
			}
			return ready, nil, a.Authorize(g.ID, g.OnlineUntil)
		}
		return ready, nil, a.Authorize(certGrant(conn), time.Time{})
	case opInvite:
		if len(payload) < 1 || len(payload) > 4096 {
			return 0, nil, malformed
		}
		if p.Mode != "invite" {
			return 0, nil, denied
		}
		proof = payload
	case opEnroll:
		id, proof, csr, err = parseEnroll(payload)
		if err != nil {
			return 0, nil, err
		}
		if p.Mode != "enroll" {
			return 0, nil, denied
		}
	default:
		return 0, nil, incompatible
	}
	g, path, err := p.grant(proof)
	if err != nil {
		return 0, nil, err
	}
	// Reject a replay before opening the signing key. Concurrent first
	// claims still compete at commitFile, which never replaces a receipt.
	if _, err := os.Lstat(path); err == nil {
		return 0, nil, denied
	} else if !os.IsNotExist(err) {
		return 0, nil, unavailable
	}
	if err = a.Authorize(g.ID, g.OnlineUntil); err != nil {
		return 0, nil, denied
	}
	var chain []byte
	result := ready
	if tag == opEnroll {
		sum := sha256.Sum256(proof)
		chain, err = p.issue(g, hex.EncodeToString(sum[:]), csr)
		if err != nil {
			return 0, nil, err
		}
		result = issued
	}
	if a.Check() != nil || !time.Now().Before(g.ExpiresAt) {
		return 0, nil, denied
	}
	receipt, _ := json.Marshal(struct {
		ID, Request string
		Chain       []byte
	}{g.ID, hex.EncodeToString(id), chain})
	if err = commitFile(path, receipt); err != nil {
		return 0, nil, err
	}
	return result, chain, nil
}
func (p AdmissionPolicy) accept(a *lifecycle.Attempt, conn net.Conn) error {
	tag, data, err := readRecord(conn)
	if err != nil {
		return err
	}
	out, body, err := p.decide(a, conn, tag, data)
	if err != nil {
		code := byte(1)
		switch err {
		case unavailable:
			code = 3
		case malformed:
			code = 4
		case incompatible:
			code = 5
		}
		_ = writeRecord(conn, reject, []byte{code})
		return err
	}
	if err = a.Check(); err != nil {
		return err
	}
	if err = writeRecord(conn, out, body); err != nil {
		return err
	}
	if out == issued {
		return enrolled
	}
	return a.Check()
}
func privateSigner(path string) (crypto.Signer, error) {
	b, err := readLimited(path, 65536)
	if err != nil {
		return nil, errCredentials
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errCredentials
	}
	var k any
	switch block.Type {
	case "PRIVATE KEY":
		k, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		k, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		k, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return nil, errCredentials
	}
	s, ok := k.(crypto.Signer)
	if err != nil || !ok {
		return nil, errCredentials
	}
	return s, nil
}
func (p AdmissionPolicy) dial(ctx context.Context, conn net.Conn) error {
	tag := opOpen
	var body []byte
	var key crypto.Signer
	if p.Mode != "open" {
		var err error
		body, err = readLimited(p.ProofFile, 4096)
		if err != nil || len(body) == 0 {
			return errCredentials
		}
		tag = opInvite
	}
	if p.Mode == "enroll" {
		var err error
		key, err = privateSigner(p.EnrollmentKey)
		if err != nil {
			return err
		}
		csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
		if err != nil {
			return errCredentials
		}
		id := make([]byte, 18)
		rand.Read(id[:16])
		binary.BigEndian.PutUint16(id[16:], uint16(len(body)))
		body = append(append(id, body...), csr...)
		tag = opEnroll
	}
	if err := lifecycle.Check(ctx); err != nil {
		return err
	}
	if err := writeRecord(conn, tag, body); err != nil {
		return err
	}
	reply, data, err := readRecord(conn)
	if err != nil {
		return err
	}
	if reply == reject {
		if len(data) != 1 {
			return malformed
		}
		switch data[0] {
		case 1:
			return denied
		case 2, 3:
			return unavailable
		case 4:
			return malformed
		case 5:
			return incompatible
		default:
			return malformed
		}
	}
	if tag != opEnroll {
		if reply != ready || len(data) != 0 {
			return malformed
		}
		return nil
	}
	if reply != issued {
		return malformed
	}
	chain, err := parseChain(data)
	if err != nil {
		return err
	}
	leaf := chain[0]
	pub, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil || !bytes.Equal(pub, leaf.RawSubjectPublicKeyInfo) || leaf.IsCA {
		return denied
	}
	roots := x509.NewCertPool()
	ca, err := readLimited(p.IssuerCert, 1<<20)
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return errCredentials
	}
	inter := x509.NewCertPool()
	var output []byte
	for i, cert := range chain {
		if i != 0 {
			inter.AddCert(cert)
		}
		output = append(output, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})...)
	}
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return denied
	}
	if err = lifecycle.Check(ctx); err != nil {
		return err
	}
	if err = commitFile(p.CertificateOut, output); err != nil {
		return err
	}
	return enrolled
}
func admissionSocket(ctx context.Context, conn net.Conn, fn func() error) error {
	tlsConn, ok := conn.(*tls.Conn)
	if !ok || tlsConn.ConnectionState().NegotiatedProtocol != admissionALPN {
		return incompatible
	}
	// SSH forwarded channels may not implement SetDeadline. Closing the
	// carrier also interrupts the record reader on those streams.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := lifecycle.Check(ctx); err != nil {
		return err
	}
	err := fn()
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}
