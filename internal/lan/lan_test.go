package lan

import (
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"slices"
	"testing"
	"time"
)

func prefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

func addrs(ss ...string) []netip.Addr {
	out := make([]netip.Addr, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParseAddr(s)
	}
	return out
}

func TestNormalize(t *testing.T) {
	got := Normalize(prefixes(
		"fd3a:5c1e:92b0:1::7/64", // unmasked
		"10.8.0.0/24",
		"10.0.0.0/8", // contains 10.8.0.0/24
		"192.168.4.0/22",
		"192.168.5.0/24", // inside the /22
		"10.8.0.0/24",    // duplicate
		"fe80::/10",
		"::ffff:10.0.0.0/104", // IPv4-mapped
	))
	want := prefixes("10.0.0.0/8", "192.168.4.0/22", "fd3a:5c1e:92b0:1::/64", "fe80::/10")
	if !slices.Equal(got, want) {
		t.Fatalf("Normalize = %v, want %v", got, want)
	}
	if got := Normalize(nil); len(got) != 0 {
		t.Fatalf("Normalize(nil) = %v", got)
	}
}

func TestAllowlist(t *testing.T) {
	list := Allowlist(prefixes("10.8.0.0/24", "fd3a:5c1e:92b0:1::/64"),
		prefixes("192.168.4.0/22", "2001:db8:1234:5600::/64"))
	for _, ok := range []string{
		"127.0.0.1", "::1", "169.254.1.1", "fe80::1", // the host itself and link-local
		"10.8.0.2", "fd3a:5c1e:92b0:1::2", // the VPN
		"192.168.4.20", "192.168.7.254", "2001:db8:1234:5600:aaaa::1", // the LAN
		"::ffff:192.168.4.20", // IPv4 seen on a dual-stack socket
	} {
		if !Contains(list, netip.MustParseAddr(ok)) {
			t.Errorf("%s isn't allowed", ok)
		}
	}
	for _, bad := range []string{
		"203.0.113.9", "192.168.72.1", "10.9.0.1", "172.16.0.1", // the internet, other private ranges
		"2001:db8:1234:5601::1", "fd00::1", "2a00:1450::1",
	} {
		if Contains(list, netip.MustParseAddr(bad)) {
			t.Errorf("%s is allowed", bad)
		}
	}
}

func TestSelectLAN(t *testing.T) {
	const (
		eth0   = 2
		wlan0  = 3
		docker = 4
		wg0    = 5
	)
	v4def := netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	v6def := netip.PrefixFrom(netip.IPv6Unspecified(), 0)
	routes := []route{
		{Dst: v4def, Links: []int{eth0}, Gateway: true},
		{Dst: netip.MustParsePrefix("192.168.4.0/22"), Links: []int{eth0}},
		{Dst: netip.MustParsePrefix("192.168.4.1/32"), Links: []int{eth0}}, // the router, inside the LAN
		{Dst: v6def, Links: []int{eth0}, Gateway: true},
		{Dst: netip.MustParsePrefix("2001:db8:1234:5600::/64"), Links: []int{eth0}}, // from the RA
		{Dst: netip.MustParsePrefix("fd12:3456:789a::/64"), Links: []int{eth0}},     // the router's ULA
		{Dst: netip.MustParsePrefix("fe80::/64"), Links: []int{eth0}},
		// Not the uplink: Wi-Fi on another network, a bridge, and the tunnel.
		{Dst: netip.MustParsePrefix("192.168.1.0/24"), Links: []int{wlan0}},
		{Dst: netip.MustParsePrefix("172.17.0.0/16"), Links: []int{docker}},
		{Dst: netip.MustParsePrefix("10.8.0.0/24"), Links: []int{wg0}},
		// On the uplink, but not a subnet the host has an address in.
		{Dst: netip.MustParsePrefix("198.51.100.0/24"), Links: []int{eth0}},
		// A static route through a router on the LAN.
		{Dst: netip.MustParsePrefix("10.20.0.0/16"), Links: []int{eth0}, Gateway: true},
	}
	ifAddrs := map[int][]netip.Addr{
		eth0:   addrs("192.168.4.10", "2001:db8:1234:5600::10", "fd12:3456:789a::10", "fe80::10"),
		wlan0:  addrs("192.168.1.10"),
		docker: addrs("172.17.0.1"),
		wg0:    addrs("10.8.0.1"),
	}
	got := selectLAN(routes, ifAddrs)
	want := prefixes("192.168.4.0/22", "2001:db8:1234:5600::/64", "fd12:3456:789a::/64")
	if !slices.Equal(got, want) {
		t.Fatalf("selectLAN = %v, want %v", got, want)
	}

	stable := map[int][]netip.Addr{
		eth0:  addrs("192.168.4.10", "2001:db8:1234:5600::10", "fe80::10"),
		wlan0: addrs("192.168.1.10"),
		wg0:   addrs("10.8.0.1"),
	}
	if got, want := selectHostAddrs(got, stable), addrs("192.168.4.10", "2001:db8:1234:5600::10"); !slices.Equal(got, want) {
		t.Fatalf("selectHostAddrs = %v, want %v", got, want)
	}

	// Both Ethernet and Wi-Fi as uplinks (a multipath default route): both LANs.
	routes[0] = route{Dst: v4def, Links: []int{eth0, wlan0}, Gateway: true}
	got = selectLAN(routes, ifAddrs)
	if !slices.Contains(got, netip.MustParsePrefix("192.168.1.0/24")) {
		t.Fatalf("selectLAN with two uplinks = %v, want Wi-Fi's subnet too", got)
	}

	// No default route (offline): no LAN, so only loopback, link-local, and the VPN.
	if got := selectLAN(routes[1:3], ifAddrs); len(got) != 0 {
		t.Fatalf("selectLAN without a default route = %v, want none", got)
	}
}

