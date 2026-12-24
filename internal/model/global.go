package model

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/stuffam/drawbridge/internal/ipam"
)

// Global IPv6 (docs/superpowers/specs/2026-12-23-global-ipv6-design.md). A client's global
// addresses are computed from the settings and its IPv4 host number, never stored.

// MaxGlobalPrefixes is how many prefixes are kept: the current one and 8 former ones.
const MaxGlobalPrefixes = 9

// UseGlobalPrefix makes p the current prefix, moving it from among the former ones if it's
// there, and drops the oldest beyond MaxGlobalPrefixes. It builds a new slice, so other
// copies of the settings keep theirs.
func (s *Settings) UseGlobalPrefix(p netip.Prefix) {
	prefixes := []netip.Prefix{p}
	for _, former := range s.GlobalPrefixes {
		if former != p && len(prefixes) < MaxGlobalPrefixes {
			prefixes = append(prefixes, former)
		}
	}
	s.GlobalPrefixes = prefixes
}

// KeepGlobalIdentity carries over from current what undoing a change mustn't lose, into the
// settings to restore: the tag, if these have none, and the prefixes they don't know. A client
// may have been handed a config with an address made from them. When global IPv6 is on in the
// restored settings, their current prefix stays the current one. The rest are ordered with
// current's first, so the oldest are what's dropped beyond MaxGlobalPrefixes, never the newest.
// Whether global IPv6 is on stays as restored.
func (s *Settings) KeepGlobalIdentity(current Settings) {
	if s.GlobalTag == 0 {
		s.GlobalTag = current.GlobalTag
	}
	all := slices.Concat(current.GlobalPrefixes, s.GlobalPrefixes)
	if s.GlobalIPv6 && len(s.GlobalPrefixes) > 0 {
		all = slices.Insert(all, 0, s.GlobalPrefixes[0])
	}
	var prefixes []netip.Prefix
	for _, p := range all {
		if len(prefixes) < MaxGlobalPrefixes && !slices.Contains(prefixes, p) {
			prefixes = append(prefixes, p)
		}
	}
	s.GlobalPrefixes = prefixes
}

// globalPools returns the pool of every prefix, the most recent first. A prefix that has no
// pool, because it isn't valid or there's no tag yet, is left out; Validate refuses the
// former.
func (s Settings) globalPools() []netip.Prefix {
	var pools []netip.Prefix
	for _, p := range s.GlobalPrefixes {
		if pool, err := ipam.GlobalPool(p, s.GlobalTag); err == nil {
			pools = append(pools, pool)
		}
	}
	return pools
}

// GlobalPool returns the current pool, and false when global IPv6 is off.
func (s Settings) GlobalPool() (netip.Prefix, bool) {
	if !s.GlobalIPv6 || len(s.GlobalPrefixes) == 0 {
		return netip.Prefix{}, false
	}
	pool, err := ipam.GlobalPool(s.GlobalPrefixes[0], s.GlobalTag)
	return pool, err == nil
}

// FormerGlobalPools returns the pools other than the current one. When global IPv6 is off
// that is all of them, so clients whose configs have those addresses keep IPv6.
func (s Settings) FormerGlobalPools() []netip.Prefix {
	pools := s.globalPools()
	if current, ok := s.GlobalPool(); ok {
		return slices.DeleteFunc(pools, func(p netip.Prefix) bool { return p == current })
	}
	return pools
}

// GlobalAddr returns the client's address in the current pool, and false when global IPv6
// is off.
func (s Settings) GlobalAddr(c Client) (netip.Addr, bool) {
	pool, ok := s.GlobalPool()
	if !ok {
		return netip.Addr{}, false
	}
	return s.addrIn(pool, c)
}

// GlobalAddrs returns the client's address in every pool, the current one first.
func (s Settings) GlobalAddrs(c Client) []netip.Addr {
	// The current pool, when there is one, is the first prefix's, so it leads.
	var addrs []netip.Addr
	for _, pool := range s.globalPools() {
		if a, ok := s.addrIn(pool, c); ok {
			addrs = append(addrs, a)
		}
	}
	return addrs
}

func (s Settings) addrIn(pool netip.Prefix, c Client) (netip.Addr, bool) {
	n, ok := ipam.HostNumberV4(s.IPv4, c.IPv4)
	if !ok {
		return netip.Addr{}, false
	}
	a, err := ipam.GlobalHost(pool, n)
	return a, err == nil
}

// PeerIPs returns the server-side AllowedIPs for the client: its VPN addresses and its
// global ones.
func (s Settings) PeerIPs(c Client) []netip.Prefix {
	ips := c.AllowedIPs()
	for _, a := range s.GlobalAddrs(c) {
		ips = append(ips, netip.PrefixFrom(a, 128))
	}
	return ips
}

// validateGlobal checks the global IPv6 settings. The prefixes are checked even when it's
// off, because former ones stay in use.
func (s Settings) validateGlobal() []error {
	var errs []error
	if len(s.GlobalPrefixes) > MaxGlobalPrefixes {
		errs = append(errs, fmt.Errorf("at most %d global prefixes", MaxGlobalPrefixes))
	}
	for _, p := range s.GlobalPrefixes {
		if err := ipam.ValidateGlobal(p); err != nil {
			errs = append(errs, err)
		}
	}
	if !s.GlobalIPv6 {
		return errs
	}
	if !s.IPv6.IsValid() {
		errs = append(errs, errors.New("global IPv6 needs the VPN to have an IPv6 subnet"))
	}
	if len(s.GlobalPrefixes) == 0 {
		errs = append(errs, errors.New("global IPv6 needs a global /64 prefix on the uplink"))
	}
	if s.GlobalTag == 0 {
		errs = append(errs, errors.New("global IPv6 has no address tag"))
	}
	return errs
}
