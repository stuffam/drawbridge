package reconcile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/stuffam/drawbridge/internal/firewall"
	"github.com/stuffam/drawbridge/internal/keys"
	"github.com/stuffam/drawbridge/internal/lan"
	"github.com/stuffam/drawbridge/internal/model"
	"github.com/stuffam/drawbridge/internal/store"
	"github.com/stuffam/drawbridge/internal/wg"
)

type fakeFirewall struct {
	revision string
	text     string
	exists   bool
	applied  int
	removed  int
	err      error
}

func (f *fakeFirewall) Apply(_ context.Context, rs firewall.Ruleset) error {
	if f.err != nil {
		return f.err
	}
	f.revision, f.text, f.exists = rs.Revision, rs.Text, true
	f.applied++
	return nil
}

func (f *fakeFirewall) Remove(context.Context) error {
	f.exists = false
	f.removed++
	return nil
}

func (f *fakeFirewall) Check(_ context.Context, rs firewall.Ruleset) (firewall.TableState, error) {
	switch {
	case !f.exists:
		return firewall.TableMissing, nil
	case f.revision != rs.Revision:
		return firewall.TableDiffers, nil
	default:
		return firewall.TableMatches, nil
	}
}

type env struct {
	store *store.Store
	wg    *wg.Fake
	fw    *fakeFirewall
	rec   *Reconciler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	sealer, err := keys.NewSealer(bytes.Repeat([]byte{1}, keys.SecretSize))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"), sealer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	e := &env{store: st, wg: wg.NewFake(), fw: &fakeFirewall{}}
	e.rec = &Reconciler{State: st, WG: e.wg, Firewall: e.fw}
	return e
}

