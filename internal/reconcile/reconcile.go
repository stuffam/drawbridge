// Package reconcile applies the database's desired state to the kernel: the WireGuard
// interface, its peers and addresses, the clients' proxy NDP entries, and the nftables table
// (docs/PLAN.md §4.3, ADR 0004). It's idempotent: running it again changes nothing unless
// something drifted.
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"github.com/stuffam/drawbridge/internal/firewall"
	"github.com/stuffam/drawbridge/internal/ipam"
	"github.com/stuffam/drawbridge/internal/lan"
	"github.com/stuffam/drawbridge/internal/model"
	"github.com/stuffam/drawbridge/internal/wg"
)

// State is the desired state's source: the store.
type State interface {
	Settings(ctx context.Context) (model.Settings, error)
	Clients(ctx context.Context) ([]model.Client, error)
}

// Firewall applies and inspects the nftables table.
type Firewall interface {
	Apply(ctx context.Context, rs firewall.Ruleset) error
	Remove(ctx context.Context) error
	Check(ctx context.Context, rs firewall.Ruleset) (firewall.TableState, error)
}

// Locker serializes reconciles across processes: the tunnel unit and the daemon.
type Locker interface {
	Lock() (unlock func(), err error)
}

// Reconciler applies desired state to the kernel.
type Reconciler struct {
	State    State
	WG       wg.Backend
	Firewall Firewall
	// Lock, when set, is held around every run, in addition to an in-process mutex.
	Lock Locker
	Log  *slog.Logger
	// AdminPort, when set, adds the firewall rules that keep the web UI's port to the
	// allowlist: loopback, link-local, the VPN, and LAN's subnets, which LAN returns
	// (nil for none).
	AdminPort uint16
	LAN       func() []netip.Prefix
	// Global returns the public IPv6 prefixes the uplinks have now (nil for none). The one
	// that is the settings' current prefix names the uplink that clients' global addresses are
	// on. It's only called while global IPv6 is on.
	Global func() []lan.GlobalPrefix

	mu sync.Mutex
}

// Result describes one run.
type Result struct {
	// TunnelDown means the interface doesn't exist and the run was a Sync, so nothing
	// was applied: the tunnel's lifecycle belongs to drawbridge-tunnel.service (ADR 0008).
	TunnelDown bool
	// Changes lists what the run changed, for the log. It's empty when nothing drifted.
	Changes []string
}

// GlobalIPv6Error is a run's error when only global IPv6 failed: the firewall, the interface, and
// the VPN's addresses are as they should be. A run in which one of those failed too returns no
// GlobalIPv6Error, so finding one (errors.As) means that the VPN works.
type GlobalIPv6Error struct{ Err error }

func (e *GlobalIPv6Error) Error() string { return e.Err.Error() }
func (e *GlobalIPv6Error) Unwrap() error { return e.Err }

// Up brings the tunnel up: it creates the interface if it's missing, then applies
// everything. drawbridge-tunnel.service runs it at boot.
func (r *Reconciler) Up(ctx context.Context) (Result, error) {
	return r.run(ctx, true)
}

// Sync applies everything to an existing interface. If the interface is missing, it
// does nothing and reports TunnelDown, so the daemon never brings up a tunnel the admin
// stopped. The daemon runs it after every change and every 30 seconds.
func (r *Reconciler) Sync(ctx context.Context) (Result, error) {
	return r.run(ctx, false)
}

// Down deletes the interface, the nftables table, and this installation's proxy entries.
func (r *Reconciler) Down(ctx context.Context) error {
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	s, err := r.State.Settings(ctx)
	if err != nil {
		return err
	}
	// The entries go first, so the host stops answering for the clients while the firewall
	// still filters what reaches them.
	t := target{wg: r.WG, fw: r.Firewall}
	proxyErr := syncProxies(t, s, nil, "", &Result{})
	return errors.Join(proxyErr, r.WG.Delete(s.Interface), r.Firewall.Remove(ctx))
}

func (r *Reconciler) lock() (func(), error) {
	r.mu.Lock()
	if r.Lock == nil {
		return r.mu.Unlock, nil
	}
	unlock, err := r.Lock.Lock()
	if err != nil {
		r.mu.Unlock()
		return nil, fmt.Errorf("taking the reconcile lock: %w", err)
	}
	return func() { unlock(); r.mu.Unlock() }, nil
}

// target is what a run changes: the WireGuard interface and the firewall. A dry run
// (Plan) swaps in versions that change nothing, so it takes the same steps and reports what
// each would have done.
type target struct {
	wg wg.Backend
	fw Firewall
}

func (r *Reconciler) run(ctx context.Context, create bool) (Result, error) {
	return r.runOn(ctx, create, target{wg: r.WG, fw: r.Firewall})
}

