package ipam

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net/netip"
)

// globalUnicast is the range public IPv6 addresses are assigned from (RFC 4291).
var globalUnicast = netip.MustParsePrefix("2000::/3")

// poolBits is the length of a global pool: the uplink's /64 and the installation's tag,
// which leaves 32 bits for a client's host number.
const poolBits = 96

// NewGlobalTag returns an installation's random tag, which marks its clients' global
// addresses apart from the LAN's. It's never 0, which means there is no tag yet.
func NewGlobalTag(random io.Reader) (uint32, error) {
	if random == nil {
		random = rand.Reader
	}
	var b [4]byte
	for {
		if _, err := io.ReadFull(random, b[:]); err != nil {
			return 0, fmt.Errorf("generating the global address tag: %w", err)
		}
		if tag := binary.BigEndian.Uint32(b[:]); tag != 0 {
			return tag, nil
		}
	}
}

// ValidateGlobal checks a prefix to take clients' global addresses from: a public
// (2000::/3) /64 in canonical form.
func ValidateGlobal(p netip.Prefix) error {
	switch {
	case !p.IsValid() || !p.Addr().Is6() || p.Addr().Is4In6():
		return fmt.Errorf("%s isn't an IPv6 prefix", p)
	case p != p.Masked():
		return fmt.Errorf("%s has host bits set; did you mean %s?", p, p.Masked())
	case !globalUnicast.Contains(p.Addr()):
		return fmt.Errorf("%s isn't a global (2000::/3) prefix", p)
	case p.Bits() != 64:
		return fmt.Errorf("%s: the global prefix must be a /64", p)
	}
	return nil
}

// GlobalPool returns the /96 inside the /64 p that holds every client's global address:
// p followed by the installation's tag.
func GlobalPool(p netip.Prefix, tag uint32) (netip.Prefix, error) {
	if err := ValidateGlobal(p); err != nil {
		return netip.Prefix{}, err
	}
	if tag == 0 {
		return netip.Prefix{}, fmt.Errorf("there is no global address tag")
	}
	b := p.Addr().As16()
	binary.BigEndian.PutUint32(b[8:12], tag)
	return netip.PrefixFrom(netip.AddrFrom16(b), poolBits), nil
}

// GlobalHost returns host number n's address in a pool, written with the same digits as in
// MirrorV6.
func GlobalHost(pool netip.Prefix, n uint32) (netip.Addr, error) {
	if !pool.Addr().Is6() || pool.Bits() != poolBits {
		return netip.Addr{}, fmt.Errorf("%s isn't a /96 pool", pool)
	}
	id, err := digitsID(n)
	if err != nil {
		return netip.Addr{}, err
	}
	if id > 0xffffffff {
		return netip.Addr{}, fmt.Errorf("host %d doesn't fit in %s", n, pool)
	}
	b := pool.Masked().Addr().As16()
	binary.BigEndian.PutUint32(b[12:], uint32(id))
	return netip.AddrFrom16(b), nil
}

// HasGlobalTag reports whether a is a global address of this installation's, under any
// prefix. Nothing is while the tag is 0.
func HasGlobalTag(a netip.Addr, tag uint32) bool {
	if tag == 0 || !a.Is6() || a.Is4In6() {
		return false
	}
	b := a.As16()
	return binary.BigEndian.Uint32(b[8:12]) == tag
}