func TestDetect(t *testing.T) {
	ps, err := Detect()
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if runtime.GOOS != "linux" && len(ps) != 0 {
		t.Fatalf("Detect off Linux = %v, want none", ps)
	}
	host, err := HostAddrs()
	if err != nil {
		t.Fatalf("HostAddrs: %v", err)
	}
	for _, a := range host {
		if !Contains(ps, a) {
			t.Errorf("host address %s isn't in the LAN %v", a, ps)
		}
	}
	t.Logf("this machine's LAN: %v; its addresses there: %v", ps, host)
}

func TestCache(t *testing.T) {
	calls := 0
	var errs []error
	fail := false
	c := &Cache{
		TTL: time.Hour,
		Detect: func() ([]netip.Prefix, error) {
			calls++
			if fail {
				return nil, errors.New("netlink is down")
			}
			return prefixes(fmt.Sprintf("192.168.%d.0/24", calls)), nil
		},
		OnError: func(err error) { errs = append(errs, err) },
	}
	first := c.Prefixes()
	if again := c.Prefixes(); !slices.Equal(first, again) || calls != 1 {
		t.Fatalf("second call within the TTL looked up again (%d calls)", calls)
	}
	c.TTL = 0
	fail = true
	if kept := c.Prefixes(); !slices.Equal(kept, first) || len(errs) != 1 {
		t.Fatalf("after a failed lookup: %v (errors %v), want the previous answer", kept, errs)
	}
	fail = false
	if next := c.Prefixes(); slices.Equal(next, first) {
		t.Fatal("an expired cache wasn't refreshed")
	}
}

