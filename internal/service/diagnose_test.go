package service

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stuffam/drawbridge/internal/diag"
	"github.com/stuffam/drawbridge/internal/lan"
	"github.com/stuffam/drawbridge/internal/model"
	"github.com/stuffam/drawbridge/internal/store"
)

// diagHost is a host with nothing wrong that the checks read from a map.
func diagHost() *diag.Host {
	return &diag.Host{
		FS: fstest.MapFS{
			"proc/sys/net/ipv4/ip_forward":          {Data: []byte("1\n")},
			"proc/sys/net/ipv6/conf/all/forwarding": {Data: []byte("1\n")},
			"run/systemd/timesync/synchronized":     {},
		},
		Network: func() (lan.Snapshot, error) {
			return lan.Snapshot{Uplinks4: []string{"eth0"}, Uplinks6: []string{"eth0"}, LAN: []netip.Prefix{netip.MustParsePrefix("192.168.4.0/22")}}, nil
		},
		Nft: func(context.Context) ([]byte, error) { return []byte(`{"nftables":[]}`), nil },
	}
}

func byID(t *testing.T, checks []diag.Check, id string) diag.Check {
	t.Helper()
	for _, c := range checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no %q check in %v", id, checks)
	return diag.Check{}
}

func TestDiagnoseWithoutAHost(t *testing.T) {
	svc, _ := newTestService(t)
	if _, err := svc.Diagnose(context.Background()); !errors.Is(err, ErrNoDiagnostics) {
		t.Fatalf("err = %v, want ErrNoDiagnostics", err)
	}
}

