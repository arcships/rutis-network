package tcpoffer

import (
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/arcships/rutis-network/discovery/mdns"
)

func TestOnlyDialUniqueLocallyAdmittedOffer(t *testing.T) {
	now := time.Now()
	cfg := dialConfig{ID: "office", ServerName: "office.example"}
	permitted := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("127.0.0.0/8")}
	candidate := func(p string) mdns.Candidate {
		return mdns.Candidate{Interface: "nonexistent-interface", ExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano), Port: 9000, Description: &mdns.Description{ID: "office", Kind: "rutis.tcp", Version: 1, Params: json.RawMessage(p)}}
	}
	good := candidate(`{"host":"192.0.2.2","port":443}`)
	if target, ok := cfg.target([]mdns.Candidate{good}, permitted, now); !ok || target.String() != "192.0.2.2:443" {
		t.Fatal(target, ok)
	}
	expired := good
	expired.ExpiresAt = now.Format(time.RFC3339Nano)
	for _, list := range [][]mdns.Candidate{
		{good, good}, {expired}, {candidate(`{"host":"192.0.2.2","port":443,"serverName":"other.example"}`)},
		{candidate(`{"host":"192.0.2.2","port":0}`)}, {candidate(`{"host":"198.51.100.2","port":443}`)},
		{candidate(`{"host":"127.0.0.1","port":443}`)}, {candidate(`{"host":"untrusted.example","port":443}`)},
	} {
		if target, ok := cfg.target(list, permitted, now); ok {
			t.Fatalf("accepted %s", target)
		}
	}
}

func TestDiscoveryMatchesConfiguredTransport(t *testing.T) {
	src := source{cfg: sourceConfig{ID: "office", ServerName: "office.example"}}
	now := time.Now()
	allowed := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	for _, mode := range []string{"plain", "mtls", "", "tls"} {
		status := tcpStatus{Role: "listen", Phase: "listening", LocalAddress: "192.0.2.2:443", SecurityMode: mode}
		snap, err := src.describe(status, nil)
		if err != nil {
			t.Fatal(err)
		}
		if mode == "tls" {
			if len(snap.Offers) != 0 {
				t.Fatal("advertised unsupported TLS")
			}
			continue
		}
		if len(snap.Offers) != 1 {
			t.Fatal(snap)
		}
		candidates := []mdns.Candidate{{Description: &snap.Offers[0], ExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano)}}
		for _, local := range []string{"plain", "mtls"} {
			cfg := dialConfig{ID: "office", SecurityMode: local}
			if local == "mtls" {
				cfg.ServerName = "office.example"
			}
			_, ok := cfg.target(candidates, allowed, now)
			if ok != ((mode == "plain") == (local == "plain")) {
				t.Fatalf("advertised %s to %s: %v", mode, local, ok)
			}
		}
		status.AdmissionMode = "open"
		snap, err = src.describe(status, nil)
		if err != nil || len(snap.Offers) != 0 {
			t.Fatal(snap, err)
		}
	}
}

func TestWildcardListenerAdvertisesConcreteAddress(t *testing.T) {
	for _, tc := range []struct{ bound, host string }{
		{"0.0.0.0:40000", "192.0.2.1"}, {"[::]:40000", "2001:db8::1"},
	} {
		s := source{cfg: sourceConfig{ID: "office"}}
		status := tcpStatus{Role: "listen", Phase: "listening", SecurityMode: "plain", LocalAddress: tc.bound}
		if _, err := s.describe(status, nil); err == nil {
			t.Fatal("advertised wildcard address")
		}
		s.cfg.AdvertiseHost = tc.host
		snap, err := s.describe(status, nil)
		if err != nil || len(snap.Offers) != 1 {
			t.Fatal(snap, err)
		}
		now := time.Now()
		candidates := []mdns.Candidate{{Description: &snap.Offers[0], ExpiresAt: now.Add(time.Minute).Format(time.RFC3339Nano)}}
		target, ok := (dialConfig{ID: "office", SecurityMode: "plain"}).target(candidates, []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/32")}, now)
		if !ok || target.Addr().String() != tc.host || target.Port() != 40000 {
			t.Fatal(target, ok)
		}
	}
}