func TestSnapshot(t *testing.T) {
	const (
		eth0  = 2
		wlan0 = 3
		wg0   = 5
	)
	names := map[int]string{eth0: "eth0", wlan0: "wlan0", wg0: "wg0"}
	v4def := netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	v6def := netip.PrefixFrom(netip.IPv6Unspecified(), 0)
	routes := []route{
		{Dst: v4def, Links: []int{eth0, wlan0}, Gateway: true}, // a multipath default route
		{Dst: netip.MustParsePrefix("192.168.4.0/22"), Links: []int{eth0}},
		{Dst: v6def, Links: []int{eth0}, Gateway: true},
		{Dst: netip.MustParsePrefix("2001:db8:1234:5600::/64"), Links: []int{eth0}},
		{Dst: netip.MustParsePrefix("10.8.0.0/24"), Links: []int{wg0}},
		{Dst: v4def, Links: []int{99}, Gateway: true}, // an interface that has gone away
	}
	ifAddrs := map[int][]addrInfo{
		eth0: {
			{Addr: netip.MustParseAddr("192.168.4.10")},
			{Addr: netip.MustParseAddr("2001:db8:1234:5600::10")},
			{Addr: netip.MustParseAddr("2001:db8:1234:5600::aaaa"), Temporary: true},
			{Addr: netip.MustParseAddr("2001:db8:1234:5600::bbbb"), Deprecated: true},
		},
		wg0: {{Addr: netip.MustParseAddr("10.8.0.1")}},
		99:  {{Addr: netip.MustParseAddr("192.0.2.1")}},
	}
	got := snapshot(routes, ifAddrs, names)

	if want := []string{"eth0", "wlan0"}; !slices.Equal(got.Uplinks4, want) {
		t.Errorf("Uplinks4 = %v, want %v", got.Uplinks4, want)
	}
	if want := []string{"eth0"}; !slices.Equal(got.Uplinks6, want) {
		t.Errorf("Uplinks6 = %v, want %v", got.Uplinks6, want)
	}
	if want := prefixes("192.168.4.0/22", "2001:db8:1234:5600::/64"); !slices.Equal(got.LAN, want) {
		t.Errorf("LAN = %v, want %v", got.LAN, want)
	}
	want := []HostAddr{
		{Interface: "eth0", Addr: netip.MustParseAddr("192.168.4.10")},
		{Interface: "eth0", Addr: netip.MustParseAddr("2001:db8:1234:5600::10")},
		{Interface: "eth0", Addr: netip.MustParseAddr("2001:db8:1234:5600::aaaa"), Temporary: true},
		{Interface: "eth0", Addr: netip.MustParseAddr("2001:db8:1234:5600::bbbb"), Deprecated: true},
		{Interface: "wg0", Addr: netip.MustParseAddr("10.8.0.1")},
	}
	if !slices.Equal(got.Addrs, want) {
		t.Errorf("Addrs = %v, want %v", got.Addrs, want)
	}

	if want := []GlobalPrefix{{Interface: "eth0", Prefix: netip.MustParsePrefix("2001:db8:1234:5600::/64")}}; !slices.Equal(got.Global, want) {
		t.Errorf("Global = %v, want %v", got.Global, want)
	}

	if empty := snapshot(nil, nil, nil); len(empty.Uplinks4)+len(empty.Uplinks6)+len(empty.LAN)+len(empty.Addrs)+len(empty.Global) != 0 {
		t.Errorf("an empty host has a snapshot: %+v", empty)
	}
}

func TestStableAddrsDropTemporaryAndDeprecated(t *testing.T) {
	in := map[int][]addrInfo{2: {
		{Addr: netip.MustParseAddr("2001:db8::10")},
		{Addr: netip.MustParseAddr("2001:db8::aaaa"), Temporary: true},
		{Addr: netip.MustParseAddr("2001:db8::bbbb"), Deprecated: true},
	}}
	if got, want := stableAddrs(in)[2], addrs("2001:db8::10"); !slices.Equal(got, want) {
		t.Errorf("stableAddrs = %v, want %v", got, want)
	}
	if got := plainAddrs(in)[2]; len(got) != 3 {
		t.Errorf("plainAddrs = %v, want all three", got)
	}
}

