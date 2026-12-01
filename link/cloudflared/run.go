package cloudflared

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/arcships/rutis-network/link/lifecycle"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func loopback(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

var errCredentials = errors.New("invalid-credentials")

func finishAttempt(a *lifecycle.Attempt, err error) {
	if errors.Is(err, errCredentials) {
		a.Finish("invalid-credentials")
		return
	}
	a.Complete(err)
}

func readSecret(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errCredentials
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errCredentials
	}
	defer file.Close()
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	value := strings.TrimSpace(string(data))
	if err != nil || len(data) > limit || value == "" || strings.ContainsAny(value, "\r\n\x00") {
		return "", errCredentials
	}
	return value, nil
}

func validSecret(value string) bool {
	return len(value) > 0 && len(value) <= 16<<10 && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00")
}

func (c *control) accessCredentials(ctx context.Context, p profile) (string, string, error) {
	if p.CredentialRef != "" {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		id, secret, err := c.cfg.providers.AccessToken(ctx, p.CredentialRef, p.Hostname)
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if err != nil || !validSecret(id) || !validSecret(secret) {
			return "", "", errCredentials
		}
		return id, secret, nil
	}
	id, err := readSecret(p.ClientIDFile)
	if err != nil {
		return "", "", err
	}
	secret, err := readSecret(p.ClientSecretFile)
	return id, secret, err
}

// Explicit environment: neither an inherited TUNNEL_TOKEN nor debugging flags
// should override the row's settings. Child stdout is reserved for stream data.
func command(ctx context.Context, binary string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = []string{}
	for _, name := range []string{"PATH", "HOME", "TMPDIR", "SystemRoot", "USERPROFILE", "TEMP", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	return cmd
}

func (c *control) tcpStatus(ctx context.Context) (tcpState, error) {
	state, err := c.tcp.Status(ctx)
	if err != nil {
		return tcpState{}, errors.New("tcp-status-failed")
	}
	c.update(func(s *snapshot) {
		s.TCPPhase, s.TCPError, s.TCPRetryAt = state.Phase, state.LastError, state.RetryAt
	})
	return state, nil
}

func (c *control) startTCP(ctx context.Context, port int, p profile) error {
	state, err := c.tcpStatus(ctx)
	if err != nil {
		return err
	}
	role := "listen"
	patch := map[string]any{"port": port}
	if c.cfg.Role == "dial" {
		role = "dial"
		patch["host"], patch["reconnect"] = "127.0.0.1", true
		if state.SecurityMode == "" || state.SecurityMode == "mtls" {
			if p.ServerName == "" {
				return errors.New("origin servername required for mTLS")
			}
			patch["servername"] = p.ServerName
		}
	}
	if c.lease != nil {
		c.ownsTCP = true // Release with our instance ID is safe even if the claim reply is lost.
		if err := c.lease.Claim(ctx, c.claimID, role, patch); err != nil {
			return errors.New("tcp-claim-failed")
		}
	} else {
		// Older TCP controls support explicitly stopped, dedicated rows.
		if state.Role != role || state.Desired != "stopped" {
			return errors.New("tcp-instance-not-idle-or-wrong-role")
		}
		if err := c.tcp.Configure(ctx, patch); err != nil {
			return errors.New("tcp-configure-failed")
		}
		c.ownsTCP = true // Start may have taken effect even if its reply is lost.
		if err := c.tcp.Start(ctx); err != nil {
			return errors.New("tcp-start-failed")
		}
	}
	if role == "listen" {
		for {
			state, err := c.tcpStatus(ctx)
			if err != nil {
				return err
			}
			if state.Phase == "listening" && state.BoundPort == port {
				break
			}
			if state.Phase == "failed" || !delay(ctx, 50*time.Millisecond) {
				return errors.New("tcp-listen-failed")
			}
		}
	}
	return nil
}

func delay(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *control) run(ctx context.Context, name string) error {
	binary := c.cfg.Binary
	if binary == "" {
		binary = "cloudflared"
	}
	binary, err := exec.LookPath(binary)
	if err != nil {
		return errors.New("binary-unavailable")
	}
	var listener net.Listener
	port := c.cfg.OriginPort
	p := c.cfg.Profiles[name]
	if c.cfg.Role == "dial" {
		listener, err = (&net.ListenConfig{}).Listen(ctx, "tcp4", loopback(*c.cfg.ForwardPort))
		if err != nil {
			if errors.Is(err, syscall.EADDRINUSE) {
				return errors.New("address-in-use")
			}
			return errors.New("bind-failed")
		}
		defer listener.Close()
		bound := listener.Addr().(*net.TCPAddr).Port
		port = &bound
		c.update(func(s *snapshot) { s.BoundPort = bound })
	}
	if c.tcp != nil {
		if err := c.startTCP(ctx, *port, p); err != nil {
			return err
		}
		watchCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for delay(watchCtx, time.Second) {
				if _, err := c.tcpStatus(watchCtx); err != nil && watchCtx.Err() == nil {
					c.update(func(s *snapshot) { s.TCPPhase, s.TCPError = "unknown", "tcp-status-failed" })
				}
			}
		}()
		defer func() { cancel(); <-done }()
	}
	if listener != nil {
		return c.forward(ctx, listener, binary, p)
	}
	return c.connector(ctx, binary)
}

