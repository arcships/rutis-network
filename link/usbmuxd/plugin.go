package usbmuxd

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
)

type config struct {
	UDID             string `json:"udid"`
	DevicePort       int    `json:"devicePort"`
	CA               string `json:"ca"`
	Cert             string `json:"cert"`
	Key              string `json:"key"`
	ServerName       string `json:"servername,omitempty"`
	StatusService    string `json:"statusService,omitempty"`
	LifecycleService string `json:"lifecycleService,omitempty"`
}

var deviceID = regexp.MustCompile(`^([0-9a-fA-F]{40}|[0-9a-fA-F]{8}-[0-9a-fA-F]{16})$`)

func schema() map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	return map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"udid", "devicePort", "ca", "cert", "key"},
		"properties": map[string]any{
			"udid":       map[string]any{"type": "string", "pattern": deviceID.String()},
			"devicePort": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
			"ca":         text, "cert": text, "key": text, "servername": text,
			"statusService": text, "lifecycleService": text,
		},
	}
}

type snapshot struct {
	Phase     string `json:"phase"`
	LocalPort int    `json:"localPort,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

type link struct {
	config
	policy   tcp.StreamPolicy
	sessions tcp.Sessions
	life     *lifecycle.Row
	mu       sync.Mutex
	state    snapshot
}

func (l *link) Status() snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.state
}

func (l *link) set(phase string, port int, code string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := snapshot{phase, port, code}
	if s != l.state {
		l.state = s
		fmt.Fprintf(os.Stderr, "link/usbmuxd devicePort=%d %s localPort=%d %s\n", l.DevicePort, phase, port, code)
	}
}

var Plugin = rutis.Define(rutis.Plugin[config]{
	Name: "link-usbmuxd", Inject: []string{"rutis/sessions"}, Schema: schema(), Apply: apply,
})

func apply(row *rutis.Ctx, c config) error {
	if !deviceID.MatchString(c.UDID) || c.DevicePort < 1 || c.DevicePort > 65535 {
		return errors.New("invalid UDID or devicePort")
	}
	if c.StatusService != "" && (!lifecycle.Isolated(row, c.StatusService) || c.StatusService == c.LifecycleService) {
		return errors.New("statusService requires a distinct local isolate")
	}
	if c.ServerName == "" {
		c.ServerName = "localhost"
	}
	policy := tcp.StreamPolicy{CA: c.CA, Cert: c.Cert, Key: c.Key, Admission: &tcp.AdmissionPolicy{Mode: "open"}}
	if err := policy.Validate(true); err != nil {
		return err
	}
	life, err := lifecycle.Bind(row, c.LifecycleService)
	if err != nil {
		return err
	}
	l := &link{config: c, policy: policy, life: life, state: snapshot{Phase: "starting"}}
	if err = row.Use("rutis/sessions", &l.sessions); err != nil {
		return err
	}
	if c.StatusService != "" {
		row.Provide(c.StatusService, l)
	}
	row.Go(l.serve)
	return nil
}

func (l *link) serve(ctx context.Context) error {
	for ctx.Err() == nil {
		code := l.connect(ctx)
		if ctx.Err() != nil {
			break
		}
		l.set("retrying", 0, code)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}

func (l *link) connect(row context.Context) string {
	if err := probe(row, l.UDID); err != nil {
		return err.Error()
	}
	policy, err := l.policy.Prepare(true)
	if err != nil {
		return "invalid-credentials"
	}
	p, err := startProxy(row, l.UDID, l.DevicePort)
	if err != nil {
		return err.Error()
	}
	defer p.stop()
	l.set("forwarding", p.port, "")
	raw, err := p.dial(row)
	if err != nil {
		return err.Error()
	}
	defer raw.Close()

	// Loss of the child fences even an already admitted stream. Join this
	// watcher and reap exactly this child before allowing another attempt.
	ctx, cancel := context.WithCancelCause(row)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-p.exited:
			cancel(proxyExit)
		case <-ctx.Done():
		}
	}()
	defer func() { cancel(nil); <-stopped }()
	code := l.open(ctx, row, policy, raw, p.port)
	select {
	case <-p.exited:
		return proxyExit.Error()
	default:
		return code
	}
}

func (l *link) open(ctx, row context.Context, policy *tcp.StreamAdmission, raw net.Conn, port int) string {
	a := l.life.Begin(ctx)
	l.set("handshaking", port, "")
	conn, err := policy.Admit(ctx, a, raw, l.ServerName)
	if err != nil {
		code := tcp.TransportErrorCode(err)
		switch code {
		case "ECONNRESET", "EPIPE", "connection-failed":
			code = noPort.Error()
		}
		a.Finish(code)
		return code
	}
	done, err := tcp.OpenAdmitted(a, row, conn, l.sessions)
	if err != nil {
		a.Finish("open-failed")
		return "open-failed"
	}
	l.set("connected", port, "")
	return tcp.TransportErrorCode(<-done)
}