func TestSelectGlobal(t *testing.T) {
	const (
		eth0  = 2
		wlan0 = 3
	)
	names := map[int]string{eth0: "eth0", wlan0: "wlan0"}
	v4def := netip.PrefixFrom(netip.IPv4Unspecified(), 0)
	v6def := netip.PrefixFrom(netip.IPv6Unspecified(), 0)
	lan64 := netip.MustParsePrefix("2001:db8:1234:5600::/64")
	ula := netip.MustParsePrefix("fd12:3456:789a::/64")
	def := route{Dst: v6def, Links: []int{eth0}, Gateway: true}
	onLink := func(p netip.Prefix, link int) route { return route{Dst: p, Links: []int{link}} }
	host := func(s string) addrInfo { return addrInfo{Addr: netip.MustParseAddr(s)} }
	slaac := host("2001:db8:1234:5600::10")

	want := []GlobalPrefix{{Interface: "eth0", Prefix: lan64}}
	for _, tc := range []struct {
		name   string
		routes []route
		addrs  map[int][]addrInfo
		names  map[int]string
		want   []GlobalPrefix
	}{
		{"a SLAAC /64 on the uplink",
			[]route{def, onLink(lan64, eth0)},
			map[int][]addrInfo{eth0: {slaac, host("fe80::10")}}, names, want},
		{"a ULA /64 beside it",
			[]route{def, onLink(lan64, eth0), onLink(ula, eth0)},
			map[int][]addrInfo{eth0: {slaac, host("fd12:3456:789a::10")}}, names, want},
		{"only a temporary address",
			[]route{def, onLink(lan64, eth0)},
			map[int][]addrInfo{eth0: {{Addr: slaac.Addr, Temporary: true}}}, names, nil},
		{"only a deprecated address",
			[]route{def, onLink(lan64, eth0)},
			map[int][]addrInfo{eth0: {{Addr: slaac.Addr, Deprecated: true}}}, names, nil},
		{"no address of the host's in the /64",
			[]route{def, onLink(lan64, eth0)},
			map[int][]addrInfo{eth0: {host("fe80::10")}}, names, nil},
		{"a /64 on an interface without the default route",
			[]route{def, onLink(lan64, wlan0)},
			map[int][]addrInfo{wlan0: {slaac}}, names, nil},
		{"only the IPv4 default route on the interface",
			[]route{{Dst: v4def, Links: []int{eth0}, Gateway: true}, onLink(lan64, eth0)},
			map[int][]addrInfo{eth0: {slaac}}, names, nil},
		{"a /56 on-link",
			[]route{def, onLink(netip.MustParsePrefix("2001:db8:1234:5600::/56"), eth0)},
			map[int][]addrInfo{eth0: {slaac}}, names, nil},
		{"a /64 reached through a gateway",
			[]route{def, {Dst: lan64, Links: []int{eth0}, Gateway: true}},
			map[int][]addrInfo{eth0: {slaac}}, names, nil},
		{"an interface name nftables couldn't take",
			[]route{def, onLink(lan64, eth0)},
			map[int][]addrInfo{eth0: {slaac}}, map[int]string{eth0: `eth"0`}, nil},
		{"two uplinks, sorted by interface and then prefix, each once",
			[]route{
				{Dst: v6def, Links: []int{wlan0, eth0}, Gateway: true},
				onLink(netip.MustParsePrefix("2001:db8:1234:5601::/64"), wlan0),
				onLink(netip.MustParsePrefix("2001:db8:1234:5602::/64"), eth0),
				onLink(lan64, eth0),
				onLink(lan64, eth0), // the same route at another metric
			},
			map[int][]addrInfo{
				eth0:  {slaac, host("2001:db8:1234:5602::10")},
				wlan0: {host("2001:db8:1234:5601::10")},
			}, names,
			[]GlobalPrefix{
				{Interface: "eth0", Prefix: lan64},
				{Interface: "eth0", Prefix: netip.MustParsePrefix("2001:db8:1234:5602::/64")},
				{Interface: "wlan0", Prefix: netip.MustParsePrefix("2001:db8:1234:5601::/64")},
			}},
		{"the uplink with the lower metric first, whatever its name",
			[]route{
				{Dst: v6def, Links: []int{wlan0}, Gateway: true, Metric: 1024},
				{Dst: v6def, Links: []int{eth0}, Gateway: true, Metric: 200},
				{Dst: v6def, Links: []int{wlan0}, Gateway: true, Metric: 100},
				// An IPv4 default route's metric says nothing about IPv6.
				{Dst: v4def, Links: []int{eth0}, Gateway: true, Metric: 50},
				onLink(lan64, eth0),
				onLink(netip.MustParsePrefix("2001:db8:1234:5601::/64"), wlan0),
			},
			map[int][]addrInfo{eth0: {slaac}, wlan0: {host("2001:db8:1234:5601::10")}}, names,
			[]GlobalPrefix{
				{Interface: "wlan0", Prefix: netip.MustParsePrefix("2001:db8:1234:5601::/64")},
				{Interface: "eth0", Prefix: lan64},
			}},
		{"one /64 on two uplinks, the preferred one first",
			[]route{
				{Dst: v6def, Links: []int{eth0}, Gateway: true, Metric: 200},
				{Dst: v6def, Links: []int{wlan0}, Gateway: true, Metric: 100},
				onLink(lan64, eth0),
				onLink(lan64, wlan0),
			},
			map[int][]addrInfo{eth0: {slaac}, wlan0: {host("2001:db8:1234:5600::11")}}, names,
			[]GlobalPrefix{{Interface: "wlan0", Prefix: lan64}, {Interface: "eth0", Prefix: lan64}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := selectGlobal(tc.routes, tc.addrs, tc.names); !slices.Equal(got, tc.want) {
				t.Errorf("selectGlobal = %v, want %v", got, tc.want)
			}
		})
	}
}