func (e *env) device(t *testing.T) wg.Device {
	t.Helper()
	d, err := e.wg.Device("wg0")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (e *env) up(t *testing.T) Result {
	t.Helper()
	res, err := e.rec.Up(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (e *env) sync(t *testing.T) Result {
	t.Helper()
	res, err := e.rec.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func peerKeys(d wg.Device) []wgtypes.Key {
	var ks []wgtypes.Key
	for _, p := range d.Peers {
		ks = append(ks, p.PublicKey)
	}
	return ks
}

func TestUpCreatesAndConfiguresTheTunnel(t *testing.T) {
	e := newEnv(t)
	s, _ := e.store.Settings(context.Background())

	res := e.up(t)
	if len(res.Changes) == 0 || res.Changes[0] != "created wg0" {
		t.Fatalf("changes %v", res.Changes)
	}
	d := e.device(t)
	if d.PrivateKey != s.PrivateKey || d.ListenPort != 51820 || d.MTU != 1420 || !d.Up {
		t.Fatalf("device %+v", d)
	}
	srv, _ := s.ServerAddrs()
	want := []netip.Prefix{netip.PrefixFrom(srv.IPv4, 24), netip.PrefixFrom(srv.IPv6, 64)}
	if !samePrefixes(d.Addrs, want) {
		t.Fatalf("addresses %v, want %v", d.Addrs, want)
	}
	if !e.fw.exists || e.fw.applied != 1 {
		t.Fatalf("firewall not applied: %+v", e.fw)
	}
}

func TestReconcileIsIdempotent(t *testing.T) {
	e := newEnv(t)
	e.up(t)
	if _, err := e.store.AddClient(context.Background(), "phone"); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	calls := len(e.wg.Calls)
	applied := e.fw.applied

	for _, res := range []Result{e.sync(t), e.up(t)} {
		if len(res.Changes) != 0 {
			t.Fatalf("a repeat run changed %v", res.Changes)
		}
	}
	if len(e.wg.Calls) != calls || e.fw.applied != applied {
		t.Fatalf("a repeat run made calls: %v", e.wg.Calls[calls:])
	}
}

func TestSyncLeavesAStoppedTunnelDown(t *testing.T) {
	e := newEnv(t)
	res := e.sync(t)
	if !res.TunnelDown {
		t.Fatal("Sync didn't report the tunnel as down")
	}
	if len(e.wg.Calls) != 0 || e.fw.applied != 0 {
		t.Fatalf("Sync touched a stopped tunnel: %v, firewall applied %d", e.wg.Calls, e.fw.applied)
	}
}

func TestClientLifecycle(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.up(t)

	phone, _ := e.store.AddClient(ctx, "phone")
	e.sync(t)
	d := e.device(t)
	if len(d.Peers) != 1 || d.Peers[0].PublicKey != phone.PublicKey || d.Peers[0].PresharedKey != phone.PresharedKey {
		t.Fatalf("peers %+v", d.Peers)
	}
	if !samePrefixes(d.Peers[0].AllowedIPs, phone.AllowedIPs()) {
		t.Fatalf("AllowedIPs %v, want %v", d.Peers[0].AllowedIPs, phone.AllowedIPs())
	}

	// Adding a second client touches only the new peer.
	laptop, _ := e.store.AddClient(ctx, "laptop")
	before := len(e.wg.Calls)
	res := e.sync(t)
	if len(res.Changes) != 1 || !strings.HasPrefix(res.Changes[0], "added peer ") {
		t.Fatalf("changes %v, want only the new peer", res.Changes)
	}
	if got := e.wg.Calls[before:]; len(got) != 1 || got[0] != "configure wg0" {
		t.Fatalf("calls %v", got)
	}

	// Pausing removes the peer entirely; resuming restores it.
	if _, err := e.store.SetEnabled(ctx, store.ByName("phone"), false); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	if ks := peerKeys(e.device(t)); len(ks) != 1 || ks[0] != laptop.PublicKey {
		t.Fatalf("after pause: peers %v", ks)
	}
	if _, err := e.store.SetEnabled(ctx, store.ByName("phone"), true); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	if ks := peerKeys(e.device(t)); len(ks) != 2 || !slices.Contains(ks, phone.PublicKey) {
		t.Fatalf("after resume: peers %v", ks)
	}

	// Deleting removes the peer.
	if _, err := e.store.DeleteClient(ctx, store.ByName("laptop")); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	if ks := peerKeys(e.device(t)); len(ks) != 1 || ks[0] != phone.PublicKey {
		t.Fatalf("after delete: peers %v", ks)
	}
}

func TestSyncCorrectsDrift(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.up(t)
	phone, _ := e.store.AddClient(ctx, "phone")
	e.sync(t)
	s, _ := e.store.Settings(ctx)
	srv, _ := s.ServerAddrs()
	v6 := netip.PrefixFrom(srv.IPv6, 64)

	// Someone runs `wg set` and `ip` by hand, and nftables.service flushes the ruleset.
	stray, _ := wgtypes.GeneratePrivateKey()
	_ = e.wg.Configure("wg0", wgtypes.Config{Peers: []wgtypes.PeerConfig{
		{PublicKey: phone.PublicKey, Remove: true},
		{PublicKey: stray.PublicKey()},
	}})
	_ = e.wg.SetMTU("wg0", 1500)
	_ = e.wg.DelAddr("wg0", v6)
	_ = e.wg.AddAddr("wg0", netip.MustParsePrefix("192.168.99.1/24"))
	e.fw.exists = false

	res := e.sync(t)
	if len(res.Changes) == 0 {
		t.Fatal("no drift was corrected")
	}
	d := e.device(t)
	if ks := peerKeys(d); len(ks) != 1 || ks[0] != phone.PublicKey {
		t.Fatalf("peers %v, want only phone", ks)
	}
	if d.MTU != 1420 {
		t.Fatalf("MTU %d", d.MTU)
	}
	if !slices.Contains(d.Addrs, v6) || slices.Contains(d.Addrs, netip.MustParsePrefix("192.168.99.1/24")) {
		t.Fatalf("addresses %v", d.Addrs)
	}
	if !e.fw.exists {
		t.Fatal("the firewall table wasn't restored")
	}
}

func TestFirewallRevisionMismatchIsReapplied(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.up(t)
	e.fw.revision = "stale"
	e.sync(t)
	if e.fw.applied != 2 {
		t.Fatalf("applied %d times, want a reapply for a stale revision", e.fw.applied)
	}
	// A settings change that alters the ruleset is applied too.
	if _, err := e.store.UpdateSettings(ctx, func(s *model.Settings) error {
		s.ClientIsolation = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	if e.fw.applied != 3 {
		t.Fatalf("applied %d times after turning isolation off", e.fw.applied)
	}
}

// fakeNft is an nft that holds one table. Loading it numbers the handles anew, as the kernel
// does, and a listing shows it as it was loaded until the test changes it behind the reconciler's
// back.
type fakeNft struct {
	applied  int
	flushed  bool
	loaded   bool
	revision string
}

func (f *fakeNft) run(_ context.Context, stdin string, args ...string) ([]byte, error) {
	if slices.Equal(args, []string{"-f", "-"}) {
		f.applied++
		f.loaded, f.flushed = true, false
		for line := range strings.SplitSeq(stdin, "\n") {
			if rest, ok := strings.CutPrefix(strings.TrimSpace(line), `comment "`); ok {
				f.revision = strings.TrimSuffix(rest, `"`)
			}
		}
		return nil, nil
	}
	if !f.loaded {
		return []byte("Error: No such file or directory"), errors.New("exit status 1")
	}
	h := 10 * f.applied
	rule := fmt.Sprintf(`,{"rule":{"family":"inet","table":"drawbridge","chain":"forward","handle":%d,`+
		`"expr":[{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"wg0"}},{"drop":null}]}}`, h+2)
	if f.flushed {
		rule = ""
	}
	return fmt.Appendf(nil, `{"nftables":[{"metainfo":{"version":"1.1.3"}},`+
		`{"table":{"family":"inet","name":"drawbridge","handle":%d,"comment":%q}},`+
		`{"chain":{"family":"inet","table":"drawbridge","name":"forward","handle":%d,"type":"filter","hook":"forward","prio":0,"policy":"accept"}}%s]}`,
		h, f.revision, h+1, rule), nil
}

// A table changed by something else keeps the revision in its comment, so the reconciler has to
// see the change in the table itself, reapply it once, and leave it alone after.
func TestFirewallChangedElsewhereIsReapplied(t *testing.T) {
	e := newEnv(t)
	nft := &fakeNft{}
	e.rec.Firewall = &firewall.Applier{Run: nft.run}
	e.up(t)
	e.sync(t)
	if nft.applied != 1 {
		t.Fatalf("applied %d times, want 1: the table matched", nft.applied)
	}
	nft.flushed = true // nft flush chain inet drawbridge forward
	if res := e.sync(t); nft.applied != 2 || len(res.Changes) != 1 {
		t.Fatalf("applied %d times, changes %q; want 2, and the drift reported", nft.applied, res.Changes)
	}
	e.sync(t)
	if nft.applied != 2 {
		t.Fatalf("applied %d times, want 2: the table matched again", nft.applied)
	}
	// A new process, such as the daemon after the tunnel unit loaded the table, has applied
	// nothing of its own to compare with, so it applies the table once. That isn't drift, or
	// every start of the daemon would log some.
	e.rec.Firewall = &firewall.Applier{Run: nft.run}
	if res := e.sync(t); nft.applied != 3 || len(res.Changes) != 0 {
		t.Fatalf("applied %d times, changes %q; want 3, and nothing reported", nft.applied, res.Changes)
	}
	e.sync(t)
	if nft.applied != 3 {
		t.Fatalf("applied %d times, want 3: once for the new process", nft.applied)
	}
}

func TestAdminAllowlistFollowsTheLAN(t *testing.T) {
	e := newEnv(t)
	lanPrefixes := []netip.Prefix{netip.MustParsePrefix("192.168.4.0/22")}
	e.rec.AdminPort = model.AdminPort
	e.rec.LAN = func() []netip.Prefix { return lanPrefixes }
	e.up(t)
	for _, want := range []string{"tcp dport 51821 ip saddr != @admin_allowed4 drop", "192.168.4.0/22",
		"10.8.0.0/24", "fe80::/10"} {
		if !strings.Contains(e.fw.text, want) {
			t.Errorf("the ruleset lacks %q:\n%s", want, e.fw.text)
		}
	}
	if res := e.sync(t); len(res.Changes) != 0 {
		t.Fatalf("an unchanged LAN changed something: %v", res.Changes)
	}

	// The router hands out a new IPv6 prefix: the next sync admits it.
	lanPrefixes = append(lanPrefixes, netip.MustParsePrefix("2001:db8:1234:5600::/64"))
	e.sync(t)
	if e.fw.applied != 2 || !strings.Contains(e.fw.text, "2001:db8:1234:5600::/64") {
		t.Fatalf("applied %d times; ruleset:\n%s", e.fw.applied, e.fw.text)
	}
}

func TestSettingsChangesApplyLive(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.up(t)
	if _, err := e.store.AddClient(ctx, "phone"); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	if _, err := e.store.UpdateSettings(ctx, func(s *model.Settings) error {
		s.ListenPort = 51900
		s.MTU = 1412
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := len(e.wg.Calls)
	e.sync(t)
	d := e.device(t)
	if d.ListenPort != 51900 || d.MTU != 1412 {
		t.Fatalf("device %+v", d)
	}
	for _, c := range e.wg.Calls[before:] {
		if strings.HasPrefix(c, "create") || strings.HasPrefix(c, "delete") {
			t.Fatalf("a settings change recreated the interface: %v", e.wg.Calls[before:])
		}
	}
	if len(d.Peers) != 1 {
		t.Fatal("a settings change dropped the peer")
	}
}

func TestFirewallFailureStillConfiguresTheTunnel(t *testing.T) {
	e := newEnv(t)
	e.fw.err = errors.New("nft isn't installed")
	_, err := e.rec.Up(context.Background())
	if err == nil || !strings.Contains(err.Error(), "nft isn't installed") {
		t.Fatalf("err %v", err)
	}
	if d := e.device(t); !d.Up || d.PrivateKey == (wgtypes.Key{}) {
		t.Fatal("the tunnel wasn't configured after a firewall failure")
	}
}

func TestDown(t *testing.T) {
	e := newEnv(t)
	e.up(t)
	if err := e.rec.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.wg.Device("wg0"); !errors.Is(err, wg.ErrNoDevice) {
		t.Fatal("the interface still exists")
	}
	if e.fw.exists || e.fw.removed != 1 {
		t.Fatalf("firewall %+v", e.fw)
	}
	// Down on a stopped tunnel is fine.
	if err := e.rec.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFileLockSerializes(t *testing.T) {
	l := FileLock{Path: filepath.Join(t.TempDir(), "lock")}
	unlock, err := l.Lock()
	if err != nil {
		t.Fatal(err)
	}
	var acquired atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		u, err := l.Lock()
		if err != nil {
			t.Error(err)
			return
		}
		acquired.Store(true)
		u()
	}()
	time.Sleep(100 * time.Millisecond)
	if acquired.Load() {
		t.Fatal("a second holder took the lock while the first held it")
	}
	unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the second holder never got the lock")
	}
	if !acquired.Load() {
		t.Fatal("the second holder didn't get the lock")
	}
}

// The admin's extra sources reach the nftables ruleset, and leave it again.
func TestExtraAdminSourcesReachTheRuleset(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.rec.AdminPort = model.AdminPort
	e.rec.LAN = func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("192.168.4.0/22")} }
	e.up(t)
	if strings.Contains(e.fw.text, "100.64.10.0/24") {
		t.Fatalf("the ruleset admits Tailscale before it's set:\n%s", e.fw.text)
	}

	set := func(ps ...netip.Prefix) {
		t.Helper()
		if _, err := e.store.UpdateSettings(ctx, func(s *model.Settings) error { s.AdminAllowed = ps; return nil }); err != nil {
			t.Fatal(err)
		}
		e.sync(t)
	}
	set(netip.MustParsePrefix("100.64.10.0/24"), netip.MustParsePrefix("fd7a:115c:a1e0::/48"))
	for _, want := range []string{"100.64.10.0/24", "fd7a:115c:a1e0::/48", "192.168.4.0/22", "10.8.0.0/24"} {
		if !strings.Contains(e.fw.text, want) {
			t.Errorf("the ruleset lacks %q:\n%s", want, e.fw.text)
		}
	}
	applied := e.fw.applied
	if res := e.sync(t); len(res.Changes) != 0 || e.fw.applied != applied {
		t.Fatalf("an unchanged setting changed something: %v", res.Changes)
	}

	set()
	if strings.Contains(e.fw.text, "100.64.10.0/24") || strings.Contains(e.fw.text, "fd7a:115c:a1e0::/48") {
		t.Fatalf("the ruleset still admits the removed sources:\n%s", e.fw.text)
	}
}

func (e *env) plan(t *testing.T) Result {
	t.Helper()
	res, err := e.rec.Plan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A plan says what a sync would do, and does none of it.
func TestPlanReportsWhatSyncWouldDoAndChangesNothing(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.up(t)
	phone, _ := e.store.AddClient(ctx, "phone")
	e.sync(t)
	s, _ := e.store.Settings(ctx)
	srv, _ := s.ServerAddrs()
	v6 := netip.PrefixFrom(srv.IPv6, 64)

	// Nothing has drifted, so there's nothing to do.
	if res := e.plan(t); len(res.Changes) != 0 || res.TunnelDown {
		t.Fatalf("a plan for a tunnel in step: %+v", res)
	}

	// Drift every kind of thing the reconciler corrects: a peer, the MTU, the listen port, an
	// address, and the ruleset.
	stray, _ := wgtypes.GeneratePrivateKey()
	port := 51999
	_ = e.wg.Configure("wg0", wgtypes.Config{ListenPort: &port, Peers: []wgtypes.PeerConfig{
		{PublicKey: phone.PublicKey, Remove: true},
		{PublicKey: stray.PublicKey()},
	}})
	_ = e.wg.SetMTU("wg0", 1500)
	_ = e.wg.DelAddr("wg0", v6)
	e.fw.exists = false
	e.wg.Calls = nil
	appliedBefore := e.fw.applied

	planned := e.plan(t)
	if len(planned.Changes) < 5 {
		t.Fatalf("the plan lists %d changes, want one for each kind of drift: %v", len(planned.Changes), planned.Changes)
	}
	// It touched nothing: no changing call reached the backend, and the table is still gone.
	if len(e.wg.Calls) != 0 || e.fw.applied != appliedBefore || e.fw.exists {
		t.Fatalf("a plan changed something: calls %v, firewall %+v", e.wg.Calls, e.fw)
	}
	d := e.device(t)
	if d.MTU != 1500 || d.ListenPort != 51999 || slices.Contains(d.Addrs, v6) {
		t.Fatalf("a plan changed the device: %+v", d)
	}
	// Asking twice gives the same answer.
	if again := e.plan(t); !slices.Equal(again.Changes, planned.Changes) {
		t.Fatalf("a second plan differs:\n%v\n%v", again.Changes, planned.Changes)
	}

	// And a sync then does exactly what the plan said.
	done := e.sync(t)
	if !slices.Equal(done.Changes, planned.Changes) {
		t.Fatalf("sync did not do what the plan said:\n plan: %v\n sync: %v", planned.Changes, done.Changes)
	}
	if res := e.plan(t); len(res.Changes) != 0 {
		t.Fatalf("a plan after the sync still has changes: %v", res.Changes)
	}
}

func TestPlanOfAStoppedTunnelSaysSo(t *testing.T) {
	e := newEnv(t)
	res := e.plan(t)
	if !res.TunnelDown || len(res.Changes) != 0 {
		t.Fatalf("plan of a tunnel that isn't up: %+v", res)
	}
	if len(e.wg.Calls) != 0 || e.fw.applied != 0 {
		t.Fatalf("a plan created something: %v, %+v", e.wg.Calls, e.fw)
	}
}

const globalTag = 0xa1b2c3d4

var (
	currentPrefix = netip.MustParsePrefix("2001:db8:1234:5600::/64")
	formerPrefix  = netip.MustParsePrefix("2001:db8:ffff:1::/64")
	currentPool   = netip.MustParsePrefix("2001:db8:1234:5600:a1b2:c3d4::/96")
	formerPool    = netip.MustParsePrefix("2001:db8:ffff:1:a1b2:c3d4::/96")
)

// newGlobalEnv is an env whose global IPv6 is on, with the given prefixes (the current one
// first) and eth0 as the uplink that has the current one.
func newGlobalEnv(t *testing.T, prefixes ...netip.Prefix) *env {
	t.Helper()
	e := newEnv(t)
	e.settings(t, func(s *model.Settings) {
		s.GlobalIPv6, s.GlobalTag, s.GlobalPrefixes = true, globalTag, prefixes
	})
	e.rec.Global = func() []lan.GlobalPrefix {
		return []lan.GlobalPrefix{{Interface: "eth0", Prefix: currentPrefix}}
	}
	return e
}

func (e *env) settings(t *testing.T, change func(*model.Settings)) {
	t.Helper()
	if _, err := e.store.UpdateSettings(context.Background(), func(s *model.Settings) error {
		change(s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *env) addClient(t *testing.T, name string, inbound bool) model.Client {
	t.Helper()
	c, err := e.store.AddClient(context.Background(), name)
	if err == nil && inbound {
		c, err = e.store.SetInboundIPv6(context.Background(), store.ByName(name), true)
	}
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (e *env) globalAddr(t *testing.T, c model.Client) netip.Addr {
	t.Helper()
	s, err := e.store.Settings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a, ok := s.GlobalAddr(c)
	if !ok {
		t.Fatalf("%s has no global address", c.Name)
	}
	return a
}

func (e *env) wantProxies(t *testing.T, want ...wg.Proxy) {
	t.Helper()
	got, err := e.wg.Proxies()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("proxy entries %v, want %v", got, want)
	}
}

// inboundAllowed returns the elements of the applied ruleset's inbound_allowed6 set.
func (e *env) inboundAllowed(t *testing.T) string {
	t.Helper()
	_, set, ok := strings.Cut(e.fw.text, "set inbound_allowed6 {")
	if !ok {
		t.Fatalf("the ruleset has no inbound_allowed6 set:\n%s", e.fw.text)
	}
	set, _, _ = strings.Cut(set, "\n\t}")
	_, elements, _ := strings.Cut(set, "elements = ")
	return elements
}

func (e *env) wantRule(t *testing.T, want string) {
	t.Helper()
	if !strings.Contains(e.fw.text, want) {
		t.Fatalf("the ruleset lacks %q:\n%s", want, e.fw.text)
	}
}

func TestGlobalIPv6IsApplied(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	phone := e.addClient(t, "phone", true)
	addr := e.globalAddr(t, phone)
	res := e.up(t)

	d := e.device(t)
	if !slices.Contains(d.Addrs, netip.MustParsePrefix("2001:db8:1234:5600:a1b2:c3d4:0:1/96")) || len(d.Addrs) != 3 {
		t.Errorf("addresses %v, want the pool's ::1/96 besides the VPN's two", d.Addrs)
	}
	if want := append(phone.AllowedIPs(), netip.PrefixFrom(addr, 128)); !samePrefixes(d.Peers[0].AllowedIPs, want) {
		t.Errorf("AllowedIPs %v, want %v", d.Peers[0].AllowedIPs, want)
	}
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: addr})
	if want := "added proxy entry " + addr.String() + " on eth0"; !slices.Contains(res.Changes, want) {
		t.Errorf("changes %q lack %q", res.Changes, want)
	}
	e.wantRule(t, `ip6 saddr `+currentPool.String()+` oifname != { "wg0", "eth0" } masquerade`)
	if got, want := e.inboundAllowed(t), "{ "+addr.String()+"/128 }"; got != want {
		t.Errorf("inbound allowed to %s, want %s", got, want)
	}

	// The next run has nothing to do.
	calls := len(e.wg.Calls)
	if res := e.sync(t); len(res.Changes) != 0 || len(e.wg.Calls) != calls || e.fw.applied != 1 {
		t.Fatalf("a repeat run changed %v, calls %v", res.Changes, e.wg.Calls[calls:])
	}
}

// At boot the uplink may have no prefix yet: clients are translated until it does.
func TestGlobalIPv6WaitsForThePrefix(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	detected := []lan.GlobalPrefix{{Interface: "eth0", Prefix: formerPrefix}}
	e.rec.Global = func() []lan.GlobalPrefix { return detected }
	phone := e.addClient(t, "phone", false)
	e.up(t)
	e.wantProxies(t)
	e.wantRule(t, `ip6 saddr `+currentPool.String()+` oifname != "wg0" masquerade`)

	detected = []lan.GlobalPrefix{{Interface: "eth0", Prefix: formerPrefix}, {Interface: "eth1", Prefix: currentPrefix}}
	e.sync(t)
	e.wantProxies(t, wg.Proxy{Interface: "eth1", Addr: e.globalAddr(t, phone)})
	e.wantRule(t, `ip6 saddr `+currentPool.String()+` oifname != { "wg0", "eth1" } masquerade`)

	// Without a lookup at all, there is no uplink either.
	e.rec.Global = nil
	e.sync(t)
	e.wantProxies(t)
}

func TestPausedClientHasNoProxy(t *testing.T) {
	ctx := context.Background()
	e := newGlobalEnv(t, currentPrefix)
	phone, laptop := e.addClient(t, "phone", true), e.addClient(t, "laptop", true)
	e.up(t)
	phoneAddr, laptopAddr := e.globalAddr(t, phone), e.globalAddr(t, laptop)
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: phoneAddr}, wg.Proxy{Interface: "eth0", Addr: laptopAddr})
	if got, want := e.inboundAllowed(t), "{ "+phoneAddr.String()+"/128, "+laptopAddr.String()+"/128 }"; got != want {
		t.Fatalf("inbound allowed to %s, want %s", got, want)
	}

	if _, err := e.store.SetEnabled(ctx, store.ByName("phone"), false); err != nil {
		t.Fatal(err)
	}
	res := e.sync(t)
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: laptopAddr})
	if want := "removed proxy entry " + phoneAddr.String() + " on eth0"; !slices.Contains(res.Changes, want) {
		t.Errorf("changes %q lack %q", res.Changes, want)
	}
	if got, want := e.inboundAllowed(t), "{ "+laptopAddr.String()+"/128 }"; got != want {
		t.Fatalf("inbound allowed to %s, want %s", got, want)
	}

	// The paused client's entry goes even when the firewall and the device both fail.
	if _, err := e.store.SetEnabled(ctx, store.ByName("laptop"), false); err != nil {
		t.Fatal(err)
	}
	e.fw.err = errors.New("nft isn't installed")
	e.wg.Err = errors.New("configure refused")
	_, err := e.rec.Sync(ctx)
	if err == nil || !strings.Contains(err.Error(), "nft isn't installed") || !strings.Contains(err.Error(), "configure refused") {
		t.Fatalf("err %v, want both failures", err)
	}
	e.wantProxies(t)
}

// Only a client that was set to allow inbound connections gets them. The others still have a
// proxy entry, for the replies to their own.
func TestInboundIsBlockedByDefault(t *testing.T) {
	ctx := context.Background()
	e := newGlobalEnv(t, currentPrefix)
	phone, laptop := e.addClient(t, "phone", false), e.addClient(t, "laptop", true)
	e.up(t)
	phoneAddr, laptopAddr := e.globalAddr(t, phone), e.globalAddr(t, laptop)
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: phoneAddr}, wg.Proxy{Interface: "eth0", Addr: laptopAddr})
	if got, want := e.inboundAllowed(t), "{ "+laptopAddr.String()+"/128 }"; got != want {
		t.Fatalf("inbound allowed to %s, want %s", got, want)
	}

	if _, err := e.store.SetInboundIPv6(ctx, store.ByName("laptop"), false); err != nil {
		t.Fatal(err)
	}
	e.sync(t)
	if got := e.inboundAllowed(t); got != "" {
		t.Fatalf("inbound allowed to %s, want none", got)
	}
}

func TestForeignProxyEntriesStay(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	foreign := wg.Proxy{Interface: "eth0", Addr: netip.MustParseAddr("2001:db8:1234:5600::99")}
	if err := e.wg.AddProxy(foreign); err != nil {
		t.Fatal(err)
	}
	phone := e.addClient(t, "phone", false)
	e.up(t)
	e.wantProxies(t, foreign, wg.Proxy{Interface: "eth0", Addr: e.globalAddr(t, phone)})
	e.sync(t)
	if err := e.rec.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantProxies(t, foreign)
}

func TestStaleProxyEntriesGo(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	phone := e.addClient(t, "phone", false)
	addr := e.globalAddr(t, phone)
	for _, p := range []wg.Proxy{
		{Interface: "eth0", Addr: netip.MustParseAddr("2001:db8:ffff:1:a1b2:c3d4:0:2")},
		{Interface: "eth1", Addr: addr},
	} {
		if err := e.wg.AddProxy(p); err != nil {
			t.Fatal(err)
		}
	}
	e.up(t)
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: addr})

	// Turning the feature off removes the rest: the tag is still there to know them by.
	e.settings(t, func(s *model.Settings) { s.GlobalIPv6 = false })
	e.sync(t)
	e.wantProxies(t)
}

