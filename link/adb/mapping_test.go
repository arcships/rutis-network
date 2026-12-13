package adb

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSelectTransport(t *testing.T) {
	for _, tc := range []struct {
		line, id string
		want     error
	}{
		{"", "", absent},
		{"phone unauthorized transport_id:1", "", unauthorized},
		{"phone offline transport_id:1", "", offline},
		{"phone device usb:1-3 product:foo transport_id:83", "83", nil},
	} {
		run := func(_ context.Context, args ...string) (string, error) {
			if strings.Join(args, " ") != "devices -l" {
				t.Fatal(args)
			}
			return "List of devices attached\nphone-2 device transport_id:42\n" + tc.line, nil
		}
		got, err := device(t.Context(), run, "phone")
		if got != tc.id || !errors.Is(err, tc.want) {
			t.Fatal(tc.line, got, err)
		}
	}
}

func TestCleanupOnlyOwnedMapping(t *testing.T) {
	for _, tc := range []struct{ direction, id, line, removal string }{
		{"forward", "7", "phone tcp:1234 tcp:7443", "tcp:1234"},
		{"forward", "7", "other tcp:1234 tcp:7443", ""},
		{"forward", "8", "phone tcp:1234 tcp:7443", ""},
		{"forward", "7", "phone tcp:1234 tcp:9999", ""},
		{"reverse", "7", "host-19 tcp:7443 tcp:1234", "tcp:7443"},
		{"reverse", "7", "host-19 tcp:7443 tcp:9999", ""},
		{"reverse", "7", "", ""},
	} {
		var removed string
		run := func(_ context.Context, args ...string) (string, error) {
			prefix := "-t 7 " + tc.direction
			switch strings.Join(args, " ") {
			case "devices -l":
				return "phone device transport_id:" + tc.id, nil
			case prefix + " --list":
				return tc.line, nil
			case prefix + " --remove " + tc.removal:
				removed = args[4]
				return "", nil
			default:
				t.Fatalf("unexpected command %q", args)
				return "", nil
			}
		}
		m := mapping{run: run, serial: "phone", id: "7", direction: tc.direction, localPort: 1234, devicePort: 7443}
		if err := m.remove(); err != nil || removed != tc.removal {
			t.Fatal(tc, removed, err)
		}
	}
}

func TestNoRebindAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := mapping{serial: "phone", id: "3", direction: "forward", devicePort: 7443}
	m.run = func(tx context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "-t 3 forward --no-rebind tcp:0 tcp:7443" {
			t.Fatal(args)
		}
		cancel()
		if _, ok := tx.Deadline(); !ok || tx.Err() != nil {
			t.Fatal("lost bounded mapping transaction")
		}
		return "45001", nil
	}
	if err := m.install(ctx); err != nil || m.localPort != 45001 {
		t.Fatal(err, m.localPort)
	}
}

func TestReverseDoesNotClaimBusyPort(t *testing.T) {
	m := mapping{serial: "phone", id: "1", direction: "reverse", devicePort: 7443, localPort: 1234}
	m.run = func(_ context.Context, args ...string) (string, error) {
		if strings.Join(args, " ") != "-t 1 reverse --list" {
			t.Fatal(args)
		}
		return "host-23 tcp:7443 tcp:1234", nil
	}
	if err := m.install(t.Context()); err != conflict {
		t.Fatal(err)
	}
}

func TestRejectBadConfigAndMissingTools(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := device(t.Context(), adbCommand, "phone"); !errors.Is(err, missing) {
		t.Fatal(err)
	}
	valid := config{Direction: "forward", Serial: "phone", DevicePort: 7443, CA: "ca", Cert: "cert", Key: "key"}
	if err := valid.validate(); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*config){
		func(c *config) { c.Serial = "localhost:1234" },
		func(c *config) { c.Serial = "" },
		func(c *config) { c.DevicePort = 0 },
		func(c *config) { c.DevicePort = 65536 },
		func(c *config) { c.Direction = "invalid" },
		func(c *config) { c.CA = "" },
		func(c *config) { c.StatusService = "s"; c.LifecycleService = "s" },
	} {
		c := valid
		edit(&c)
		if c.validate() == nil {
			t.Fatalf("invalid config accepted: %#v", c)
		}
	}
}