func (c *control) forward(ctx context.Context, listener net.Listener, binary string, p profile) error {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	closeOnStop := context.AfterFunc(ctx, func() { listener.Close() })
	defer func() { cancel(); listener.Close(); workers.Wait(); closeOnStop() }()
	c.update(func(s *snapshot) { s.Phase = "listening" })
	// A dial row owns one stream. A stalled local caller cannot fan out
	// cloudflared processes or queue up additional sessions.
	slot := make(chan struct{}, 1)
	for {
		conn, err := listener.Accept()
		if err != nil {
			return errors.New("accept-ended")
		}
		select {
		case slot <- struct{}{}:
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { <-slot }()
				err := c.stream(ctx, conn, binary, p)
				c.update(func(s *snapshot) {
					s.Process = "stopped"
					if err != nil && ctx.Err() == nil {
						s.LastError = err.Error()
					}
				})
			}()
		default:
			conn.Close()
		}
	}
}

func (c *control) stream(ctx context.Context, conn net.Conn, binary string, p profile) (result error) {
	defer conn.Close()
	grant := p.CredentialRef
	if grant == "" {
		grant = p.Hostname
	}
	a, err := lifecycle.Start(ctx, c.life, grant)
	if err != nil {
		return err
	}
	ctx = a
	defer func() { finishAttempt(a, result) }()
	id, secret, err := c.accessCredentials(ctx, p)
	if err != nil {
		return err
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := command(streamCtx, binary, "access", "tcp", "--hostname", p.Hostname)
	cmd.Env = append(cmd.Env, "TUNNEL_SERVICE_TOKEN_ID="+id, "TUNNEL_SERVICE_TOKEN_SECRET="+secret)
	input, err := cmd.StdinPipe()
	if err != nil {
		return errors.New("pipe-failed")
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("pipe-failed")
	}
	defer output.Close()
	if err := a.Check(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return errors.New("child-start-failed")
	}
	a.Forwarding()
	c.update(func(s *snapshot) { s.Process = "running" })
	// The first EOF closes the whole link, including the other copy operation.
	finish := sync.OnceFunc(func() {
		cancel()
		conn.Close()
		input.Close()
		output.Close()
	})
	stop := context.AfterFunc(ctx, finish)
	inputDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(input, conn)
		finish()
		close(inputDone)
	}()
	_, _ = io.Copy(conn, output)
	finish()
	<-inputDone
	stop()
	_ = cmd.Wait()
	return errors.New("stream-ended")
}

var edgeHTTP = &http.Client{
	Transport: &http.Transport{DisableKeepAlives: true}, Timeout: time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

var yes, no = true, false

// The supported CLI versions print this info-level record even before the
// first edge connection. stderr is a pipe, so cloudflared omits ANSI colors.
var connectorIDLog = regexp.MustCompile(`^\S+ INF Generated Connector ID: ([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

func edgeReadiness(ctx context.Context, port int, connectorID string) *bool {
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+loopback(port)+"/ready", nil)
	resp, err := edgeHTTP.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var body struct {
		ConnectorID string `json:"connectorId"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body); err != nil || body.ConnectorID != connectorID {
		return nil
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return &yes
	case http.StatusServiceUnavailable:
		return &no
	default:
		return nil
	}
}

func (c *control) pollEdge(ctx context.Context, port int, connectorID string) {
	for ctx.Err() == nil {
		ready := edgeReadiness(ctx, port, connectorID)
		c.update(func(s *snapshot) { s.EdgeReady = ready })
		if !delay(ctx, time.Second) {
			break
		}
	}
}