func TestFormerPrefixKeepsPeerIPs(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix, formerPrefix)
	phone := e.addClient(t, "phone", true)
	addr := e.globalAddr(t, phone)
	e.up(t)

	d := e.device(t)
	server := netip.MustParsePrefix("2001:db8:ffff:1:a1b2:c3d4:0:1/96")
	if !slices.Contains(d.Addrs, server) || len(d.Addrs) != 4 {
		t.Errorf("addresses %v, want %s among 4", d.Addrs, server)
	}
	b := addr.As16()
	former := formerPool.Addr().As16()
	copy(b[:12], former[:12])
	formerAddr := netip.AddrFrom16(b)
	if ips := d.Peers[0].AllowedIPs; !slices.Contains(ips, netip.PrefixFrom(formerAddr, 128)) || len(ips) != 4 {
		t.Errorf("AllowedIPs %v, want %s/128 among 4", ips, formerAddr)
	}
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: addr})
	e.wantRule(t, `ip6 saddr `+formerPool.String()+` oifname != "wg0" masquerade`)
	// Allowing inbound opens the current address only.
	if got, want := e.inboundAllowed(t), "{ "+addr.String()+"/128 }"; got != want {
		t.Errorf("inbound allowed to %s, want %s", got, want)
	}
}

// Without the rules that filter inbound connections, a proxy entry would expose the client.
func TestNoProxyWithoutTheFirewall(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	e.addClient(t, "phone", false)
	e.fw.err = errors.New("nft isn't installed")
	_, err := e.rec.Up(context.Background())
	if err == nil || !strings.Contains(err.Error(), "nft isn't installed") {
		t.Fatalf("err %v", err)
	}
	if d := e.device(t); !d.Up || len(d.Peers) != 1 {
		t.Fatalf("the tunnel wasn't configured: %+v", d)
	}
	for _, c := range e.wg.Calls {
		if strings.HasPrefix(c, "proxy add") {
			t.Fatalf("a proxy entry was added without the firewall: %v", e.wg.Calls)
		}
	}

	// It's added once the firewall works.
	e.fw.err = nil
	e.sync(t)
	if ps, _ := e.wg.Proxies(); len(ps) != 1 {
		t.Fatalf("proxy entries %v, want 1", ps)
	}
}

