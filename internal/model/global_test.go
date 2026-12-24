package model

import (
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"testing"
)

var (
	prefixA = netip.MustParsePrefix("2001:db8:a::/64")
	prefixB = netip.MustParsePrefix("2001:db8:b::/64")
)

func globalSettings(t *testing.T) Settings {
	t.Helper()
	s := newSettings(t)
	s.GlobalIPv6 = true
	s.GlobalTag = 0xa1b2c3d4
	s.UseGlobalPrefix(prefixA)
	return s
}

func globalClient() Client {
	return Client{
		IPv4: netip.MustParseAddr("10.8.0.23"),
		IPv6: netip.MustParseAddr("fd3a:5c1e:92b0:1::23"),
	}
}

func TestGlobalOffHasNoCurrentPool(t *testing.T) {
	s := globalSettings(t)
	s.GlobalIPv6 = false
	if pool, ok := s.GlobalPool(); ok {
		t.Errorf("off, but the current pool is %s", pool)
	}
	want := []netip.Prefix{netip.MustParsePrefix("2001:db8:a:0:a1b2:c3d4::/96")}
	if got := s.FormerGlobalPools(); !slices.Equal(got, want) {
		t.Errorf("former pools %v, want %v", got, want)
	}
	if a, ok := s.GlobalAddr(globalClient()); ok {
		t.Errorf("off, but the client's address is %s", a)
	}
}

func TestGlobalAddressesAreCurrentFirst(t *testing.T) {
	s := globalSettings(t)
	s.UseGlobalPrefix(prefixB)
	c := globalClient()
	addrB := netip.MustParseAddr("2001:db8:b:0:a1b2:c3d4:0:23")
	addrA := netip.MustParseAddr("2001:db8:a:0:a1b2:c3d4:0:23")

	if pool, ok := s.GlobalPool(); !ok || pool != netip.MustParsePrefix("2001:db8:b:0:a1b2:c3d4::/96") {
		t.Errorf("current pool %s, %t", pool, ok)
	}
	if got, ok := s.GlobalAddr(c); !ok || got != addrB {
		t.Errorf("GlobalAddr = %s, %t, want %s", got, ok, addrB)
	}
	if got, want := s.GlobalAddrs(c), []netip.Addr{addrB, addrA}; !slices.Equal(got, want) {
		t.Errorf("GlobalAddrs = %v, want %v", got, want)
	}
	want := append(c.AllowedIPs(), netip.PrefixFrom(addrB, 128), netip.PrefixFrom(addrA, 128))
	if got := s.PeerIPs(c); !slices.Equal(got, want) {
		t.Errorf("PeerIPs = %v, want %v", got, want)
	}
}

func TestGoingBackToAFormerPrefix(t *testing.T) {
	s := globalSettings(t)
	first, ok := s.GlobalAddr(globalClient())
	if !ok {
		t.Fatal("no address under the first prefix")
	}
	s.UseGlobalPrefix(prefixB)
	before := s // shares the slice, as a copy of the settings does
	s.UseGlobalPrefix(prefixA)

	if want := []netip.Prefix{prefixA, prefixB}; !slices.Equal(s.GlobalPrefixes, want) {
		t.Errorf("prefixes %v, want %v", s.GlobalPrefixes, want)
	}
	if want := []netip.Prefix{prefixB, prefixA}; !slices.Equal(before.GlobalPrefixes, want) {
		t.Errorf("the copy's prefixes changed to %v", before.GlobalPrefixes)
	}
	if again, ok := s.GlobalAddr(globalClient()); !ok || again != first {
		t.Errorf("address %s, want %s", again, first)
	}
}

func TestFormerPrefixesAreCapped(t *testing.T) {
	var s Settings
	var used []netip.Prefix
	for i := range 12 {
		p := netip.MustParsePrefix(fmt.Sprintf("2001:db8:%x::/64", i+1))
		s.UseGlobalPrefix(p)
		used = append(used, p)
	}
	slices.Reverse(used)
	if len(s.GlobalPrefixes) != 9 || !slices.Equal(s.GlobalPrefixes, used[:9]) {
		t.Errorf("prefixes %v, want the 9 newest, newest first", s.GlobalPrefixes)
	}
}

