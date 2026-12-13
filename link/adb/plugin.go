package adb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/arcships/rutis-network/link/lifecycle"
	"github.com/arcships/rutis-network/link/tcp"
	"github.com/arcships/rutis/go/rutis"
)

type config struct {
	Serial           string `json:"serial"`
	Direction        string `json:"direction"`
	DevicePort       int    `json:"devicePort"`
	CA               string `json:"ca"`
	Cert             string `json:"cert"`
	Key              string `json:"key"`
	ServerName       string `json:"servername,omitempty"`
	StatusService    string `json:"statusService,omitempty"`
	LifecycleService string `json:"lifecycleService,omitempty"`
}

func (c config) policy() tcp.StreamPolicy {
	return tcp.StreamPolicy{CA: c.CA, Cert: c.Cert, Key: c.Key, Admission: &tcp.AdmissionPolicy{Mode: "open"}}
}

func (c config) validate() error {
	if c.Serial == "" || strings.ContainsAny(c.Serial, " \n\r\t:\x00") || strings.Contains(c.Serial, "._adb-tls-connect.") || c.DevicePort < 1 || c.DevicePort > 65535 {
		return errors.New("expected USB serial and devicePort 1..65535")
	}
	if c.Direction != "forward" && c.Direction != "reverse" {
		return errors.New("expected forward or reverse")
	}
	if c.Direction == "reverse" && c.ServerName != "" {
		return errors.New("servername is for forward only")
	}
	if c.StatusService != "" && c.StatusService == c.LifecycleService {
		return errors.New("use distinct local services")
	}
	return c.policy().Validate(c.Direction == "forward")
}

type snapshot struct {
	Phase     string `json:"phase"`
	LocalPort int    `json:"localPort,omitempty"`
	LastError string `json:"lastError,omitempty"`
}
type link struct {
	config
	run      command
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
	s := snapshot{phase, port, code}
	l.mu.Lock()
	defer l.mu.Unlock()
	if s != l.state {
		l.state = s
		fmt.Fprintf(os.Stderr, "link/adb %s devicePort=%d %s localPort=%d %s\n", l.Direction, l.DevicePort, phase, port, code)
	}
}

var Plugin = rutis.Define(rutis.Plugin[config]{
	Name: "link-adb", Inject: []string{"rutis/sessions"},
	Schema: schema(), Apply: apply,
})

func apply(row *rutis.Ctx, c config) error {
	if err := c.validate(); err != nil {
		return err
	}
	if c.StatusService != "" && !lifecycle.Isolated(row, c.StatusService) {
		return errors.New("statusService requires local isolate")
	}
	life, err := lifecycle.Bind(row, c.LifecycleService)
	if err != nil {
		return err
	}
	l := &link{config: c, run: adbCommand, life: life, state: snapshot{Phase: "starting"}}
	if err = row.Use("rutis/sessions", &l.sessions); err != nil {
		return err
	}
	if c.StatusService != "" {
		row.Provide(c.StatusService, l)
	}
	row.Go(l.serve)
	return nil
}

func schema() map[string]any {
	text := map[string]any{"type": "string", "minLength": 1}
	return map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"serial", "direction", "devicePort", "ca", "cert", "key"},
		"properties": map[string]any{
			"serial": text, "direction": map[string]any{"enum": []string{"forward", "reverse"}},
			"devicePort": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
			"ca":         text, "cert": text, "key": text, "servername": text,
			"statusService": text, "lifecycleService": text,
		},
	}
}

func (l *link) serve(ctx context.Context) error {
	for ctx.Err() == nil {
		err := l.attempt(ctx)
		if ctx.Err() != nil {
			break
		}
		code := "connection-closed"
		if err != nil {
			code = err.Error()
		}
		l.set("retrying", 0, code)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	return nil
}

// One mapping, one admitted stream. Reverse owns the ephemeral desktop
// listener before publishing the device port. Never reuse a stale stream.
func (l *link) attempt(row context.Context) error {
	id, err := device(row, l.run, l.Serial)
	if err != nil {
		return err
	}
	dial := l.Direction == "forward"
	policy, err := l.policy().Prepare(dial)
	if err != nil {
		return errors.New("invalid-credentials")
	}
	m := mapping{run: l.run, id: id, serial: l.Serial, direction: l.Direction, devicePort: l.DevicePort}
	var listener net.Listener
	if !dial {
		listener, err = net.Listen("tcp4", loopback(0))
		if err != nil {
			return errors.New("listen-failed")
		}
		defer listener.Close()
		m.localPort = listener.Addr().(*net.TCPAddr).Port
	}
	if err = m.install(row); err != nil {
		return err
	}
	defer func() {
		if e := m.remove(); e != nil && !errors.Is(e, absent) {
			fmt.Fprintln(os.Stderr, "link/adb cleanup", e)
		}
	}()
	if err = m.check(row); err != nil {
		return err
	}

	ctx, stopWatcher := m.watch(row)
	defer stopWatcher()

	var raw net.Conn
	if dial {
		l.set("dialing", m.localPort, "")
		raw, err = (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "tcp4", loopback(m.localPort))
	} else {
		l.set("listening", m.localPort, "")
		stop := context.AfterFunc(ctx, func() { listener.Close() })
		raw, err = listener.Accept()
		stop()
		listener.Close()
	}
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return errors.New("port-unavailable")
	}
	defer raw.Close()
	l.set("handshaking", m.localPort, "")
	a := l.life.Begin(ctx)
	serverName := l.ServerName
	if serverName == "" {
		serverName = "localhost"
	}
	conn, err := policy.Admit(ctx, a, raw, serverName)
	if err != nil {
		code := tcp.TransportErrorCode(err)
		if ctx.Err() != nil {
			code = context.Cause(ctx).Error()
		} else if dial && (code == "connection-failed" || code == "ECONNRESET" || code == "EPIPE") {
			code = "port-unavailable"
		}
		a.Finish(code)
		return errors.New(code)
	}
	done, err := tcp.OpenAdmitted(a, row, conn, l.sessions)
	if err != nil {
		a.Finish("open-failed")
		return errors.New("open-failed")
	}
	l.set("connected", m.localPort, "")
	err = <-done
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return errors.New(tcp.TransportErrorCode(err))
}