// The rules may be gone when they can't be applied (a flushed table, and nft failing), so the
// entries that were there go too, until the firewall works again.
func TestFirewallFailureRemovesOurProxies(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	foreign := wg.Proxy{Interface: "eth0", Addr: netip.MustParseAddr("2001:db8:1234:5600::99")}
	if err := e.wg.AddProxy(foreign); err != nil {
		t.Fatal(err)
	}
	phone := e.addClient(t, "phone", false)
	ours := wg.Proxy{Interface: "eth0", Addr: e.globalAddr(t, phone)}
	e.up(t)
	e.wantProxies(t, foreign, ours)

	e.fw.exists, e.fw.err = false, errors.New("nft isn't installed")
	laptop := e.addClient(t, "laptop", false)
	res, err := e.rec.Sync(context.Background())
	if err == nil || !strings.Contains(err.Error(), "nft isn't installed") {
		t.Fatalf("err %v", err)
	}
	e.wantProxies(t, foreign)
	if want := "removed proxy entry " + ours.Addr.String() + " on eth0"; !slices.Contains(res.Changes, want) {
		t.Errorf("changes %q lack %q", res.Changes, want)
	}
	if ks := peerKeys(e.device(t)); len(ks) != 2 || !slices.Contains(ks, laptop.PublicKey) {
		t.Fatalf("peers %v, want both clients", ks)
	}

	e.fw.err = nil
	e.sync(t)
	e.wantProxies(t, foreign, ours, wg.Proxy{Interface: "eth0", Addr: e.globalAddr(t, laptop)})
}