func TestDiagnoseReadsTheTunnelAndTheFirewallTable(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	svc.Diag = diagHost()
	if _, _, err := svc.AddClient(web(ctx, "admin"), "a phone"); err != nil {
		t.Fatal(err)
	}
	before := kinds(t, svc)

	checks, err := svc.Diagnose(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c := byID(t, checks, "tunnel"); c.Status != diag.Pass || c.Detail != "wg0 is up with 1 peer." {
		t.Errorf("tunnel = %+v", c)
	}
	if c := byID(t, checks, "firewall-table"); c.Status != diag.Pass {
		t.Errorf("firewall-table = %+v", c)
	}
	// A table that's there but isn't the one applied is told apart from a missing one.
	fw := svc.Rec.Firewall.(*memFirewall)
	applied := fw.rev
	for _, tc := range []struct {
		rev  string
		want diag.Status
	}{{"changed elsewhere", diag.Warn}, {"", diag.Fail}, {applied, diag.Pass}} {
		fw.rev = tc.rev
		got, err := svc.Diagnose(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if c := byID(t, got, "firewall-table"); c.Status != tc.want {
			t.Errorf("table %q: firewall-table = %+v, want %s", tc.rev, c, tc.want)
		}
	}
	// A fresh install has no endpoint yet, and public DNS servers, which aren't tested.
	if c := byID(t, checks, "endpoint"); c.Status != diag.Fail {
		t.Errorf("endpoint = %+v, want a fail until one is set", c)
	}
	if c := byID(t, checks, "dns"); c.Status != diag.Pass {
		t.Errorf("dns = %+v", c)
	}
	if c := byID(t, checks, "subnet-overlap"); c.Status != diag.Pass {
		t.Errorf("subnet-overlap = %+v", c)
	}
	if got := kinds(t, svc); !slices.Equal(got, before) {
		t.Errorf("Diagnose recorded events: %v -> %v", before, got)
	}

	if err := svc.Rec.Down(ctx); err != nil {
		t.Fatal(err)
	}
	checks, err = svc.Diagnose(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c := byID(t, checks, "tunnel"); c.Status != diag.Fail {
		t.Errorf("tunnel after Down = %+v, want a fail", c)
	}
	if c := byID(t, checks, "firewall-table"); c.Status != diag.Skip {
		t.Errorf("firewall-table after Down = %+v, want a skip", c)
	}
}

func TestDiagnoseTestsOnlyTheServersOwnDNSAddresses(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	svc.Diag = diagHost()
	var (
		mu    sync.Mutex
		asked []netip.Addr
	)
	svc.DNSProbe = func(_ context.Context, a netip.Addr) DNSProbe {
		mu.Lock()
		asked = append(asked, a)
		mu.Unlock()
		return DNSProbe{Answered: a.Is4(), Detail: "x"}
	}

	// Public resolvers: nothing of the server's is asked.
	if _, err := svc.Diagnose(ctx); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 0 {
		t.Fatalf("asked %v with public DNS configured", asked)
	}

	// The server's own addresses, both families, and a public one alongside them.
	st, err := svc.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := st.ServerAddrs()
	if err != nil {
		t.Fatal(err)
	}
	dns := []netip.Addr{srv.IPv4, srv.IPv6, netip.MustParseAddr("1.1.1.1")}
	if _, _, err := svc.UpdateSettings(web(ctx, "admin"), SettingsPatch{DNS: &dns}); err != nil {
		t.Fatal(err)
	}
	checks, err := svc.Diagnose(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 {
		t.Fatalf("asked %v, want the two VPN addresses and not 1.1.1.1", asked)
	}
	// IPv4 answers and IPv6 doesn't: one address clients are given goes unanswered.
	if c := byID(t, checks, "dns"); c.Status != diag.Warn {
		t.Errorf("dns = %+v, want a warning", c)
	}
}

// The doctor hears of clients with an outdated config only while a former prefix is kept,
// since that's when the old config may be using a former address.
func TestDiagnoseGlobalIPv6(t *testing.T) {
	ctx := web(context.Background(), "admin")
	s, _ := newTestService(t)
	withEndpoint(t, s, "vpn.example.com")
	s.Diag = diagHost()
	s.Diag.FS.(fstest.MapFS)["proc/sys/net/ipv6/conf/all/proxy_ndp"] = &fstest.MapFile{Data: []byte("1\n")}
	present := prefixA
	s.Diag.Network = func() (lan.Snapshot, error) {
		return lan.Snapshot{Uplinks4: []string{"eth0"}, Uplinks6: []string{"eth0"},
			Global: []lan.GlobalPrefix{{Interface: "eth0", Prefix: present}}}, nil
	}
	check := func() diag.Check {
		t.Helper()
		checks, err := s.Diagnose(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return byID(t, checks, "global_ipv6")
	}
	var clients []model.Client
	for _, name := range []string{"phone", "laptop"} {
		c, _, err := s.AddClient(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, c)
	}
	handOut := func(c model.Client) {
		t.Helper()
		if _, _, err := s.Config(ctx, store.ByID(c.ID)); err != nil {
			t.Fatal(err)
		}
	}

	if c := check(); c.Status != diag.Skip {
		t.Fatalf("off: %+v", c)
	}
	// Turned on for the first time, the configs handed out before are outdated, but there's no
	// former prefix for them to be using.
	handOut(clients[0])
	uplink(s, prefixA)
	setGlobal(t, s, ctx, true)
	if c := check(); c.Status != diag.Pass || !strings.Contains(c.Detail, prefixA.String()) {
		t.Fatalf("no former prefix: %+v", c)
	}
	handOut(clients[0])
	handOut(clients[1])

	// The prefix changes: both configs are outdated while the old one is kept.
	setGlobal(t, s, ctx, false)
	present = prefixB
	uplink(s, prefixB)
	setGlobal(t, s, ctx, true)
	if c := check(); c.Status != diag.Warn || !strings.HasPrefix(c.Detail, "2 clients need") {
		t.Fatalf("two stale: %+v", c)
	}
	handOut(clients[1])
	if c := check(); c.Status != diag.Warn || !strings.HasPrefix(c.Detail, "1 client needs") {
		t.Fatalf("one stale: %+v", c)
	}
	handOut(clients[0])
	if c := check(); c.Status != diag.Pass {
		t.Fatalf("all current: %+v", c)
	}
}
