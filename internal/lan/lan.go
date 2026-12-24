// Package lan finds the home network's subnets and builds the admin UI's allowlist
// (docs/PLAN.md §6.5): loopback, link-local, the VPN subnets, and the LAN, which is the
// on-link subnets of the interfaces that carry the default routes. The allowlist doesn't
// just trust "private ranges", because LAN devices often reach the host over the LAN's
// global IPv6 prefix.
package lan

import (
	"cmp"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stuffam/drawbridge/internal/ipam"
	"github.com/stuffam/drawbridge/internal/model"
)

// Always-allowed sources: the host itself, and link-local neighbors, which can only be on
// a directly attached network.
var alwaysAllowed = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fe80::/10"),
}

// Allowlist returns the sources that may reach the admin UI: always-allowed ones, the
// VPN subnets, and the LAN's. The result is normalized: masked, sorted, with no prefix
// inside another, which nftables interval sets need.
func Allowlist(vpn, lan []netip.Prefix) []netip.Prefix {
	all := slices.Concat(alwaysAllowed, vpn, lan)
	return Normalize(all)
}

// Normalize masks the prefixes, drops invalid ones and IPv4-mapped IPv6 ones, and
// removes any prefix that another contains. The result is sorted, IPv4 first.
func Normalize(prefixes []netip.Prefix) []netip.Prefix {
	var ps []netip.Prefix
	for _, p := range prefixes {
		if !p.IsValid() || (p.Addr().Is4In6()) {
			continue
		}
		ps = append(ps, p.Masked())
	}
	// Shortest first within an address, so a containing prefix sorts before the ones
	// it contains.
	slices.SortFunc(ps, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	var out []netip.Prefix
	for _, p := range ps {
		if n := len(out); n > 0 && out[n-1].Contains(p.Addr()) && out[n-1].Bits() <= p.Bits() {
			continue
		}
		out = append(out, p)
	}
	return out
}

// Contains reports whether addr is in one of the prefixes.
func Contains(prefixes []netip.Prefix, addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// route is the part of a routing table entry that matters here.
type route struct {
	// Dst is the destination; a zero prefix length means a default route.
	Dst netip.Prefix
	// Links are the interfaces the route leaves by (several for a multipath route).
	Links []int
	// Gateway is set when the next hop is a router rather than the destination itself.
	Gateway bool
	// Metric is the route's priority: of two routes to one destination, the kernel uses the
	// one with the lower metric.
	Metric int
}

// selectLAN picks the LAN's subnets: routes without a gateway (on-link) that leave by
// an interface with a default route, and that contain one of that interface's own
// addresses. IPv6 link-local routes are left out; link-local is always allowed.
func selectLAN(routes []route, addrs map[int][]netip.Addr) []netip.Prefix {
	uplinks := map[int]bool{}
	for _, r := range routes {
		if r.Dst.Bits() == 0 {
			for _, l := range r.Links {
				uplinks[l] = true
			}
		}
	}
	var out []netip.Prefix
	for _, r := range routes {
		if r.Gateway || r.Dst.Bits() == 0 || r.Dst.Addr().IsLinkLocalUnicast() || r.Dst.Addr().IsMulticast() {
			continue
		}
		for _, l := range r.Links {
			if !uplinks[l] {
				continue
			}
			if slices.ContainsFunc(addrs[l], r.Dst.Contains) {
				out = append(out, r.Dst)
				break
			}
		}
	}
	return Normalize(out)
}

// addrInfo is one interface address and the kernel's flags on it.
type addrInfo struct {
	Addr       netip.Addr
	Temporary  bool
	Deprecated bool
}

// plainAddrs and stableAddrs flatten the read addresses. The stable ones leave out IPv6
// temporary (privacy) and deprecated addresses.
func plainAddrs(in map[int][]addrInfo) map[int][]netip.Addr {
	return flattenAddrs(in, func(addrInfo) bool { return true })
}

func stableAddrs(in map[int][]addrInfo) map[int][]netip.Addr {
	return flattenAddrs(in, func(a addrInfo) bool { return !a.Temporary && !a.Deprecated })
}

func flattenAddrs(in map[int][]addrInfo, keep func(addrInfo) bool) map[int][]netip.Addr {
	out := map[int][]netip.Addr{}
	for link, as := range in {
		for _, a := range as {
			if keep(a) {
				out[link] = append(out[link], a.Addr)
			}
		}
	}
	return out
}

// GlobalPrefix is a public IPv6 /64 on one of the uplinks, which clients' global addresses
// can be taken from.
type GlobalPrefix struct {
	Interface string
	Prefix    netip.Prefix
}

// selectGlobal picks the /64s to take global addresses from: on-link and public
// (2000::/3), on an interface that has the IPv6 default route, and holding an address of
// this machine's there that is neither temporary nor deprecated. An interface whose name
// couldn't be rendered into the firewall's ruleset is left out. The interface that the host's
// own IPv6 traffic leaves by, whose default route has the lowest metric, comes first, because
// callers take the first match and clients' traffic leaves the same way. Interfaces with the
// same metric are sorted by name, and each one's prefixes by address.
func selectGlobal(routes []route, addrs map[int][]addrInfo, names map[int]string) []GlobalPrefix {
	// Each uplink's lowest default-route metric, by link and by the name it's sorted under.
	uplinks := map[int]int{}
	metrics := map[string]int{}
	for _, r := range routes {
		if r.Dst.Bits() != 0 || !r.Dst.Addr().Is6() {
			continue
		}
		for _, l := range r.Links {
			if m, ok := uplinks[l]; !ok || r.Metric < m {
				uplinks[l], metrics[names[l]] = r.Metric, r.Metric
			}
		}
	}
	stable := stableAddrs(addrs)
	var out []GlobalPrefix
	for _, r := range routes {
		if r.Gateway || ipam.ValidateGlobal(r.Dst) != nil {
			continue
		}
		for _, l := range r.Links {
			name := names[l]
			if _, ok := uplinks[l]; ok && model.ValidInterfaceName(name) && slices.ContainsFunc(stable[l], r.Dst.Contains) {
				out = append(out, GlobalPrefix{Interface: name, Prefix: r.Dst})
			}
		}
	}
	slices.SortFunc(out, func(a, b GlobalPrefix) int {
		if c := cmp.Compare(metrics[a.Interface], metrics[b.Interface]); c != 0 {
			return c
		}
		if c := strings.Compare(a.Interface, b.Interface); c != 0 {
			return c
		}
		return a.Prefix.Addr().Compare(b.Prefix.Addr())
	})
	return slices.Compact(out)
}

// HostAddr is one of this machine's addresses.
type HostAddr struct {
	Interface string
	Addr      netip.Addr
	// Temporary marks an IPv6 privacy address, which changes about daily; Deprecated one
	// that's being phased out.
	Temporary, Deprecated bool
}

// Snapshot is the host's network as the diagnostics see it.
type Snapshot struct {
	// Uplinks4 and Uplinks6 are the names of the interfaces the IPv4 and IPv6 default
	// routes leave by, sorted.
	Uplinks4, Uplinks6 []string
	// LAN is what Detect returns.
	LAN   []netip.Prefix
	Addrs []HostAddr
	// Global is what DetectGlobal returns.
	Global []GlobalPrefix
}

// snapshot builds a Snapshot. names maps an interface's index to its name; a link
// without one is left out.
func snapshot(routes []route, addrs map[int][]addrInfo, names map[int]string) Snapshot {
	snap := Snapshot{LAN: selectLAN(routes, plainAddrs(addrs)), Global: selectGlobal(routes, addrs, names)}
	uplinks4, uplinks6 := map[string]bool{}, map[string]bool{}
	for _, r := range routes {
		if r.Dst.Bits() != 0 {
			continue
		}
		set := uplinks6
		if r.Dst.Addr().Is4() {
			set = uplinks4
		}
		for _, l := range r.Links {
			if name, ok := names[l]; ok {
				set[name] = true
			}
		}
	}
	snap.Uplinks4, snap.Uplinks6 = sortedKeys(uplinks4), sortedKeys(uplinks6)
	for link, as := range addrs {
		name, ok := names[link]
		if !ok {
			continue
		}
		for _, a := range as {
			snap.Addrs = append(snap.Addrs, HostAddr{Interface: name, Addr: a.Addr, Temporary: a.Temporary, Deprecated: a.Deprecated})
		}
	}
	slices.SortFunc(snap.Addrs, func(a, b HostAddr) int {
		if c := strings.Compare(a.Interface, b.Interface); c != 0 {
			return c
		}
		return a.Addr.Compare(b.Addr)
	})
	return snap
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// selectHostAddrs returns the addresses inside the LAN's subnets, sorted.
func selectHostAddrs(lan []netip.Prefix, addrs map[int][]netip.Addr) []netip.Addr {
	var out []netip.Addr
	for _, as := range addrs {
		for _, a := range as {
			if Contains(lan, a) && !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	slices.SortFunc(out, netip.Addr.Compare)
	return out
}

// Cache remembers the LAN's subnets for a while, so every request and every reconcile
// doesn't read the routing table. Detect is the lookup; nil means Detect.
type Cache struct {
	TTL    time.Duration
	Detect func() ([]netip.Prefix, error)
	// OnError is told when a lookup fails; the previous answer is kept.
	OnError func(error)

	mu      sync.Mutex
	at      time.Time
	cached  []netip.Prefix
	fetched bool
}

// Prefixes returns the LAN's subnets.
func (c *Cache) Prefixes() []netip.Prefix {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fetched && time.Since(c.at) < c.TTL {
		return c.cached
	}
	detect := c.Detect
	if detect == nil {
		detect = Detect
	}
	ps, err := detect()
	if err != nil {
		if c.OnError != nil {
			c.OnError(err)
		}
		return c.cached
	}
	c.cached, c.at, c.fetched = ps, time.Now(), true
	return ps
}
