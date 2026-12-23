// Package service is Drawbridge's management logic, shared by the control socket (the
// CLI) and, from M2, the web API. Every change follows the same path: validate, save to
// the database, then reconcile (docs/PLAN.md §4.3).
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/stuffam/drawbridge/internal/auth"
	"github.com/stuffam/drawbridge/internal/clientconf"
	"github.com/stuffam/drawbridge/internal/diag"
	"github.com/stuffam/drawbridge/internal/keys"
	"github.com/stuffam/drawbridge/internal/model"
	"github.com/stuffam/drawbridge/internal/reconcile"
	"github.com/stuffam/drawbridge/internal/store"
	"github.com/stuffam/drawbridge/internal/tlscert"
	"github.com/stuffam/drawbridge/internal/wg"
)

// Service manages the server and its clients.
type Service struct {
	Store *store.Store
	Rec   *reconcile.Reconciler
	// WG is read for live peer status. It's the reconciler's backend.
	WG  wg.Backend
	Log *slog.Logger

	// Hasher, Limiter, and Sessions are for the admin login (auth.go). Hasher and
	// Limiter must be set before the login methods are used.
	Hasher   *auth.Hasher
	Limiter  *auth.Limiter
	Sessions SessionPolicy
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// DNSProbe tests one resolver address for ProbeDNS; nil sends a real query to port 53.
	// The fake backend and the tests replace it.
	DNSProbe func(ctx context.Context, addr netip.Addr) DNSProbe
	// Diag is what Diagnose reads the host with (diagnose.go); nil means the daemon
	// can't run the diagnostics.
	Diag *diag.Host
	// TLS is the web UI's certificate (certificate.go); nil means the daemon can't change it.
	TLS *tlscert.Store

	// SnapshotDir is where the nightly snapshots go (snapshots.go); empty means there are none.
	// SnapshotInterval is how old the newest may be before the next is made (zero means a day,
	// negative turns the nightly job off), and SnapshotKeep how many stay (zero means seven).
	SnapshotDir      string
	SnapshotInterval time.Duration
	SnapshotKeep     int
	// SecretKeyPath is the at-rest encryption key's file, which a backup carries (backup.go);
	// empty means the daemon can't make backups.
	SecretKeyPath string

	// TrafficRawInterval, TrafficRawRetention, and TrafficHourlyRetention configure the
	// traffic-history sampler (traffic.go); zero means the Default* constant there. They
	// exist so a host on an SD card can keep the conservative defaults while one on an
	// NVMe SSD can afford a finer interval or longer retention.
	TrafficRawInterval, TrafficRawRetention, TrafficHourlyRetention time.Duration
	// TrackInterval is how often the daemon calls TrackConnections; zero means
	// DefaultTrackInterval. The charts need it to turn the live samples into rates and to
	// know how long a stored bucket takes to settle (ClientsTraffic).
	TrackInterval time.Duration
	// trafficBuf is the in-memory buffer SampleTraffic accumulates into between flushes.
	// It's runtime state, not a dependency, and is touched only from the connTrackLoop
	// goroutine, so it needs no lock.
	trafficBuf *trafficBuffer
	// live is the last couple of minutes of polls, for the chart's shortest range. Unlike
	// trafficBuf, API requests read it while the connTrackLoop goroutine writes it, so it
	// has its own lock.
	live liveTraffic
	// sessionLive holds open sessions' latest bytes between the flushes that save them.
	sessionLive sessionTotals
	// bus hands each recorded event to the streams that are watching.
	bus eventBus
	// AdGuardSyncInterval is how often the name sync looks again when nothing prompted it, and
	// AdGuardSyncSettle how long it waits after a change; zero means the defaults (adguardsync.go).
	AdGuardSyncInterval, AdGuardSyncSettle time.Duration
	// adguardRefused is the last account AdGuard Home refused (adguard.go).
	adguardRefused refusedLogin
	// adguardSync is the name sync's state (adguardsync.go).
	adguardSync adguardSyncState
	// SafeApplyWindow is how long a settings change on probation waits to be kept; zero means
	// DefaultSafeApplyWindow (safeapply.go).
	SafeApplyWindow time.Duration
	// safe is the state of the change on probation.
	safe safeApply
	// GlobalPrefixSettle is how long the uplink's new global IPv6 prefix waits before it's
	// adopted; zero means DefaultGlobalPrefixSettle (globalipv6.go).
	GlobalPrefixSettle time.Duration
	// globalFollow is the prefix waiting to be adopted.
	globalFollow globalFollow
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Applied reports what happened when a saved change was applied.
type Applied struct {
	// TunnelDown means the tunnel isn't running, so the change takes effect when
	// drawbridge-tunnel.service starts.
	TunnelDown bool
	// Err is set when applying failed. The change is saved, and the daemon retries
	// every 30 seconds.
	Err error
	// Pending is set when the change is on probation: it's applied, and undone unless it's kept
	// in time (safeapply.go).
	Pending *PendingChange
}

// Warning returns a message for people, or "" when the change applied cleanly.
func (a Applied) Warning() string {
	switch {
	case a.Err != nil:
		return fmt.Sprintf("the change is saved, but applying it failed (the daemon retries every 30 seconds): %v", a.Err)
	case a.TunnelDown:
		return "the change is saved; the tunnel is stopped, so it applies when drawbridge-tunnel.service starts"
	}
	return ""
}

func (s *Service) apply(ctx context.Context, what string) Applied {
	res, err := s.Rec.Sync(ctx)
	if len(res.Changes) > 0 {
		s.Log.Info("applied "+what, "changes", res.Changes)
	}
	if err != nil {
		s.Log.Error("applying "+what+" failed", "err", err)
	}
	return Applied{TunnelDown: res.TunnelDown, Err: err}
}

// Settings returns the server's settings.
func (s *Service) Settings(ctx context.Context) (model.Settings, error) {
	return s.Store.Settings(ctx)
}

// SettingsPatch changes some settings. Nil fields stay as they are.
type SettingsPatch struct {
	EndpointHost    *string
	EndpointPort    *uint16
	ListenPort      *uint16
	MTU             *int
	DNS             *[]netip.Addr
	DNSDefault      bool
	Keepalive       *int
	ClientIsolation *bool
	AdminAllowed    *[]netip.Prefix
	// GlobalIPv6 turns clients' public IPv6 addresses on or off. Turning it on needs the VPN
	// to have an IPv6 subnet and the uplink a global /64.
	GlobalIPv6 *bool
	// SafeApply puts a change that could cut the admin off (needsConfirmation) on probation:
	// it's undone unless it's kept in time. A change that can't isn't affected.
	SafeApply bool
}

// UpdateSettings applies a patch.
func (s *Service) UpdateSettings(ctx context.Context, p SettingsPatch) (model.Settings, Applied, error) {
	// The uplink is read before the transaction, not inside it.
	var detected []netip.Prefix
	if p.GlobalIPv6 != nil && *p.GlobalIPv6 {
		detected = s.usablePrefixes()
	}
	return s.changeSettings(ctx, Event{Kind: "server.settings_changed"}, "server settings", p.SafeApply, func(st *model.Settings) error {
		if p.EndpointHost != nil {
			st.EndpointHost = model.NormalizeHost(*p.EndpointHost)
		}
		if p.EndpointPort != nil {
			st.EndpointPort = *p.EndpointPort
		}
		if p.ListenPort != nil {
			st.ListenPort = *p.ListenPort
		}
		if p.MTU != nil {
			st.MTU = *p.MTU
		}
		if p.DNSDefault {
			srv, err := st.ServerAddrs()
			if err != nil {
				return err
			}
			st.DNS = []netip.Addr{srv.IPv4}
			if srv.IPv6.IsValid() {
				st.DNS = append(st.DNS, srv.IPv6)
			}
		} else if p.DNS != nil {
			st.DNS = model.UniqueAddrs(*p.DNS)
		}
		if p.Keepalive != nil {
			st.Keepalive = *p.Keepalive
		}
		if p.ClientIsolation != nil {
			st.ClientIsolation = *p.ClientIsolation
		}
		if p.AdminAllowed != nil {
			st.AdminAllowed = model.NormalizePrefixes(*p.AdminAllowed)
		}
		if p.GlobalIPv6 != nil {
			if *p.GlobalIPv6 && !st.GlobalIPv6 {
				if err := turnOnGlobal(st, detected); err != nil {
					return err
				}
			}
			st.GlobalIPv6 = *p.GlobalIPv6
		}
		return nil
	}, settingsChanges)
}

// RotateServerKey gives the server a new key pair. Every client's config holds the old public
// key, so every one of them stops working until it imports the new config (they show up as
// outdated, and the admin hands the new configs out). With safe, the rotation waits to be kept
// like any change that could lock the admin out (docs/PLAN.md §4.3): an admin connected through
// the VPN is cut off by it, so it's undone unless it's kept in time.
func (s *Service) RotateServerKey(ctx context.Context, safe bool) (model.Settings, Applied, error) {
	key, err := keys.NewPrivateKey()
	if err != nil {
		return model.Settings{}, Applied{}, err
	}
	return s.changeSettings(ctx, Event{Kind: "server.key_rotated"}, "the server's new key", safe,
		func(st *model.Settings) error {
			st.PrivateKey = key
			return nil
		}, settingsChanges)
}

// changeSettings is the path every settings change takes: edit the settings, save them (on
// probation when safe is set and needsConfirmation says the change could lock the admin out),
// record event with what describe says changed, and apply them to the tunnel. what names the
// change for the warning when applying fails.
func (s *Service) changeSettings(ctx context.Context, event Event, what string, safe bool,
	edit func(*model.Settings) error,
	describe func(before, after model.Settings) map[string]string) (model.Settings, Applied, error) {
	var before model.Settings
	var decide func(before, after model.Settings) *store.Probation
	if safe {
		decide = func(before, after model.Settings) *store.Probation {
			if !needsConfirmation(before, after) {
				return nil
			}
			a, now := ActorFrom(ctx), s.now()
			return &store.Probation{CreatedAt: now, Deadline: now.Add(s.safeApplyWindow()),
				Actor: a.Name, Via: a.Via, SourceIP: a.SourceIP, Changes: settingsChanges(before, after)}
		}
	}
	updated, probation, err := s.Store.UpdateSettingsWith(ctx, func(st *model.Settings) error {
		before = *st
		return edit(st)
	}, decide)
	if err != nil {
		return model.Settings{}, Applied{}, err
	}
	changes := describe(before, updated)
	if len(changes) == 0 {
		return updated, Applied{}, nil
	}
	var pending *PendingChange
	if probation != nil {
		pending = pendingFrom(*probation)
		s.setCachedPending(pending)
		changes["waiting_to_be_kept"] = s.safeApplyWindow().String()
	}
	event.Data = changes
	s.record(ctx, event)
	// AdGuard Home's clients have the global addresses among their ids.
	if before.GlobalIPv6 != updated.GlobalIPv6 || !slices.Equal(before.GlobalPrefixes, updated.GlobalPrefixes) {
		s.nudgeAdGuard()
	}
	applied := s.apply(ctx, what)
	applied.Pending = pending
	return updated, applied, nil
}

// settingsChanges describes what changed, for the event log: "old → new" for each
// setting a patch can change.
func settingsChanges(a, b model.Settings) map[string]string {
	out := map[string]string{}
	show := func(v any) string {
		if s := fmt.Sprint(v); s != "" && s != "[]" {
			return s
		}
		return "none"
	}
	diff := func(name string, x, y any) {
		if xs, ys := show(x), show(y); xs != ys {
			out[name] = xs + " → " + ys
		}
	}
	diff("endpoint_host", a.EndpointHost, b.EndpointHost)
	diff("endpoint_port", a.EndpointPort, b.EndpointPort)
	diff("listen_port", a.ListenPort, b.ListenPort)
	diff("mtu", a.MTU, b.MTU)
	diff("dns", a.DNS, b.DNS)
	diff("keepalive", a.Keepalive, b.Keepalive)
	diff("client_isolation", a.ClientIsolation, b.ClientIsolation)
	diff("admin_allowed", a.AdminAllowed, b.AdminAllowed)
	diff("global_ipv6", a.GlobalIPv6, b.GlobalIPv6)
	// Only the public keys: the private key never leaves the settings.
	diff("server_public_key", a.PublicKey(), b.PublicKey())
	return out
}

// OnlineWithin is how recent a client's last handshake must be for it to count as
// online. WireGuard rekeys every two minutes while traffic flows.
const OnlineWithin = 3 * time.Minute

// Status is the tunnel's state at a glance.
type Status struct {
	// TunnelUp means the interface exists.
	TunnelUp bool
	Clients  int
	Paused   int
	// Online counts clients with a handshake within OnlineWithin.
	Online int
	// Outdated counts clients holding a config that no longer matches the server's
	// (ClientStatus.ConfigOutdated).
	Outdated int
	// ReceiveBytes and SendBytes add up the peers' counters, counted at the server: what the
	// clients now in the tunnel have sent up and been sent. A peer's counters run from when it
	// joined the tunnel (the tunnel starting, or the client being resumed), so the sums fall when
	// a client is paused or deleted, and start over when the tunnel restarts. TrafficTotal
	// survives a pause and a restart.
	ReceiveBytes, SendBytes int64
	// AdGuardWarning is a line for the admin when the AdGuard Home name sync needs them, or ""
	// (adguardsync.go).
	AdGuardWarning string
	// Pending is the settings change waiting to be kept, if there is one (safeapply.go).
	Pending *PendingChange
}

// Status returns the tunnel's state and client counts.
func (s *Service) Status(ctx context.Context) (Status, error) {
	st, _, err := s.Snapshot(ctx)
	return st, err
}

// Snapshot returns the tunnel's state and client counts, and every client's status, from one
// read: what the web UI's stream pushes every poll.
func (s *Service) Snapshot(ctx context.Context) (Status, []ClientStatus, error) {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		return Status{}, nil, err
	}
	out := Status{AdGuardWarning: s.adguardSync.warning(), Pending: s.cachedPending()}
	if _, err := s.WG.Device(st.Interface); err == nil {
		out.TunnelUp = true
	} else if !errors.Is(err, wg.ErrNoDevice) {
		return Status{}, nil, err
	}
	clients, err := s.clients(ctx, st)
	if err != nil {
		return Status{}, nil, err
	}
	now := s.now()
	for _, c := range clients {
		out.Clients++
		if !c.Enabled {
			out.Paused++
		}
		if c.ConfigOutdated {
			out.Outdated++
		}
		if c.Peer != nil && !c.Peer.LastHandshake.IsZero() && now.Sub(c.Peer.LastHandshake) < OnlineWithin {
			out.Online++
		}
		if c.Peer != nil {
			out.ReceiveBytes += c.Peer.ReceiveBytes
			out.SendBytes += c.Peer.SendBytes
		}
	}
	return out, clients, nil
}

