package linkssh

import (
	"context"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"io"
	"net"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/arcships/rutis-network/link/tcp"
	"github.com/skeema/knownhosts"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

var (
	errCredentials = errors.New("invalid-credentials")
	errHostKey     = errors.New("ssh-host-key-rejected")
	errHandshake   = errors.New("ssh-handshake-failed")
	errListen      = errors.New("ssh-listen-failed")
	errForward     = errors.New("ssh-forward-denied")
	errTarget      = errors.New("ssh-target-unavailable")
	errAlgorithms  = errors.New("incompatible-ssh")
)

// Closing a dial stream releases its dedicated SSH socket. A listen stream
// closes only its own channel on the shared SSH connection.
type sessionStream struct {
	net.Conn
	transport net.Conn
}

func (t *sessionStream) Close() error { return t.transport.Close() }

func (p profile) hostVerifier(address string) (ssh.HostKeyCallback, []string, error) {
	if !p.validTrust() {
		return nil, nil, errCredentials
	}
	if p.HostKeySHA256 != "" {
		return func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != p.HostKeySHA256 {
				return errHostKey
			}
			return nil
		}, nil, nil
	}
	hosts, err := knownhosts.NewDB(p.KnownHosts)
	if err != nil {
		return nil, nil, errCredentials
	}
	return hosts.HostKeyCallback(), hosts.HostKeyAlgorithms(address), nil
}

func authenticate(ctx context.Context, raw net.Conn, address string, p profile) (*ssh.Client, error) {
	trust, pinned, err := p.hostVerifier(address)
	if err != nil {
		return nil, err
	}
	var auth ssh.AuthMethod
	if p.signer != nil {
		signer, err := p.signer(ctx)
		if err != nil {
			return nil, errCredentials
		}
		auth = ssh.PublicKeys(signer)
	} else if p.IdentityFile != "" {
		key, err := os.ReadFile(p.IdentityFile)
		if err != nil {
			return nil, errCredentials
		}
		signer, err := ssh.ParsePrivateKey(key)
		if err != nil {
			return nil, errCredentials
		}
		auth = ssh.PublicKeys(signer)
	} else {
		socket, err := (&net.Dialer{}).DialContext(ctx, "unix", os.Getenv("SSH_AUTH_SOCK"))
		if err != nil {
			return nil, errCredentials
		}
		defer socket.Close()
		stop := context.AfterFunc(ctx, func() { socket.Close() })
		defer stop()
		auth = ssh.PublicKeysCallback(agent.NewClient(socket).Signers)
	}
	// Prefer a pinned key on multi-key servers. Keep other supported host
	// algorithms available for certificates signed by a trusted host CA.
	algorithms := ssh.SupportedAlgorithms()
	hostKeys := algorithms.HostKeys
	sort.SliceStable(hostKeys, func(i, j int) bool {
		return slices.Contains(pinned, hostKeys[i]) && !slices.Contains(pinned, hostKeys[j])
	})
	cfg := &ssh.ClientConfig{
		User:              p.User,
		Auth:              []ssh.AuthMethod{auth},
		HostKeyAlgorithms: hostKeys,
		Config:            ssh.Config{KeyExchanges: algorithms.KeyExchanges, Ciphers: algorithms.Ciphers, MACs: algorithms.MACs},
		HostKeyCallback: func(host string, addr net.Addr, key ssh.PublicKey) error {
			if err := trust(host, addr, key); err != nil {
				return errHostKey
			}
			return nil
		},
	}
	conn, channels, requests, err := ssh.NewClientConn(raw, address, cfg)
	if err != nil {
		var alg *ssh.AlgorithmNegotiationError
		switch {
		case errors.Is(err, errHostKey):
			return nil, errHostKey
		case errors.As(err, &alg):
			return nil, errAlgorithms
		case tcp.TransportErrorCode(err) != "connection-failed":
			return nil, err
		default:
			// x/crypto has no structured client-side user-auth rejection.
			return nil, errHandshake
		}
	}
	return ssh.NewClient(conn, channels, requests), nil
}