// cloudflared announces its per-process UUID on stderr before binding /ready.
// Only that UUID can identify the current attempt on a shared loopback host.
func (c *control) monitorConnector(ctx context.Context, logs io.Reader, port int) error {
	ctx, cancel := context.WithCancel(ctx)
	var probe sync.WaitGroup
	defer func() {
		cancel()
		probe.Wait()
		c.update(func(s *snapshot) { s.EdgeReady = nil })
	}()
	result := errors.New("connector-exited")
	reader := bufio.NewReader(logs)
	var probing, continuation bool
	for {
		line, partial, err := reader.ReadLine()
		if err != nil {
			return result
		}
		// Discard oversized log records without buffering or forwarding their contents.
		skip := partial || continuation
		continuation = partial
		if skip {
			continue
		}
		if bytes.Contains(line, []byte(" ERR Error opening metrics server listener")) {
			result = errors.New("metrics-bind-failed")
		}
		if probing {
			continue
		}
		if match := connectorIDLog.FindSubmatch(line); match != nil {
			id := string(match[1])
			probing = true
			probe.Add(1)
			go func() { defer probe.Done(); c.pollEdge(ctx, port, id) }()
		}
	}
}

func connectorCommand(ctx context.Context, binary, tokenFile string, metricsPort int) *exec.Cmd {
	// An explicit empty config disables cloudflared's default YAML lookup. A
	// token in that YAML would otherwise take precedence over --token-file.
	args := []string{"tunnel", "--config=", "--no-autoupdate", "--metrics", loopback(metricsPort), "run"}
	if tokenFile != "" {
		args = append(args, "--token-file", tokenFile)
	}
	return command(ctx, binary, args...)
}

func (c *control) runConnector(ctx context.Context, binary string) (resultErr error) {
	grant := c.cfg.CredentialRef
	if grant == "" {
		grant = "connector"
	}
	a, err := lifecycle.Start(ctx, c.life, grant)
	if err != nil {
		return err
	}
	ctx = a
	defer func() { finishAttempt(a, resultErr) }()
	metricsPort := 0
	if c.cfg.MetricsPort != nil {
		metricsPort = *c.cfg.MetricsPort
	}
	cmd := connectorCommand(ctx, binary, c.cfg.TunnelTokenFile, metricsPort)
	if c.cfg.CredentialRef != "" {
		acquire, cancel := context.WithTimeout(ctx, 10*time.Second)
		token, err := c.cfg.providers.TunnelToken(acquire, c.cfg.CredentialRef)
		acquireErr := acquire.Err()
		cancel()
		if acquireErr != nil {
			return acquireErr
		}
		if err != nil || !validSecret(token) {
			return errCredentials
		}
		cmd.Env = append(cmd.Env, "TUNNEL_TOKEN="+token)
	} else if _, err := readSecret(c.cfg.TunnelTokenFile); err != nil {
		return err
	}
	var logs io.ReadCloser
	if c.cfg.MetricsPort != nil {
		var err error
		if logs, err = cmd.StderrPipe(); err != nil {
			return errors.New("pipe-failed")
		}
	}
	if err := a.Check(); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return errors.New("child-start-failed")
	}
	a.Forwarding()
	c.update(func(s *snapshot) { s.Phase, s.Process, s.RetryAt, s.LastError = "running", "running", "", "" })
	result := errors.New("connector-exited")
	if logs != nil {
		stop := context.AfterFunc(ctx, func() { logs.Close() })
		result = c.monitorConnector(ctx, logs, metricsPort)
		stop()
	}
	_ = cmd.Wait()
	return result
}

func (c *control) connector(ctx context.Context, binary string) error {
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		grant := c.cfg.CredentialRef
		if grant == "" {
			grant = "connector"
		}
		if err := c.life.WaitAllowed(ctx, grant); err != nil {
			return err
		}
		started := time.Now()
		err := c.runConnector(ctx, binary)
		if ctx.Err() != nil {
			break
		}
		if time.Since(started) >= time.Minute {
			backoff = 500 * time.Millisecond
		}
		c.update(func(s *snapshot) {
			s.Phase, s.Process, s.LastError, s.EdgeReady = "retrying", "stopped", err.Error(), nil
			s.RetryAt = time.Now().Add(backoff).UTC().Format(time.RFC3339Nano)
		})
		if !delay(ctx, backoff) {
			break
		}
		backoff = min(2*backoff, 30*time.Second)
	}
	return ctx.Err()
}
