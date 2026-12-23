package ipam

import (
	"bytes"
	"net/netip"
	"testing"
)

const tag = 0xa1b2c3d4

var global = netip.MustParsePrefix("2001:db8:1234:5600::/64")

func TestGlobalPool(t *testing.T) {
	pool, err := GlobalPool(global, tag)
	if err != nil {
		t.Fatal(err)
	}
	if want := netip.MustParsePrefix("2001:db8:1234:5600:a1b2:c3d4::/96"); pool != want {
		t.Fatalf("got %s, want %s", pool, want)
	}
	if _, err := GlobalPool(global, 0); err == nil {
		t.Error("tag 0 accepted")
	}
	if _, err := GlobalPool(netip.MustParsePrefix("fd00::/64"), tag); err == nil {
		t.Error("a unique local prefix accepted")
	}
}

func TestGlobalHost(t *testing.T) {
	pool := netip.MustParsePrefix("2001:db8:1234:5600:a1b2:c3d4::/96")
	for _, tc := range []struct {
		host uint32
		want string
	}{
		{23, "2001:db8:1234:5600:a1b2:c3d4:0:23"},
		// A /16's last host has five digits, and leaves the tag intact.
		{65534, "2001:db8:1234:5600:a1b2:c3d4:6:5534"},
	} {
		got, err := GlobalHost(pool, tc.host)
		if err != nil {
			t.Fatal(err)
		}
		if want := netip.MustParseAddr(tc.want); got != want {
			t.Errorf("host %d: got %s, want %s", tc.host, got, want)
		}
	}
	if _, err := GlobalHost(global, 23); err == nil {
		t.Error("a /64 accepted as a pool")
	}
	// Nine digits don't fit the low 32 bits, and would overwrite the tag.
	if _, err := GlobalHost(pool, 100000000); err == nil {
		t.Error("a host number wider than the pool accepted")
	}
}

func TestValidateGlobal(t *testing.T) {
	for _, s := range []string{"2001:db8:1234:5600::/64", "3fff::/64"} {
		if err := ValidateGlobal(netip.MustParsePrefix(s)); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{
		"fd00::/64", "fe80::/64", "4000::/64", "2001:db8::/56", "2001:db8::1/64",
		"192.0.2.0/24", "::ffff:192.0.2.0/64",
	} {
		if err := ValidateGlobal(netip.MustParsePrefix(s)); err == nil {
			t.Errorf("%s accepted", s)
		}
	}
	if err := ValidateGlobal(netip.Prefix{}); err == nil {
		t.Error("the zero prefix accepted")
	}
}

func TestHasGlobalTag(t *testing.T) {
	for _, tc := range []struct {
		addr string
		tag  uint32
		want bool
	}{
		{"2001:db8:1234:5600:a1b2:c3d4:0:23", tag, true},
		{"2001:db8:9999:1:a1b2:c3d4:0:23", tag, true},
		{"2001:db8:1234:5600::23", tag, false},
		// No tag yet means nothing is ours, though the address's bytes are zero there.
		{"2001:db8:1234:5600::23", 0, false},
		{"192.0.2.1", 0x0000ffff, false},
	} {
		if got := HasGlobalTag(netip.MustParseAddr(tc.addr), tc.tag); got != tc.want {
			t.Errorf("HasGlobalTag(%s, %#x) = %t, want %t", tc.addr, tc.tag, got, tc.want)
		}
	}
}

func TestNewGlobalTagIsNeverZero(t *testing.T) {
	got, err := NewGlobalTag(bytes.NewReader([]byte{0, 0, 0, 0, 1, 2, 3, 4}))
	if err != nil {
		t.Fatal(err)
	}
	if got != 0x01020304 {
		t.Fatalf("got %#x, want 0x01020304", got)
	}
	if _, err := NewGlobalTag(bytes.NewReader(nil)); err == nil {
		t.Error("a failed read gave no error")
	}
	if got, err := NewGlobalTag(nil); err != nil || got == 0 {
		t.Errorf("NewGlobalTag(nil) = %#x, %v", got, err)
	}
}