// open bounds SSH negotiation and the first channel or remote bind request.
// Each row owns a dedicated SSH connection. Reverse roles share it among their streams.
func (c *control) open(run context.Context, e endpoint) (done <-chan error, err error) {
	a, err := lifecycle.Start(run, c.life, e.Profile)
	if err != nil {
		return nil, err
	}
	run = a
	defer func() {
		if errors.Is(err, errHostKey) {
			a.Finish(errHostKey.Error())
		} else if err != nil {
			a.Complete(err)
		} else {
			a.Forwarding()
			done = a.Join(done)
		}
	}()
	ctx, cancel := context.WithTimeout(run, 10*time.Second)
	defer cancel()
	p := c.profiles[e.Profile]
	c.update(func(s *snapshot) {
		s.Phase, s.RetryAt = "dialing", ""
		s.EndpointAuth = ""
		if p.Inner != nil && p.Inner.Security != nil && (p.Inner.Security.Mode == "plain" || p.Inner.Security.VerifyServer == "none") {
			s.EndpointAuth = "none"
		}
	})
	var admission *tcp.StreamAdmission
	if c.role != tunnelRole {
		admission, err = p.innerPolicy().Prepare(c.role == dialRole)
		if err != nil {
			return nil, err
		}
	}
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", e.SSHAddress)
	if err != nil {
		return nil, err
	}
	c.update(func(s *snapshot) {
		s.Phase = "handshaking"
		s.LocalAddress, s.RemoteAddress = raw.LocalAddr().String(), raw.RemoteAddr().String()
	})
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	defer func() {
		if err != nil {
			raw.Close()
			if ctx.Err() != nil {
				err = ctx.Err()
			}
		}
	}()
	client, err := authenticate(ctx, raw, e.SSHAddress, p)
	if err != nil {
		return nil, err
	}
	if c.role != dialRole {
		ln, err := client.Listen("tcp", e.ListenAddress)
		if err != nil {
			return nil, errListen
		}
		if !stop() {
			return nil, ctx.Err()
		}
		return c.serveReverse(run, client, ln, admission, e.LocalTarget), nil
	}
	stream, err := dialStream(ctx, client, e)
	if err != nil {
		return nil, err
	}
	inner := c.beginStream(run)
	deadline, _ := ctx.Deadline()
	handshake, finishHandshake := context.WithDeadline(inner, deadline)
	serverName := e.ServerName
	if serverName == "" {
		host, _, _ := net.SplitHostPort(e.TargetAddress)
		serverName, _, _ = strings.Cut(host, "%")
	}
	conn, err := admission.Admit(handshake, inner, stream, serverName)
	finishHandshake()
	if err == nil && !stop() {
		err = ctx.Err()
	}
	if err != nil {
		inner.Finish(errorCode(err))
		return nil, err
	}
	done, err = tcp.OpenAdmitted(inner, c.row, &sessionStream{Conn: conn, transport: raw}, c.sessions)
	if err != nil {
		inner.Finish(errorCode(err))
		return nil, err
	}
	c.update(func(s *snapshot) { s.Phase, s.LastError = "connected", "" })
	return done, nil
}

func (c *control) beginStream(ctx context.Context) *lifecycle.Attempt {
	life := c.life
	if life == nil {
		life = lifecycle.New()
	}
	return life.Begin(ctx)
}

func dialStream(ctx context.Context, client *ssh.Client, e endpoint) (net.Conn, error) {
	stream, err := client.DialContext(ctx, "tcp", e.TargetAddress)
	if err != nil {
		var reject *ssh.OpenChannelError
		if errors.As(err, &reject) {
			switch reject.Reason {
			case ssh.Prohibited, ssh.UnknownChannelType:
				return nil, errForward
			case ssh.ConnectionFailed:
				return nil, errTarget
			}
		}
		return nil, err
	}
	return stream, nil
}

func errorCode(err error) string {
	if errors.Is(err, lifecycle.ErrRevoked) {
		return "revoked"
	}
	if errors.Is(err, io.EOF) {
		return "connection-closed"
	}
	for _, code := range []error{errCredentials, errHostKey, errHandshake, errForward, errTarget, errAlgorithms, errListen} {
		if errors.Is(err, code) {
			return code.Error()
		}
	}
	return tcp.TransportErrorCode(err)
}

func retryDelay(code string, backoff time.Duration) time.Duration {
	switch code {
	case "admission-denied", "admission-malformed", "incompatible-admission", "pin-mismatch", "online-expired", "revoked", "ssh-host-key-rejected", "ssh-forward-denied", "incompatible-ssh", "incompatible-tls":
		return 0
	case "invalid-credentials", "ssh-handshake-failed", "certificate-rejected":
		return 30 * time.Second
	default:
		return backoff
	}
}
