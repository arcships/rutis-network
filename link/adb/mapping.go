// Package adb connects a single authorized Android USB transport to a rutis row.
package adb

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

var (
	missing      = errors.New("adb-missing")
	unavailable  = errors.New("adb-unavailable")
	absent       = errors.New("device-absent")
	unauthorized = errors.New("device-unauthorized")
	offline      = errors.New("device-offline")
	conflict     = errors.New("mapping-conflict")
	lost         = errors.New("mapping-lost")
)

type command func(context.Context, ...string) (string, error)

func adbCommand(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "adb", args...)
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return "", missing
	}
	if err != nil {
		return "", unavailable
	}
	return strings.TrimSpace(string(out)), nil
}

// Resolve the configured serial each time a device arrives. Transport IDs
// keep a delayed operation from reaching a replacement with the same serial.
func device(ctx context.Context, run command, serial string) (string, error) {
	out, err := run(ctx, "devices", "-l")
	if err != nil {
		return "", err
	}
	var id string
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != serial {
			continue
		}
		if id != "" {
			return "", errors.New("device-ambiguous")
		}
		switch f[1] {
		case "unauthorized":
			return "", unauthorized
		case "device":
		default:
			return "", offline
		}
		for _, arg := range f[2:] {
			if v, ok := strings.CutPrefix(arg, "transport_id:"); ok {
				if n, e := strconv.ParseUint(v, 10, 64); e == nil && n > 0 {
					id = v
				}
			}
		}
		if id == "" {
			return "", errors.New("transport-id-missing")
		}
	}
	if id == "" {
		return "", absent
	}
	return id, nil
}

type mapping struct {
	run                   command
	serial, id, direction string
	localPort, devicePort int
}

func tcpPort(port int) string  { return "tcp:" + strconv.Itoa(port) }
func loopback(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func (m mapping) endpoints() (string, string) {
	local, remote := tcpPort(m.localPort), tcpPort(m.devicePort)
	if m.direction == "reverse" {
		return remote, local
	}
	return local, remote
}

func (m mapping) execute(ctx context.Context, args ...string) (string, error) {
	return m.run(ctx, append([]string{"-t", m.id, m.direction}, args...)...)
}

// Forward listings are global and include the serial. Reverse listings
// are per transport, and the first column is an opaque adbd client name.
func (m mapping) check(ctx context.Context) error {
	out, err := m.execute(ctx, "--list")
	if err != nil {
		return err
	}
	src, dst := m.endpoints()
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[1] != src {
			continue
		}
		if f[2] == dst && (m.direction == "reverse" || f[0] == m.serial) {
			return nil
		}
		return conflict
	}
	return lost
}

func (m *mapping) install(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if m.direction == "reverse" {
		// An existing reverse belongs to someone else, even if its target
		// matches. --no-rebind also covers a race after this snapshot.
		if err := m.check(ctx); !errors.Is(err, lost) {
			if err == nil {
				return conflict
			}
			return err
		}
	}
	// Let the bounded transaction return its allocated port on row unload.
	tx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	src, dst := m.endpoints()
	out, err := m.execute(tx, "--no-rebind", src, dst)
	if err != nil {
		if m.direction == "reverse" {
			if probe := m.check(ctx); probe == nil || errors.Is(probe, conflict) {
				return conflict
			}
		}
		return err
	}
	if m.direction == "forward" {
		port, e := strconv.Atoi(out)
		if e != nil || port < 1 || port > 65535 {
			return errors.New("invalid-forward-port")
		}
		m.localPort = port
	}
	return nil
}

func (m mapping) remove() error {
	// Never remove by serial alone, remove all, or overwrite a replacement.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	id, err := device(ctx, m.run, m.serial)
	if err != nil || id != m.id {
		return err
	}
	if err = m.check(ctx); err != nil {
		if errors.Is(err, lost) || errors.Is(err, conflict) {
			return nil
		}
		return err
	}
	src, _ := m.endpoints()
	_, err = m.execute(ctx, "--remove", src)
	return err
}

// Removing a mapping can leave an existing byte stream alive.
func (m mapping) watch(row context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(row)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				current, e := device(ctx, m.run, m.serial)
				if e == nil && current != m.id {
					e = lost
				}
				if e == nil {
					e = m.check(ctx)
				}
				if e != nil {
					cancel(e)
					return
				}
			}
		}
	}()
	return ctx, func() { cancel(nil); <-stopped }
}