// ClientStatus is a client and its live peer status.
type ClientStatus struct {
	model.Client
	// Peer is nil when the client has no peer in the tunnel: it's paused, or the
	// tunnel is down.
	Peer *wg.Peer
	// Session is the client's open connection, if it has one (internal/service/conntrack.go).
	Session *store.ClientSession
	// ConfigOutdated means the config the admin last handed out for this client (downloaded or
	// shown as a QR code) no longer matches what the server would hand out now: the client
	// needs to import it again. A client whose config was never handed out isn't outdated.
	ConfigOutdated bool
	// GlobalIPv6 is the client's public IPv6 address under the current prefix, or the zero
	// address when global IPv6 is off.
	GlobalIPv6 netip.Addr
}

// configOutdated reports whether the config last handed out for c differs from the one the
// server would give it now. A client with no config handed out has nothing to be out of date,
// and one whose config can't be rendered now (the endpoint isn't set) can't be compared.
func configOutdated(st model.Settings, c model.Client) bool {
	if c.ConfigHash == "" {
		return false
	}
	now, err := clientconf.Fingerprint(st, c)
	return err == nil && now != c.ConfigHash
}

// Clients returns every client with its live status.
func (s *Service) Clients(ctx context.Context) ([]ClientStatus, error) {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	return s.clients(ctx, st)
}