// Plan reports what Sync would change, and changes nothing: the changes are the lines Sync
// would log, and an interface that doesn't exist reports TunnelDown, as Sync does.
func (r *Reconciler) Plan(ctx context.Context) (Result, error) {
	return r.runOn(ctx, false, target{wg: dryWG{r.WG}, fw: dryFirewall{r.Firewall}})
}

// dryWG reads the real interface and changes nothing.
type dryWG struct{ wg.Backend }

func (dryWG) Create(string) error                    { return nil }
func (dryWG) Delete(string) error                    { return nil }
func (dryWG) Configure(string, wgtypes.Config) error { return nil }
func (dryWG) SetMTU(string, int) error               { return nil }
func (dryWG) AddAddr(string, netip.Prefix) error     { return nil }
func (dryWG) DelAddr(string, netip.Prefix) error     { return nil }
func (dryWG) SetUp(string) error                     { return nil }
func (dryWG) AddProxy(wg.Proxy) error                { return nil }
func (dryWG) DelProxy(wg.Proxy) error                { return nil }

// dryFirewall checks the real table and applies nothing.
type dryFirewall struct{ Firewall }

func (dryFirewall) Apply(context.Context, firewall.Ruleset) error { return nil }
func (dryFirewall) Remove(context.Context) error                  { return nil }

func (r *Reconciler) runOn(ctx context.Context, create bool, t target) (Result, error) {
	unlock, err := r.lock()
	if err != nil {
		return Result{}, err
	}
	defer unlock()

	s, err := r.State.Settings(ctx)
	if err != nil {
		return Result{}, err
	}
	clients, err := r.State.Clients(ctx)
	if err != nil {
		return Result{}, err
	}

	var res Result
	dev, err := t.wg.Device(s.Interface)
	if errors.Is(err, wg.ErrNoDevice) {
		if !create {
			return Result{TunnelDown: true}, nil
		}
		if err := t.wg.Create(s.Interface); err != nil {
			return res, err
		}
		res.Changes = append(res.Changes, "created "+s.Interface)
		dev, err = t.wg.Device(s.Interface)
	}
	if err != nil {
		return res, err
	}

	// The firewall goes first, so its rules exist before the interface comes up. A
	// firewall failure doesn't stop the tunnel from being configured.
	uplink := r.globalUplink(s)
	fwErr := r.syncFirewall(ctx, t, r.ruleset(s, clients, uplink), &res)
	wgErr := r.syncDevice(t, s, clients, dev, &res)
	// Global IPv6 comes after the interface is up with the VPN's own addresses, so nothing that
	// fails in it cuts the clients off from the VPN.
	routed, poolErr := syncPoolAddrs(t, s, dev, &res)
	// A proxy entry makes a client reachable from outside the VPN. When the rules that filter
	// those connections may not be in place, or the current pool has no route into the tunnel,
	// no entry is wanted, so the ones there are removed until a run puts that right.
	if fwErr != nil || !routed {
		uplink = ""
	}
	globalErr := errors.Join(poolErr, syncProxies(t, s, clients, uplink, &res))
	if fwErr == nil && wgErr == nil && globalErr != nil {
		return res, &GlobalIPv6Error{globalErr}
	}
	return res, errors.Join(fwErr, wgErr, globalErr)
}

// globalUplink returns the interface whose network has the settings' current global prefix,
// and "" when global IPv6 is off or no uplink has the prefix (early in boot, say).
func (r *Reconciler) globalUplink(s model.Settings) string {
	if _, on := s.GlobalPool(); !on || r.Global == nil {
		return ""
	}
	for _, g := range r.Global() {
		if g.Prefix == s.GlobalPrefixes[0] {
			return g.Interface
		}
	}
	return ""
}

func (r *Reconciler) ruleset(s model.Settings, clients []model.Client, uplink string) firewall.Ruleset {
	rules := firewall.Rules{
		Interface:       s.Interface,
		IPv4:            s.IPv4,
		IPv6:            s.IPv6,
		ClientIsolation: s.ClientIsolation,
		AdminPort:       r.AdminPort,
		GlobalUplink:    uplink,
		FormerPools:     s.FormerGlobalPools(),
	}
	if pool, on := s.GlobalPool(); on {
		rules.GlobalPool = pool
		for _, c := range clients {
			if a, ok := s.GlobalAddr(c); ok && c.Enabled && c.InboundIPv6 {
				rules.InboundAllowed = append(rules.InboundAllowed, a)
			}
		}
		// The same clients always render the same text, whatever order they're read in.
		slices.SortFunc(rules.InboundAllowed, netip.Addr.Compare)
	}
	if r.AdminPort != 0 {
		var lanPrefixes []netip.Prefix
		if r.LAN != nil {
			lanPrefixes = r.LAN()
		}
		rules.AdminAllowed = lan.Allowlist(s.AdminSources(), lanPrefixes)
	}
	return firewall.Render(rules)
}

