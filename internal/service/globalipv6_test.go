package service

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stuffam/drawbridge/internal/firewall"
	"github.com/stuffam/drawbridge/internal/lan"
	"github.com/stuffam/drawbridge/internal/model"
	"github.com/stuffam/drawbridge/internal/reconcile"
	"github.com/stuffam/drawbridge/internal/store"
)

var (
	prefixA = netip.MustParsePrefix("2001:db8:1234:5600::/64")
	prefixB = netip.MustParsePrefix("2001:db8:ffff:1::/64")
	prefixC = netip.MustParsePrefix("2001:db8:ffff:2::/64")
)

const (
	noPrefixMessage = "the host has no global IPv6 /64 on its uplink to share"
	noIPv6Message   = "the VPN has no IPv6 subnet"
)

// uplink makes the reconciler detect these prefixes on eth0 from now on.
func uplink(s *Service, prefixes ...netip.Prefix) {
	var out []lan.GlobalPrefix
	for _, p := range prefixes {
		out = append(out, lan.GlobalPrefix{Interface: "eth0", Prefix: p})
	}
	s.Rec.Global = func() []lan.GlobalPrefix { return out }
}

func setGlobal(t *testing.T, s *Service, ctx context.Context, on bool) model.Settings {
	t.Helper()
	st, applied, err := s.UpdateSettings(ctx, SettingsPatch{GlobalIPv6: &on})
	if err != nil || applied.Err != nil {
		t.Fatalf("global IPv6 %v: %v, %v", on, err, applied.Err)
	}
	return st
}