func (s *Service) clients(ctx context.Context, st model.Settings) ([]ClientStatus, error) {
	clients, err := s.Store.Clients(ctx)
	if err != nil {
		return nil, err
	}
	peers := s.peers(ctx)
	sessions := s.sessions(ctx)
	out := make([]ClientStatus, len(clients))
	for i, c := range clients {
		out[i] = ClientStatus{Client: c, ConfigOutdated: configOutdated(st, c)}
		out[i].GlobalIPv6, _ = st.GlobalAddr(c)
		if p, ok := peers[c.PublicKey.String()]; ok {
			out[i].Peer = &p
		}
		if cs, ok := sessions[c.ID]; ok {
			out[i].Session = &cs
		}
	}
	return out, nil
}

// Client returns one client with its live status.
func (s *Service) Client(ctx context.Context, ref store.Ref) (ClientStatus, error) {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		return ClientStatus{}, err
	}
	c, err := s.Store.Client(ctx, ref)
	if err != nil {
		return ClientStatus{}, err
	}
	cs := ClientStatus{Client: c, ConfigOutdated: configOutdated(st, c)}
	cs.GlobalIPv6, _ = st.GlobalAddr(c)
	if p, ok := s.peers(ctx)[c.PublicKey.String()]; ok {
		cs.Peer = &p
	}
	if sess, ok := s.sessions(ctx)[c.ID]; ok {
		cs.Session = &sess
	}
	return cs, nil
}