// failingProxies is a backend whose proxy entries can't be added for one address, or listed.
type failingProxies struct {
	wg.Backend
	addr    netip.Addr
	listErr error
}

func (f failingProxies) AddProxy(p wg.Proxy) error {
	if p.Addr == f.addr {
		return errors.New("add refused")
	}
	return f.Backend.AddProxy(p)
}

func (f failingProxies) Proxies() ([]wg.Proxy, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.Backend.Proxies()
}

func TestProxyFailureLeavesTheTunnelUp(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	phone, laptop := e.addClient(t, "phone", false), e.addClient(t, "laptop", false)
	e.rec.WG = failingProxies{Backend: e.wg, addr: e.globalAddr(t, phone)}
	res, err := e.rec.Up(context.Background())
	if err == nil || !strings.Contains(err.Error(), "add refused") {
		t.Fatalf("err %v", err)
	}
	if d := e.device(t); !d.Up || len(d.Peers) != 2 || len(d.Addrs) != 3 {
		t.Fatalf("the tunnel wasn't configured: %+v", d)
	}
	// One client's failure isn't another's, and isn't reported as a change.
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: e.globalAddr(t, laptop)})
	if want := "added proxy entry " + e.globalAddr(t, phone).String() + " on eth0"; slices.Contains(res.Changes, want) {
		t.Fatalf("changes %q list an entry that wasn't added", res.Changes)
	}
}