func settings(t *testing.T, s *Service) model.Settings {
	t.Helper()
	st, err := s.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func eventsOf(t *testing.T, s *Service, kind string) []store.Event {
	t.Helper()
	evs, err := s.Events(context.Background(), store.EventFilter{Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// peerAddrs are the client's AllowedIPs in the tunnel.
func peerAddrs(t *testing.T, s *Service, c model.Client) []string {
	t.Helper()
	dev, err := s.WG.Device("wg0")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range dev.Peers {
		if p.PublicKey == c.PublicKey {
			var out []string
			for _, ip := range p.AllowedIPs {
				out = append(out, ip.String())
			}
			return out
		}
	}
	return nil
}

func TestTurnOnGlobalIPv6(t *testing.T) {
	s, _ := newTestService(t)
	ctx := web(context.Background(), "admin")
	withEndpoint(t, s, "vpn.example.com")
	c, _, err := s.AddClient(ctx, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Config(ctx, store.ByID(c.ID)); err != nil {
		t.Fatal(err)
	}
	if got := clientStatus(t, s, "phone"); got.ConfigOutdated || got.GlobalIPv6.IsValid() {
		t.Fatalf("before: %+v", got)
	}

	uplink(s, prefixA, prefixB)
	st := setGlobal(t, s, ctx, true)
	if !st.GlobalIPv6 || st.GlobalTag == 0 || !slices.Equal(st.GlobalPrefixes, []netip.Prefix{prefixA}) {
		t.Fatalf("settings: on %v, tag %d, prefixes %v", st.GlobalIPv6, st.GlobalTag, st.GlobalPrefixes)
	}
	addr, ok := st.GlobalAddr(c)
	if !ok || !prefixA.Contains(addr) {
		t.Fatalf("address %v, %v", addr, ok)
	}
	got := clientStatus(t, s, "phone")
	if !got.ConfigOutdated || got.GlobalIPv6 != addr {
		t.Errorf("after: outdated %v, address %v want %v", got.ConfigOutdated, got.GlobalIPv6, addr)
	}
	all, err := s.Clients(ctx)
	if err != nil || len(all) != 1 || all[0].GlobalIPv6 != addr {
		t.Errorf("in the list: %+v, %v", all, err)
	}
	if ips := peerAddrs(t, s, c); !slices.Contains(ips, addr.String()+"/128") {
		t.Errorf("the peer's addresses %v lack %v", ips, addr)
	}
	evs := eventsOf(t, s, "server.settings_changed")
	if len(evs) == 0 || !maps.Equal(evs[0].Data, map[string]string{"global_ipv6": "false → true"}) ||
		evs[0].Actor != "admin" {
		t.Errorf("event: %+v", evs)
	}
	select {
	case <-s.nudges():
	default:
		t.Error("AdGuard Home's sync wasn't nudged")
	}
}

func TestTurnOnGlobalIPv6PicksAStoredPrefix(t *testing.T) {
	s, _ := newTestService(t)
	ctx := web(context.Background(), "admin")
	uplink(s, prefixB)
	setGlobal(t, s, ctx, true)
	setGlobal(t, s, ctx, false)
	// prefixA sorts first, but prefixB was used before and still is usable.
	uplink(s, prefixA, prefixB)
	if st := setGlobal(t, s, ctx, true); !slices.Equal(st.GlobalPrefixes, []netip.Prefix{prefixB}) {
		t.Errorf("prefixes %v", st.GlobalPrefixes)
	}
}

func TestTurnOnGlobalIPv6IsRefused(t *testing.T) {
	refused := func(t *testing.T, s *Service, want string) {
		t.Helper()
		before := settings(t, s)
		on, mtu := true, 1380
		_, _, err := s.UpdateSettings(web(context.Background(), "admin"), SettingsPatch{GlobalIPv6: &on, MTU: &mtu})
		if !model.IsInvalid(err) || err.Error() != want {
			t.Fatalf("err = %v, want the InvalidError %q", err, want)
		}
		after := settings(t, s)
		if after.GlobalIPv6 || after.GlobalTag != 0 || len(after.GlobalPrefixes) != 0 || after.MTU != before.MTU {
			t.Errorf("something was saved: %+v", after)
		}
		if evs := eventsOf(t, s, "server.settings_changed"); len(evs) != 0 {
			t.Errorf("events: %+v", evs)
		}
	}
	noIPv6 := func(t *testing.T, s *Service) {
		t.Helper()
		if _, err := s.Store.UpdateSettings(context.Background(), func(st *model.Settings) error {
			st.IPv6 = netip.Prefix{}
			st.DNS = []netip.Addr{netip.MustParseAddr("192.0.2.53")}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("no detection", func(t *testing.T) {
		s, _ := newTestService(t)
		refused(t, s, noPrefixMessage)
	})
	t.Run("no prefix", func(t *testing.T) {
		s, _ := newTestService(t)
		uplink(s)
		refused(t, s, noPrefixMessage)
	})
	t.Run("no VPN IPv6", func(t *testing.T) {
		s, _ := newTestService(t)
		noIPv6(t, s)
		uplink(s, prefixA)
		refused(t, s, noIPv6Message)
	})
	t.Run("neither", func(t *testing.T) {
		s, _ := newTestService(t)
		noIPv6(t, s)
		refused(t, s, noIPv6Message)
	})
}

func TestTurnOffAndOnKeepsAddresses(t *testing.T) {
	s, _ := newTestService(t)
	ctx := web(context.Background(), "admin")
	c, _, err := s.AddClient(ctx, "phone")
	if err != nil {
		t.Fatal(err)
	}
	uplink(s, prefixA)
	on := setGlobal(t, s, ctx, true)
	addr := clientStatus(t, s, "phone").GlobalIPv6
	off := setGlobal(t, s, ctx, false)
	if off.GlobalIPv6 || off.GlobalTag != on.GlobalTag || clientStatus(t, s, "phone").GlobalIPv6.IsValid() {
		t.Errorf("off: %+v", off)
	}
	// Clients that hold the config keep IPv6.
	if ips := peerAddrs(t, s, c); !slices.Contains(ips, addr.String()+"/128") {
		t.Errorf("turned off: the peer's addresses %v lack %v", ips, addr)
	}
	again := setGlobal(t, s, ctx, true)
	if got := clientStatus(t, s, "phone").GlobalIPv6; again.GlobalTag != on.GlobalTag || got != addr {
		t.Errorf("on again: tag %d want %d, address %v want %v", again.GlobalTag, on.GlobalTag, got, addr)
	}
}

// followEnv is a service with global IPv6 on, using prefixA.
func followEnv(t *testing.T) (*Service, *clock) {
	t.Helper()
	s, clk := newTestService(t)
	uplink(s, prefixA)
	setGlobal(t, s, web(context.Background(), "admin"), true)
	<-s.nudges()
	return s, clk
}

// tick is what the daemon's drift loop does after d.
func tick(s *Service, clk *clock, d time.Duration) {
	clk.advance(d)
	s.FollowGlobalPrefix(context.Background())
	s.Sync(context.Background())
}

func current(t *testing.T, s *Service) netip.Prefix {
	t.Helper()
	return settings(t, s).GlobalPrefixes[0]
}

func TestFollowGlobalPrefix(t *testing.T) {
	s, clk := followEnv(t)
	c, _, err := s.AddClient(context.Background(), "phone")
	if err != nil {
		t.Fatal(err)
	}
	<-s.nudges()
	uplink(s, prefixB)
	tick(s, clk, 0)
	tick(s, clk, 4*time.Minute+59*time.Second)
	if got := current(t, s); got != prefixA {
		t.Fatalf("at 4:59: %v", got)
	}
	// The ticks so far corrected for the uplink losing the current prefix.
	drift := len(eventsOf(t, s, "tunnel.drift_corrected"))
	tick(s, clk, time.Second)
	st := settings(t, s)
	if !slices.Equal(st.GlobalPrefixes, []netip.Prefix{prefixB, prefixA}) {
		t.Fatalf("at 5:00: %v", st.GlobalPrefixes)
	}
	tick(s, clk, 5*time.Minute)
	evs := eventsOf(t, s, "server.global_prefix_changed")
	if len(evs) != 1 || evs[0].Category != CategorySystem || evs[0].Actor != "drawbridge" || evs[0].Via != ViaSystem ||
		!maps.Equal(evs[0].Data, map[string]string{"from": prefixA.String(), "to": prefixB.String()}) {
		t.Errorf("events: %+v", evs)
	}
	// It was applied at once, so the next reconcile found nothing to correct.
	if after := eventsOf(t, s, "tunnel.drift_corrected"); len(after) != drift {
		t.Errorf("drift: %+v", after[:len(after)-drift])
	}
	addr, _ := st.GlobalAddr(c)
	if ips := peerAddrs(t, s, c); !slices.Contains(ips, addr.String()+"/128") {
		t.Errorf("the peer's addresses %v lack %v", ips, addr)
	}
	select {
	case <-s.nudges():
	default:
		t.Error("AdGuard Home's sync wasn't nudged")
	}
}

func TestFollowHonorsTheConfiguredSettle(t *testing.T) {
	s, clk := followEnv(t)
	s.GlobalPrefixSettle = time.Minute
	uplink(s, prefixB)
	tick(s, clk, 0)
	tick(s, clk, time.Minute)
	if got := current(t, s); got != prefixB {
		t.Errorf("after a minute: %v", got)
	}
}

func TestFollowIgnoresAFlap(t *testing.T) {
	s, clk := followEnv(t)
	uplink(s, prefixB)
	tick(s, clk, 0)
	uplink(s, prefixA)
	tick(s, clk, 3*time.Minute)
	uplink(s, prefixB)
	tick(s, clk, time.Minute) // 4:00: the clock starts over here
	tick(s, clk, 4*time.Minute+59*time.Second)
	if got := current(t, s); got != prefixA {
		t.Fatalf("before 5 minutes of the new one: %v", got)
	}
	tick(s, clk, time.Second)
	if got := current(t, s); got != prefixB {
		t.Errorf("after 5 minutes of the new one: %v", got)
	}
}

func TestFollowStartsOverForAnotherCandidate(t *testing.T) {
	s, clk := followEnv(t)
	uplink(s, prefixB)
	tick(s, clk, 0)
	uplink(s, prefixC)
	tick(s, clk, 4*time.Minute)
	tick(s, clk, 4*time.Minute)
	if got := current(t, s); got != prefixA {
		t.Fatalf("4 minutes into the second candidate: %v", got)
	}
	tick(s, clk, time.Minute)
	if got := current(t, s); got != prefixC {
		t.Errorf("5 minutes into the second candidate: %v", got)
	}
}

// A new prefix that sorts earlier doesn't take the place of the one already waited for.
func TestFollowKeepsItsCandidate(t *testing.T) {
	s, clk := followEnv(t)
	uplink(s, prefixC)
	tick(s, clk, 0)
	uplink(s, prefixB, prefixC)
	tick(s, clk, 4*time.Minute)
	tick(s, clk, time.Minute)
	if got := current(t, s); got != prefixC {
		t.Errorf("prefix: %v, want %v", got, prefixC)
	}
}

func TestFollowKeepsThePrefixWithNone(t *testing.T) {
	s, clk, path := newTestServiceDB(t)
	uplink(s, prefixA)
	setGlobal(t, s, web(context.Background(), "admin"), true)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// written is when the settings row was last written.
	written := func() (at string) {
		t.Helper()
		if err := db.QueryRow(`SELECT updated_at FROM server WHERE id = 1`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	uplink(s, prefixB)
	tick(s, clk, 0)
	uplink(s)
	before, saved := len(kinds(t, s)), written()
	for range 60 {
		tick(s, clk, time.Minute)
	}
	if got := current(t, s); got != prefixA || len(settings(t, s).GlobalPrefixes) != 1 {
		t.Errorf("prefixes: %v", settings(t, s).GlobalPrefixes)
	}
	if after := kinds(t, s); len(after) != before {
		t.Errorf("events: %v", after[before:])
	}
	if now := written(); now != saved {
		t.Errorf("the settings were written: %s, then %s", saved, now)
	}
	// And the clock started over meanwhile.
	uplink(s, prefixB)
	tick(s, clk, 0)
	if got := current(t, s); got != prefixA {
		t.Errorf("adopted at once: %v", got)
	}
	// A write does show: the prefix is adopted in the end.
	tick(s, clk, 5*time.Minute)
	if written() == saved {
		t.Error("adopting a prefix didn't change updated_at, so it proves nothing")
	}
}

func TestFollowKeepsAUsablePrefix(t *testing.T) {
	s, clk := followEnv(t)
	uplink(s, prefixC, prefixA)
	tick(s, clk, 0)
	tick(s, clk, time.Hour)
	if got := current(t, s); got != prefixA {
		t.Errorf("prefix: %v", got)
	}
}

func TestFollowDoesNothingWhileOff(t *testing.T) {
	s, clk := followEnv(t)
	setGlobal(t, s, web(context.Background(), "admin"), false)
	uplink(s, prefixB)
	tick(s, clk, 0)
	tick(s, clk, time.Hour)
	if got := current(t, s); got != prefixA {
		t.Errorf("prefix: %v", got)
	}
}

func TestFollowWaitsForAPendingChange(t *testing.T) {
	s, clk := followEnv(t)
	ctx := web(context.Background(), "admin")
	uplink(s, prefixB)
	tick(s, clk, 0)
	var logged bytes.Buffer
	s.Log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))
	clk.advance(5 * time.Minute)
	port := uint16(51999)
	if _, applied, err := s.UpdateSettings(ctx, portPatch(port, true)); err != nil || applied.Pending == nil {
		t.Fatalf("a change on probation: %v", err)
	}
	s.FollowGlobalPrefix(context.Background())
	if got := current(t, s); got != prefixA {
		t.Fatalf("while a change waits: %v", got)
	}
	if logged.Len() != 0 {
		t.Errorf("waiting was logged: %s", logged.String())
	}
	if _, err := s.ConfirmChange(ctx); err != nil {
		t.Fatal(err)
	}
	// The settle clock kept running, so the first tick after adopts it.
	s.FollowGlobalPrefix(context.Background())
	if got := current(t, s); got != prefixB {
		t.Errorf("after it was kept: %v", got)
	}
}

// Undoing a change on probation that also turned global IPv6 on turns it off again, and keeps
// the tag and the prefix: a client may have been handed a config with its address meanwhile.
func TestUndoneGlobalIPv6KeepsTheTagAndPrefix(t *testing.T) {
	s, _ := newTestService(t)
	ctx := web(context.Background(), "admin")
	c, _, err := s.AddClient(ctx, "phone")
	if err != nil {
		t.Fatal(err)
	}
	uplink(s, prefixA)
	on := true
	patch := portPatch(51999, true)
	patch.GlobalIPv6 = &on
	st, applied, err := s.UpdateSettings(ctx, patch)
	if err != nil || applied.Pending == nil {
		t.Fatalf("update: %v", err)
	}
	addr, _ := st.GlobalAddr(c)
	if have, err := s.WG.Proxies(); err != nil || len(have) != 1 {
		t.Fatalf("proxy entries while on: %v, %v", have, err)
	}
	<-s.nudges()
	if _, _, err := s.RevertChange(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.nudges():
	default:
		t.Error("AdGuard Home's sync wasn't nudged")
	}
	undone := settings(t, s)
	if undone.GlobalIPv6 || undone.ListenPort == 51999 || undone.GlobalTag != st.GlobalTag ||
		!slices.Equal(undone.GlobalPrefixes, []netip.Prefix{prefixA}) {
		t.Errorf("undone: on %v, port %d, tag %#x (want %#x), prefixes %v",
			undone.GlobalIPv6, undone.ListenPort, undone.GlobalTag, st.GlobalTag, undone.GlobalPrefixes)
	}
	if ips := peerAddrs(t, s, c); !slices.Contains(ips, addr.String()+"/128") {
		t.Errorf("the peer's addresses %v lack %v", ips, addr)
	}
	if have, err := s.WG.Proxies(); err != nil || len(have) != 0 {
		t.Errorf("proxy entries left: %v, %v", have, err)
	}
	setGlobal(t, s, ctx, true)
	if got := clientStatus(t, s, "phone").GlobalIPv6; got != addr {
		t.Errorf("on again: %v, want %v", got, addr)
	}
}

func TestSetInboundIPv6(t *testing.T) {
	s, _ := newTestService(t)
	ctx := web(context.Background(), "admin")
	fw := &recordingFirewall{Firewall: s.Rec.Firewall}
	s.Rec.Firewall = fw
	uplink(s, prefixA)
	setGlobal(t, s, ctx, true)
	c, _, err := s.AddClient(ctx, "phone")
	if err != nil {
		t.Fatal(err)
	}
	addr := clientStatus(t, s, "phone").GlobalIPv6
	before := len(kinds(t, s))
	// The value it already has: nothing happens.
	fw.applies = 0
	got, _, err := s.SetInboundIPv6(ctx, store.ByID(c.ID), false)
	if err != nil || got.InboundIPv6 || fw.applies != 0 || len(kinds(t, s)) != before {
		t.Fatalf("no change: %+v, %v, %d applies, %v", got, err, fw.applies, kinds(t, s)[before:])
	}
	for _, allowed := range []bool{true, false} {
		got, applied, err := s.SetInboundIPv6(ctx, store.ByName("phone"), allowed)
		if err != nil || applied.Err != nil || got.InboundIPv6 != allowed {
			t.Fatalf("set %v: %+v, %v, %v", allowed, got, err, applied.Err)
		}
		if saved := clientStatus(t, s, "phone").InboundIPv6; saved != allowed {
			t.Errorf("set %v: saved %v", allowed, saved)
		}
		if has := strings.Contains(fw.text, "elements = { "+addr.String()+"/128 }"); has != allowed {
			t.Errorf("set %v: the ruleset's allowed set:\n%s", allowed, fw.text)
		}
		if got, _, err := s.SetInboundIPv6(ctx, store.ByName("phone"), allowed); err != nil || got.InboundIPv6 != allowed {
			t.Errorf("again %v: %+v, %v", allowed, got, err)
		}
	}
	if got := kinds(t, s)[before:]; !slices.Equal(got, []string{"client.inbound_allowed", "client.inbound_blocked"}) {
		t.Errorf("events: %v", got)
	}
	ev := eventsOf(t, s, "client.inbound_allowed")[0]
	if ev.ClientID != c.ID || ev.ClientName != "phone" || ev.Actor != "admin" || ev.Category != CategoryAdmin {
		t.Errorf("event: %+v", ev)
	}
	if _, _, err := s.SetInboundIPv6(ctx, store.ByName("nobody"), true); !errorsIsNotFound(err) {
		t.Errorf("an unknown client: %v", err)
	}
}

// recordingFirewall keeps the last ruleset applied.
type recordingFirewall struct {
	reconcile.Firewall
	applies int
	text    string
}

func (f *recordingFirewall) Apply(ctx context.Context, rs firewall.Ruleset) error {
	f.applies, f.text = f.applies+1, rs.Text
	return f.Firewall.Apply(ctx, rs)
}