// sessions returns every client's open session, keyed by client ID. A read failure is
// logged and treated as no sessions open, the same as peers().
func (s *Service) sessions(ctx context.Context) map[string]store.ClientSession {
	out, err := s.Store.CurrentClientSessions(ctx)
	if err != nil {
		s.Log.Warn("can't read open client sessions", "err", err)
		return nil
	}
	for id, sess := range out {
		s.sessionLive.overlay(&sess)
		out[id] = sess
	}
	return out
}

func (s *Service) peers(ctx context.Context) map[string]wg.Peer {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		return nil
	}
	dev, err := s.WG.Device(st.Interface)
	if err != nil {
		if !errors.Is(err, wg.ErrNoDevice) {
			s.Log.Warn("can't read peer status", "err", err)
		}
		return nil
	}
	out := make(map[string]wg.Peer, len(dev.Peers))
	for _, p := range dev.Peers {
		out[p.PublicKey.String()] = p
	}
	return out
}

// AddClient creates a client and adds it to the tunnel.
func (s *Service) AddClient(ctx context.Context, name string) (model.Client, Applied, error) {
	c, err := s.Store.AddClient(ctx, name)
	if err != nil {
		return model.Client{}, Applied{}, err
	}
	s.record(ctx, Event{Kind: "client.added", Client: &c, Data: map[string]string{
		"ipv4": c.IPv4.String(), "ipv6": addrString(c.IPv6),
	}})
	s.nudgeAdGuard()
	return c, s.apply(ctx, "the new client"), nil
}

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