// FirewallState compares the kernel's table with the ruleset for s and clients, for the doctor.
// It reads, and changes nothing.
func (r *Reconciler) FirewallState(ctx context.Context, s model.Settings, clients []model.Client) (firewall.TableState, error) {
	return r.Firewall.Check(ctx, r.ruleset(s, clients, r.globalUplink(s)))
}

func (r *Reconciler) syncFirewall(ctx context.Context, t target, rs firewall.Ruleset, res *Result) error {
	state, err := t.fw.Check(ctx, rs)
	if err != nil {
		return err
	}
	switch state {
	case firewall.TableMatches:
		return nil
	case firewall.TableUnchecked:
		// This process has applied no table to compare with (the daemon after the tunnel unit
		// loaded it at boot), so it applies one. Whether the table it replaces differed can't be
		// told, so it isn't reported as a change: every start of the daemon would log drift.
		return t.fw.Apply(ctx, rs)
	}
	if err := t.fw.Apply(ctx, rs); err != nil {
		return err
	}
	res.Changes = append(res.Changes, "applied nftables revision "+rs.Revision)
	return nil
}

func (r *Reconciler) syncDevice(t target, s model.Settings, clients []model.Client, dev wg.Device, res *Result) error {
	name := s.Interface
	cfg := wgtypes.Config{}
	changed := false

	if dev.PrivateKey != s.PrivateKey {
		cfg.PrivateKey = &s.PrivateKey
		changed = true
		res.Changes = append(res.Changes, "set the private key")
	}
	if dev.ListenPort != int(s.ListenPort) {
		port := int(s.ListenPort)
		cfg.ListenPort = &port
		changed = true
		res.Changes = append(res.Changes, fmt.Sprintf("set the listen port to %d", port))
	}

	peerChanges, peerLog := diffPeers(s, clients, dev.Peers)
	if len(peerChanges) > 0 {
		cfg.Peers = peerChanges
		changed = true
		res.Changes = append(res.Changes, peerLog...)
	}
	if changed {
		if err := t.wg.Configure(name, cfg); err != nil {
			return fmt.Errorf("configuring %s: %w", name, err)
		}
	}

	if dev.MTU != s.MTU {
		if err := t.wg.SetMTU(name, s.MTU); err != nil {
			return fmt.Errorf("setting the MTU of %s: %w", name, err)
		}
		res.Changes = append(res.Changes, fmt.Sprintf("set the MTU to %d", s.MTU))
	}

	if err := r.syncAddrs(t, s, dev, res); err != nil {
		return err
	}

	if !dev.Up {
		if err := t.wg.SetUp(name); err != nil {
			return fmt.Errorf("bringing %s up: %w", name, err)
		}
		res.Changes = append(res.Changes, "brought "+name+" up")
	}
	return nil
}

// syncAddrs sets the interface's VPN addresses. The global pools' are syncPoolAddrs's.
func (r *Reconciler) syncAddrs(t target, s model.Settings, dev wg.Device, res *Result) error {
	srv, err := s.ServerAddrs()
	if err != nil {
		return err
	}
	want := []netip.Prefix{netip.PrefixFrom(srv.IPv4, s.IPv4.Bits())}
	if srv.IPv6.IsValid() {
		want = append(want, netip.PrefixFrom(srv.IPv6, s.IPv6.Bits()))
	}
	for _, a := range dev.Addrs {
		if !slices.Contains(want, a) && !ipam.HasGlobalTag(a.Addr(), s.GlobalTag) {
			if err := t.wg.DelAddr(s.Interface, a); err != nil {
				return fmt.Errorf("removing address %s: %w", a, err)
			}
			res.Changes = append(res.Changes, "removed address "+a.String())
		}
	}
	for _, a := range want {
		if !slices.Contains(dev.Addrs, a) {
			if err := t.wg.AddAddr(s.Interface, a); err != nil {
				return fmt.Errorf("adding address %s: %w", a, err)
			}
			res.Changes = append(res.Changes, "added address "+a.String())
		}
	}
	return nil
}