// failingPools is a backend that refuses to add or remove the /96 addresses in fail.
type failingPools struct {
	wg.Backend
	fail []netip.Prefix
}

func (f failingPools) AddAddr(name string, a netip.Prefix) error {
	if slices.Contains(f.fail, a.Masked()) {
		return errors.New("pool address refused")
	}
	return f.Backend.AddAddr(name, a)
}

func (f failingPools) DelAddr(name string, a netip.Prefix) error {
	if slices.Contains(f.fail, a.Masked()) {
		return errors.New("pool address kept")
	}
	return f.Backend.DelAddr(name, a)
}

// Global IPv6 is an extra: when a pool's address can't be added, every client still has the VPN.
func TestPoolAddressFailureLeavesTheTunnelUp(t *testing.T) {
	for _, tc := range []struct {
		name    string
		on      bool
		fail    []netip.Prefix
		addrs   int
		proxies int
	}{
		{"on, every pool refused", true, []netip.Prefix{currentPool, formerPool}, 2, 0},
		// Without its address there's no route into the tunnel for the current pool.
		{"on, the current pool refused", true, []netip.Prefix{currentPool}, 3, 0},
		{"on, the former pool refused", true, []netip.Prefix{formerPool}, 3, 1},
		{"off, former pools refused", false, []netip.Prefix{currentPool, formerPool}, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			e := newGlobalEnv(t, currentPrefix, formerPrefix)
			e.settings(t, func(s *model.Settings) { s.GlobalIPv6 = tc.on })
			phone := e.addClient(t, "phone", false)
			e.rec.WG = failingPools{Backend: e.wg, fail: tc.fail}
			s, _ := e.store.Settings(ctx)
			srv, _ := s.ServerAddrs()

			// The first run creates the interface, and later ones don't stop at the failure either.
			for _, run := range []func(context.Context) (Result, error){e.rec.Up, e.rec.Sync} {
				if _, err := run(ctx); err == nil || !strings.Contains(err.Error(), "pool address refused") {
					t.Fatalf("err %v", err)
				}
				d := e.device(t)
				if !d.Up || d.MTU != s.MTU || !slices.Equal(peerKeys(d), []wgtypes.Key{phone.PublicKey}) {
					t.Fatalf("the tunnel wasn't configured: %+v", d)
				}
				if len(d.Addrs) != tc.addrs || !slices.Contains(d.Addrs, netip.PrefixFrom(srv.IPv4, 24)) ||
					!slices.Contains(d.Addrs, netip.PrefixFrom(srv.IPv6, 64)) {
					t.Fatalf("addresses %v, want both of the VPN's among %d", d.Addrs, tc.addrs)
				}
				if ps, _ := e.wg.Proxies(); len(ps) != tc.proxies {
					t.Fatalf("proxy entries %v, want %d", ps, tc.proxies)
				}
			}

			// It heals on the next run that can add them.
			e.rec.WG = e.wg
			e.sync(t)
			if d := e.device(t); len(d.Addrs) != 4 {
				t.Fatalf("addresses %v, want 4", d.Addrs)
			}
		})
	}
}