// SetEnabled pauses (false) or resumes (true) a client.
func (s *Service) SetEnabled(ctx context.Context, ref store.Ref, enabled bool) (model.Client, Applied, error) {
	c, err := s.Store.SetEnabled(ctx, ref, enabled)
	if err != nil {
		return model.Client{}, Applied{}, err
	}
	what := "paused"
	if enabled {
		what = "resumed"
	}
	s.record(ctx, Event{Kind: "client." + what, Client: &c})
	return c, s.apply(ctx, "the "+what+" client"), nil
}

// RenameClient renames a client. Names never reach the kernel, so nothing is applied.
func (s *Service) RenameClient(ctx context.Context, ref store.Ref, name string) (model.Client, error) {
	before, err := s.Store.Client(ctx, ref)
	if err != nil {
		return model.Client{}, err
	}
	c, err := s.Store.RenameClient(ctx, store.ByID(before.ID), name)
	if err != nil {
		return model.Client{}, err
	}
	if c.Name != before.Name {
		s.record(ctx, Event{Kind: "client.renamed", Client: &c, Data: map[string]string{"from": before.Name}})
		s.nudgeAdGuard()
	}
	return c, nil
}

// DeleteClient deletes a client and removes it from the tunnel.
func (s *Service) DeleteClient(ctx context.Context, ref store.Ref) (model.Client, Applied, error) {
	c, err := s.Store.DeleteClient(ctx, ref)
	if err != nil {
		return model.Client{}, Applied{}, err
	}
	s.record(ctx, Event{Kind: "client.deleted", Client: &c})
	s.nudgeAdGuard()
	return c, s.apply(ctx, "the deleted client"), nil
}

