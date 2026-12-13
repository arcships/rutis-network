package usbmuxd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const phone = "00008110-12345678abcdef00"

func fakeTool(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestPairingIsExplicitAndLocal(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	check := func(want string) {
		t.Helper()
		err := probe(t.Context(), phone)
		if err == nil || err.Error() != want {
			t.Fatal(err, want)
		}
	}
	check("idevice-id-missing")
	fakeTool(t, "idevice_id", "echo "+phone+"0")
	check("device-unavailable")
	fakeTool(t, "idevice_id", `[ "$1" = "-l" ] || exit 7
echo '`+phone+`'`)
	check("idevicepair-missing")
	fakeTool(t, "idevicepair", "echo private-output >&2; exit 1")
	check("pairing-unconfirmed")
	fakeTool(t, "idevicepair", `[ "$#" = 3 ] && [ "$1" = -u ] && [ "$2" = "`+phone+`" ] && [ "$3" = validate ]`)
	if err := probe(t.Context(), phone); err != nil {
		t.Fatal(err)
	}
	if _, err := startProxy(t.Context(), phone, 7443); err == nil || err.Error() != "iproxy-missing" {
		t.Fatal(err)
	}
}

func TestEarlyExitAndCancellationReapChild(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	fakeTool(t, "iproxy", "exit 1")
	p, err := startProxy(t.Context(), phone, 7443)
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop()
	if conn, err := p.dial(t.Context()); err != proxyExit {
		t.Fatal(conn, err)
	}

	fakeTool(t, "iproxy", "exec /bin/sleep 30")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p, err = startProxy(ctx, phone, 7443)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-time.After(3 * time.Second):
		t.Fatal("child still running")
	case <-p.exited:
	}
	p.stop()
}

func TestExactDeviceID(t *testing.T) {
	for _, id := range []string{phone, strings.Repeat("a", 40)} {
		if !deviceID.MatchString(id) {
			t.Fatal(id)
		}
	}
	for _, id := range []string{"", phone[:8], phone + " ", phone + "\n", "--network"} {
		if deviceID.MatchString(id) {
			t.Fatal(id)
		}
	}
}