// A dropped pool's address that can't be removed stops nothing else either.
func TestPoolAddressRemovalFailureStopsNothing(t *testing.T) {
	ctx := context.Background()
	e := newGlobalEnv(t, currentPrefix, formerPrefix)
	phone := e.addClient(t, "phone", false)
	e.up(t)
	e.settings(t, func(s *model.Settings) { s.GlobalPrefixes = []netip.Prefix{currentPrefix} })
	_ = e.wg.DelAddr("wg0", netip.PrefixFrom(currentPool.Addr().Next(), 96))
	stray := netip.MustParsePrefix("192.168.99.1/24")
	_ = e.wg.AddAddr("wg0", stray)
	e.rec.WG = failingPools{Backend: e.wg, fail: []netip.Prefix{formerPool}}
	if _, err := e.rec.Sync(ctx); err == nil || !strings.Contains(err.Error(), "pool address kept") {
		t.Fatalf("err %v", err)
	}
	d := e.device(t)
	if slices.Contains(d.Addrs, stray) || !slices.Contains(d.Addrs, netip.PrefixFrom(currentPool.Addr().Next(), 96)) {
		t.Fatalf("addresses %v, want the current pool's and not %s", d.Addrs, stray)
	}
	e.wantProxies(t, wg.Proxy{Interface: "eth0", Addr: e.globalAddr(t, phone)})

	e.rec.WG = e.wg
	e.sync(t)
	if d := e.device(t); len(d.Addrs) != 3 {
		t.Fatalf("addresses %v, want 3", d.Addrs)
	}
}