func TestPeerIPsWithoutGlobalAreUnchanged(t *testing.T) {
	s := newSettings(t)
	c := globalClient()
	if got := s.PeerIPs(c); !reflect.DeepEqual(got, c.AllowedIPs()) {
		t.Errorf("PeerIPs = %v, want %v", got, c.AllowedIPs())
	}
}

func TestValidateGlobalSettings(t *testing.T) {
	if err := globalSettings(t).Validate(); err != nil {
		t.Fatalf("valid global settings refused: %v", err)
	}
	for _, tc := range []struct {
		name  string
		spoil func(*Settings)
	}{
		{"on with no VPN IPv6", func(s *Settings) { s.IPv6 = netip.Prefix{} }},
		{"on with no prefix", func(s *Settings) { s.GlobalPrefixes = nil }},
		{"on with tag 0", func(s *Settings) { s.GlobalTag = 0 }},
		{"a unique local prefix", func(s *Settings) {
			s.GlobalPrefixes = []netip.Prefix{netip.MustParsePrefix("fd00::/64")}
		}},
		{"a unique local former prefix while off", func(s *Settings) {
			s.GlobalIPv6 = false
			s.GlobalPrefixes = []netip.Prefix{netip.MustParsePrefix("fd00::/64")}
		}},
		{"too many prefixes", func(s *Settings) {
			s.GlobalPrefixes = slices.Repeat([]netip.Prefix{prefixA}, MaxGlobalPrefixes+1)
		}},
	} {
		s := globalSettings(t)
		tc.spoil(&s)
		if err := s.Validate(); !IsInvalid(err) {
			t.Errorf("%s: got %v, want an InvalidError", tc.name, err)
		}
	}
}

func TestKeepGlobalIdentity(t *testing.T) {
	prefix := func(i int) netip.Prefix {
		return netip.MustParsePrefix(fmt.Sprintf("2001:db8:%x::/64", i))
	}
	prefixes := func(is ...int) (out []netip.Prefix) {
		for _, i := range is {
			out = append(out, prefix(i))
		}
		return out
	}
	for name, tc := range map[string]struct {
		restored, current, want Settings
	}{
		"turned on since": {
			restored: Settings{},
			current:  Settings{GlobalIPv6: true, GlobalTag: 7, GlobalPrefixes: prefixes(1)},
			want:     Settings{GlobalTag: 7, GlobalPrefixes: prefixes(1)},
		},
		"its own tag and current prefix come first": {
			restored: Settings{GlobalIPv6: true, GlobalTag: 5, GlobalPrefixes: prefixes(1, 2)},
			current:  Settings{GlobalTag: 7, GlobalPrefixes: prefixes(3, 2, 1, 4)},
			want:     Settings{GlobalIPv6: true, GlobalTag: 5, GlobalPrefixes: prefixes(1, 3, 2, 4)},
		},
		"turned on with a new prefix since, and no room: the oldest goes": {
			restored: Settings{GlobalTag: 5, GlobalPrefixes: prefixes(1, 2, 3, 4, 5, 6, 7, 8, 9)},
			current:  Settings{GlobalIPv6: true, GlobalTag: 5, GlobalPrefixes: prefixes(10, 1, 2, 3, 4, 5, 6, 7, 8)},
			want:     Settings{GlobalTag: 5, GlobalPrefixes: prefixes(10, 1, 2, 3, 4, 5, 6, 7, 8)},
		},
		"on, and no room: its current prefix stays, and the oldest goes": {
			restored: Settings{GlobalIPv6: true, GlobalTag: 5, GlobalPrefixes: prefixes(1, 2, 3, 4, 5, 6, 7, 8, 9)},
			current:  Settings{GlobalIPv6: true, GlobalTag: 5, GlobalPrefixes: prefixes(10, 1, 2, 3, 4, 5, 6, 7, 8)},
			want:     Settings{GlobalIPv6: true, GlobalTag: 5, GlobalPrefixes: prefixes(1, 10, 2, 3, 4, 5, 6, 7, 8)},
		},
		"never turned on": {},
	} {
		got := tc.restored
		got.KeepGlobalIdentity(tc.current)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v %d %v, want %v %d %v", name, got.GlobalIPv6, got.GlobalTag, got.GlobalPrefixes,
				tc.want.GlobalIPv6, tc.want.GlobalTag, tc.want.GlobalPrefixes)
		}
	}
}
