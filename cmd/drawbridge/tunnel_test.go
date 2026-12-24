package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/stuffam/drawbridge/internal/firewall"
	"github.com/stuffam/drawbridge/internal/lan"
	"github.com/stuffam/drawbridge/internal/model"
	"github.com/stuffam/drawbridge/internal/wg"
)

// One failed read doesn't take the clients' global addresses away, but a read that finds no
// prefix does.
func TestDetectGlobalKeepsTheLastGoodAnswer(t *testing.T) {
	var logged bytes.Buffer
	var found []lan.GlobalPrefix
	var readErr error
	global := detectGlobal(slog.New(slog.NewTextHandler(&logged, nil)), func() ([]lan.GlobalPrefix, error) {
		return found, readErr
	})
	good := []lan.GlobalPrefix{{Interface: "eth0", Prefix: netip.MustParsePrefix("2001:db8:1234:5600::/64")}}
	for _, step := range []struct {
		name  string
		found []lan.GlobalPrefix
		err   error
		want  []lan.GlobalPrefix
	}{
		{"an error before any answer", nil, errors.New("interrupted"), nil},
		{"an answer", good, nil, good},
		{"an error after it", nil, errors.New("interrupted"), good},
		{"no prefix", nil, nil, nil},
		{"an error after that", nil, errors.New("interrupted"), nil},
	} {
		logged.Reset()
		found, readErr = step.found, step.err
		if got := global(); !slices.Equal(got, step.want) {
			t.Errorf("%s: %v, want %v", step.name, got, step.want)
		}
		if warned := strings.Contains(logged.String(), "interrupted"); warned != (step.err != nil) {
			t.Errorf("%s: logged %q", step.name, logged.String())
		}
	}
}

// brokenBackend is a fake tunnel that refuses the changes named in it.
type brokenBackend struct {
	*wg.Fake
	pool, vpnAddr, proxy, device bool
}

func (b brokenBackend) AddAddr(name string, a netip.Prefix) error {
	switch isPool := a.Bits() == 96; {
	case isPool && b.pool:
		return errors.New("pool refused")
	case !isPool && b.vpnAddr:
		return errors.New("address refused")
	}
	return b.Fake.AddAddr(name, a)
}

func (b brokenBackend) Proxies() ([]wg.Proxy, error) {
	if b.proxy {
		return nil, errors.New("proxy refused")
	}
	return b.Fake.Proxies()
}

func (b brokenBackend) SetUp(name string) error {
	if b.device {
		return errors.New("device refused")
	}
	return b.Fake.SetUp(name)
}

type brokenFirewall struct{ memFirewall }

func (*brokenFirewall) Apply(context.Context, firewall.Ruleset) error {
	return errors.New("firewall refused")
}

// A failure in global IPv6 alone is a warning: the VPN works, and a unit that failed would leave
// the package half-configured. Any other failure still fails the unit, whatever comes with it.
func TestTunnelUpFailsOnlyWithoutTheVPN(t *testing.T) {
	for _, tc := range []struct {
		name     string
		backend  brokenBackend
		firewall bool
		warn     string   // in the log when tunnel up succeeds
		fail     []string // in the error when it doesn't
	}{
		{name: "nothing"},
		{name: "pool", backend: brokenBackend{pool: true}, warn: "pool refused"},
		{name: "proxy", backend: brokenBackend{proxy: true}, warn: "proxy refused"},
		{name: "firewall", firewall: true, fail: []string{"firewall refused"}},
		{name: "device", backend: brokenBackend{device: true}, fail: []string{"device refused"}},
		{name: "pool and firewall", backend: brokenBackend{pool: true}, firewall: true,
			fail: []string{"pool refused", "firewall refused"}},
		{name: "pool and device", backend: brokenBackend{pool: true, device: true},
			fail: []string{"pool refused", "device refused"}},
		{name: "pool and VPN address", backend: brokenBackend{pool: true, vpnAddr: true},
			fail: []string{"pool refused", "address refused"}},
		{name: "proxy and firewall", backend: brokenBackend{proxy: true}, firewall: true,
			fail: []string{"proxy refused", "firewall refused"}},
		{name: "proxy and device", backend: brokenBackend{proxy: true, device: true},
			fail: []string{"proxy refused", "device refused"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			env := newFakeEnv(t)
			prefix := netip.MustParsePrefix("2001:db8:1234:5600::/64")
			if _, err := env.store.UpdateSettings(ctx, func(s *model.Settings) error {
				s.GlobalIPv6, s.GlobalTag, s.GlobalPrefixes = true, 0xa1b2c3d4, []netip.Prefix{prefix}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := env.store.AddClient(ctx, "phone"); err != nil {
				t.Fatal(err)
			}
			tc.backend.Fake = wg.NewFake()
			env.rec.WG = tc.backend
			env.rec.Firewall = &memFirewall{}
			if tc.firewall {
				env.rec.Firewall = &brokenFirewall{}
			}
			env.rec.Global = func() []lan.GlobalPrefix {
				return []lan.GlobalPrefix{{Interface: "eth0", Prefix: prefix}}
			}

			var out bytes.Buffer
			err := runTunnel(ctx, "up", env.store, env.rec, slog.New(slog.NewTextHandler(&out, nil)))
			if tc.fail != nil {
				for _, want := range tc.fail {
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Errorf("err %v, want %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("tunnel up failed: %v", err)
			}
			if !strings.Contains(out.String(), `msg="tunnel up"`) {
				t.Errorf("the log doesn't say the tunnel is up:\n%s", &out)
			}
			if warned := strings.Contains(out.String(), "level=WARN"); warned != (tc.warn != "") ||
				!strings.Contains(out.String(), tc.warn) {
				t.Errorf("want a warning with %q:\n%s", tc.warn, &out)
			}
		})
	}
}