// syncPoolAddrs gives the interface the server's address in each global pool. The pool's route
// through the tunnel comes with it, and beats the uplink's route to the /64 around it. One
// address's failure doesn't stop the others. routed reports whether the current pool's address is
// there; it's false when global IPv6 is off.
func syncPoolAddrs(t target, s model.Settings, dev wg.Device, res *Result) (routed bool, err error) {
	current, on := s.GlobalPool()
	pools := s.FormerGlobalPools()
	if on {
		pools = append([]netip.Prefix{current}, pools...)
	}
	var errs []error
	var want []netip.Prefix
	for _, pool := range pools {
		a, err := ipam.GlobalHost(pool, 1)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		want = append(want, netip.PrefixFrom(a, pool.Bits()))
	}
	for _, a := range dev.Addrs {
		if !ipam.HasGlobalTag(a.Addr(), s.GlobalTag) || slices.Contains(want, a) {
			continue
		}
		if err := t.wg.DelAddr(s.Interface, a); err != nil {
			errs = append(errs, fmt.Errorf("removing address %s: %w", a, err))
			continue
		}
		res.Changes = append(res.Changes, "removed address "+a.String())
	}
	for _, a := range want {
		if !slices.Contains(dev.Addrs, a) {
			if err := t.wg.AddAddr(s.Interface, a); err != nil {
				errs = append(errs, fmt.Errorf("adding address %s: %w", a, err))
				continue
			}
			res.Changes = append(res.Changes, "added address "+a.String())
		}
		routed = routed || on && a.Masked() == current
	}
	return routed, errors.Join(errs...)
}

// syncProxies makes the host answer neighbor solicitations on the uplink for each enabled
// client's current global address, and for no other address with this installation's tag, on any
// interface. With no uplink ("") it wants none. Entries without the tag are someone else's and
// stay.
func syncProxies(t target, s model.Settings, clients []model.Client, uplink string, res *Result) error {
	if s.GlobalTag == 0 {
		return nil
	}
	have, err := t.wg.Proxies()
	if err != nil {
		return fmt.Errorf("reading the proxy entries: %w", err)
	}
	var want []wg.Proxy
	if uplink != "" {
		for _, c := range clients {
			if a, ok := s.GlobalAddr(c); ok && c.Enabled {
				want = append(want, wg.Proxy{Interface: uplink, Addr: a})
			}
		}
	}
	// One entry's failure doesn't stop the others.
	var errs []error
	for _, p := range have {
		if !ipam.HasGlobalTag(p.Addr, s.GlobalTag) || slices.Contains(want, p) {
			continue
		}
		if err := t.wg.DelProxy(p); err != nil {
			errs = append(errs, fmt.Errorf("removing proxy entry %s on %s: %w", p.Addr, p.Interface, err))
			continue
		}
		res.Changes = append(res.Changes, fmt.Sprintf("removed proxy entry %s on %s", p.Addr, p.Interface))
	}
	for _, p := range want {
		if slices.Contains(have, p) {
			continue
		}
		if err := t.wg.AddProxy(p); err != nil {
			errs = append(errs, fmt.Errorf("adding proxy entry %s on %s: %w", p.Addr, p.Interface, err))
			continue
		}
		res.Changes = append(res.Changes, fmt.Sprintf("added proxy entry %s on %s", p.Addr, p.Interface))
	}
	return errors.Join(errs...)
}

// diffPeers returns the peer changes that turn current into the enabled clients, and a
// log line for each. Paused clients have no peer at all, so they can't complete a
// handshake (docs/PLAN.md §6.1). Unchanged peers aren't touched, so they keep their
// sessions.
func diffPeers(s model.Settings, clients []model.Client, current []wg.Peer) ([]wgtypes.PeerConfig, []string) {
	want := map[wgtypes.Key]model.Client{}
	for _, c := range clients {
		if c.Enabled {
			want[c.PublicKey] = c
		}
	}
	have := map[wgtypes.Key]wg.Peer{}
	for _, p := range current {
		have[p.PublicKey] = p
	}

	var changes []wgtypes.PeerConfig
	var log []string
	for _, p := range current {
		if _, ok := want[p.PublicKey]; !ok {
			changes = append(changes, wgtypes.PeerConfig{PublicKey: p.PublicKey, Remove: true})
			log = append(log, "removed peer "+p.PublicKey.String())
		}
	}
	for _, c := range clients {
		if !c.Enabled {
			continue
		}
		p, exists := have[c.PublicKey]
		allowed := s.PeerIPs(c)
		if exists && p.PresharedKey == c.PresharedKey && samePrefixes(p.AllowedIPs, allowed) {
			continue
		}
		psk := c.PresharedKey
		pc := wgtypes.PeerConfig{
			PublicKey:         c.PublicKey,
			PresharedKey:      &psk,
			ReplaceAllowedIPs: true,
		}
		for _, a := range allowed {
			pc.AllowedIPs = append(pc.AllowedIPs, wg.IPNet(a))
		}
		changes = append(changes, pc)
		if exists {
			log = append(log, "updated peer "+c.PublicKey.String())
		} else {
			log = append(log, "added peer "+c.PublicKey.String())
		}
	}
	return changes, log
}

func samePrefixes(a, b []netip.Prefix) bool {
	if len(a) != len(b) {
		return false
	}
	for _, p := range a {
		if !slices.Contains(b, p) {
			return false
		}
	}
	return true
}