func TestDownRemovesOurProxies(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	e.addClient(t, "phone", false)
	e.addClient(t, "laptop", false)
	e.up(t)
	e.wg.Calls = nil
	if err := e.rec.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.wantProxies(t)
	if n := len(e.wg.Calls); n != 3 || e.wg.Calls[n-1] != "delete wg0" {
		t.Fatalf("calls %v, want the entries removed before the interface", e.wg.Calls)
	}

	// Entries that can't be read don't keep the tunnel up.
	e.up(t)
	e.rec.WG = failingProxies{Backend: e.wg, listErr: errors.New("list refused")}
	if err := e.rec.Down(context.Background()); err == nil || !strings.Contains(err.Error(), "list refused") {
		t.Fatalf("err %v", err)
	}
	if _, err := e.wg.Device("wg0"); !errors.Is(err, wg.ErrNoDevice) || e.fw.exists {
		t.Fatal("the interface or the firewall table is still there")
	}
}

func TestPlanAddsNoProxy(t *testing.T) {
	e := newGlobalEnv(t, currentPrefix)
	e.up(t)
	stale := wg.Proxy{Interface: "eth1", Addr: netip.MustParseAddr("2001:db8:1234:5600:a1b2:c3d4:0:99")}
	if err := e.wg.AddProxy(stale); err != nil {
		t.Fatal(err)
	}
	phone := e.addClient(t, "phone", false)
	addr := e.globalAddr(t, phone)
	e.wg.Calls = nil
	planned := e.plan(t)
	for _, want := range []string{
		"added proxy entry " + addr.String() + " on eth0",
		"removed proxy entry " + stale.Addr.String() + " on eth1",
	} {
		if !slices.Contains(planned.Changes, want) {
			t.Fatalf("the plan %q lacks %q", planned.Changes, want)
		}
	}
	e.wantProxies(t, stale)
	if len(e.wg.Calls) != 0 {
		t.Fatalf("a plan changed something: %v", e.wg.Calls)
	}
	if done := e.sync(t); !slices.Equal(done.Changes, planned.Changes) {
		t.Fatalf("sync did not do what the plan said:\n plan: %v\n sync: %v", planned.Changes, done.Changes)
	}
}

// A former prefix may belong to someone else by now, so no pool may ever reach the admin UI.
func TestPoolsAreNotAdminSources(t *testing.T) {
	adminSets := func(prefixes ...netip.Prefix) string {
		e := newGlobalEnv(t, prefixes...)
		// Each database makes its own VPN subnet, which is on the list.
		e.settings(t, func(s *model.Settings) { s.IPv6 = netip.MustParsePrefix("fd3a:5c1e:92b0:1::/64") })
		e.rec.AdminPort = model.AdminPort
		e.rec.LAN = func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("192.168.4.0/22")} }
		e.up(t)
		_, sets, _ := strings.Cut(e.fw.text, "set admin_allowed4")
		sets, _, ok := strings.Cut(sets, "chain input")
		if !ok {
			t.Fatalf("no admin sets:\n%s", e.fw.text)
		}
		return sets
	}
	without, with := adminSets(currentPrefix), adminSets(currentPrefix, formerPrefix)
	if with != without {
		t.Fatalf("a former pool changed the admin allowlist:\n%s\nwithout it:\n%s", with, without)
	}
	if strings.Contains(with, "2001:db8:") {
		t.Fatalf("a pool is on the admin allowlist:\n%s", with)
	}
}

// Never turned on, global IPv6 reads nothing and renders nothing.
func TestGlobalIPv6NeverOnTouchesNothing(t *testing.T) {
	e := newEnv(t)
	e.rec.WG = failingProxies{Backend: e.wg, listErr: errors.New("the proxy entries were read")}
	e.rec.Global = func() []lan.GlobalPrefix {
		t.Error("the uplink's prefix was read")
		return nil
	}
	e.addClient(t, "phone", true)
	e.up(t)
	e.sync(t)
	if strings.Contains(e.fw.text, "inbound_allowed6") {
		t.Fatalf("the ruleset has global IPv6 rules:\n%s", e.fw.text)
	}
	if err := e.rec.Down(context.Background()); err != nil {
		t.Fatal(err)
	}
}
