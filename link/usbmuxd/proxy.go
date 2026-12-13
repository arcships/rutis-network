// Package usbmuxd connects one paired USB device to a rutis row via iproxy.
package usbmuxd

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
	noDevice  = errors.New("device-unavailable")
	noPair    = errors.New("pairing-unconfirmed")
	noPort    = errors.New("port-unavailable")
	proxyExit = errors.New("iproxy-exited")
)

// Check local USB membership before validating pairing. Neither command may
// initiate pairing. Tool output can contain identifiers and stays local.
func probe(ctx context.Context, udid string) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	list := exec.CommandContext(ctx, "idevice_id", "-l")
	list.WaitDelay = 500 * time.Millisecond
	out, err := list.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("idevice-id-missing")
	}
	if err != nil {
		return errors.New("usbmuxd-unavailable")
	}
	found := false
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.TrimSpace(line) == udid {
			found = true
			break
		}
	}
	if !found {
		return noDevice
	}
	validate := exec.CommandContext(ctx, "idevicepair", "-u", udid, "validate")
	if err = validate.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("idevicepair-missing")
		}
		if ctx.Err() != nil {
			return errors.New("pairing-timeout")
		}
		return noPair
	}
	return nil
}

type proxy struct {
	address string
	port    int
	cancel  context.CancelFunc
	exited  chan struct{}
}

// iproxy needs a numeric port. The loopback reservation cannot be passed
// as an FD. A bind race must fail closed, even if another listener answers.
func startProxy(parent context.Context, udid string, devicePort int) (*proxy, error) {
	path, err := exec.LookPath("iproxy")
	if err != nil {
		return nil, errors.New("iproxy-missing")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errors.New("listen-failed")
	}
	ctx, cancel := context.WithCancel(parent)
	p := &proxy{address: ln.Addr().String(), port: ln.Addr().(*net.TCPAddr).Port, cancel: cancel, exited: make(chan struct{})}
	pair := strconv.Itoa(p.port) + ":" + strconv.Itoa(devicePort)
	cmd := exec.CommandContext(ctx, path, "-l", "-u", udid, "-s", "127.0.0.1", pair)
	ln.Close()
	if err = cmd.Start(); err != nil {
		cancel()
		return nil, errors.New("iproxy-start-failed")
	}
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

func (p *proxy) stop() {
	p.cancel()
	<-p.exited
}

// The first successful socket carries the session. A separate readiness
// connection would consume an extra accept in the device app.
func (p *proxy) dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for {
		select {
		case <-p.exited:
			return nil, proxyExit
		default:
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", p.address)
		if err == nil {
			return conn, nil
		}
		select {
		case <-p.exited:
			return nil, proxyExit
		case <-ctx.Done():
			return nil, errors.New("iproxy-not-ready")
		case <-time.After(40 * time.Millisecond):
		}
	}
}
