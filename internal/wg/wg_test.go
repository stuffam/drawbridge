package wg

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"testing"
)

func TestPrefixRoundTrip(t *testing.T) {
	for _, s := range []string{"10.8.0.1/24", "10.8.0.2/32", "fd3a:5c1e:92b0:1::1/64", "::/0", "0.0.0.0/0"} {
		p := netip.MustParsePrefix(s)
		got, ok := Prefix(IPNet(p))
		if !ok || got != p {
			t.Errorf("%s: round trip gave %s (%v)", s, got, ok)
		}
	}
}

func TestPrefixUnmapsIPv4(t *testing.T) {
	// net.ParseCIDR returns 16-byte IPs for IPv4 in some paths; they must come back as
	// plain IPv4 prefixes.
	n := net.IPNet{IP: net.ParseIP("10.8.0.2"), Mask: net.CIDRMask(32, 32)}
	got, ok := Prefix(n)
	if !ok || got != netip.MustParsePrefix("10.8.0.2/32") {
		t.Fatalf("got %s, %v", got, ok)
	}
	if _, ok := Prefix(net.IPNet{}); ok {
		t.Fatal("an empty IPNet converted")
	}
}

func TestFakeProxies(t *testing.T) {
	f := NewFake()
	p := Proxy{Interface: "eth0", Addr: netip.MustParseAddr("2001:db8::1:2")}
	for range 2 {
		if err := f.AddProxy(p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := f.Proxies()
	if err != nil || !slices.Equal(got, []Proxy{p}) {
		t.Fatalf("Proxies = %v, %v; want one %v", got, err, p)
	}
	for range 2 {
		if err := f.DelProxy(p); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := f.Proxies(); err != nil || len(got) != 0 {
		t.Fatalf("Proxies after deleting = %v, %v; want none", got, err)
	}

	f.Err = errors.New("boom")
	if err := f.AddProxy(p); err == nil {
		t.Fatal("AddProxy ignored the injected error")
	}
	if got, _ := f.Proxies(); len(got) != 0 {
		t.Fatalf("a failed AddProxy left %v", got)
	}
}