// Config renders a client's WireGuard config. It holds the client's private key, so
// each view is recorded (docs/PLAN.md §10). It also notes that this is the config the client
// is being given, so a later change to the server's settings flags the client as outdated.
func (s *Service) Config(ctx context.Context, ref store.Ref) (model.Client, string, error) {
	st, err := s.Store.Settings(ctx)
	if err != nil {
		return model.Client{}, "", err
	}
	c, err := s.Store.Client(ctx, ref)
	if err != nil {
		return model.Client{}, "", err
	}
	conf, err := clientconf.Render(st, c)
	if err != nil {
		return model.Client{}, "", err
	}
	hash, err := clientconf.Fingerprint(st, c)
	if err != nil {
		return model.Client{}, "", err
	}
	if err := s.Store.MarkConfigDelivered(ctx, c.ID, hash); err != nil {
		return model.Client{}, "", err
	}
	s.record(ctx, Event{Kind: "client.config_viewed", Client: &c})
	return c, conf, nil
}

// RotateClientKeys gives a client a new key pair and preshared key and applies them. The old
// keys stop working at once: the client is out of the tunnel until the admin hands it the new
// config, which is flagged as outdated until they do.
func (s *Service) RotateClientKeys(ctx context.Context, ref store.Ref) (model.Client, Applied, error) {
	c, err := s.Store.RotateClientKeys(ctx, ref)
	if err != nil {
		return model.Client{}, Applied{}, err
	}
	s.record(ctx, Event{Kind: "client.keys_rotated", Client: &c, Data: map[string]string{
		"public_key": c.PublicKey.String(),
	}})
	return c, s.apply(ctx, "the client's new keys"), nil
}

// Sync runs one reconcile, logging and recording any drift it corrected. The daemon
// runs it at startup and every 30 seconds.
func (s *Service) Sync(ctx context.Context) {
	res, err := s.Rec.Sync(ctx)
	switch {
	case err != nil:
		s.Log.Error("reconcile failed", "err", err)
	case len(res.Changes) > 0:
		s.record(ctx, Event{Kind: "tunnel.drift_corrected", Category: CategorySystem,
			Data: map[string]string{"changes": strings.Join(res.Changes, "; ")}})
	}
}
