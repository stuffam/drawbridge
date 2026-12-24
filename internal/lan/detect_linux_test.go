package lan

import (
	"net"
	"net/netip"
	"reflect"
	"testing"

	"github.com/vishvananda/netlink"
)

// A default route's metric reaches selectGlobal, which picks the uplink by it.
func TestFromNetlinkKeepsTheMetric(t *testing.T) {
	got, ok := fromNetlink(netlink.Route{
		Family: netlink.FAMILY_V6, LinkIndex: 3, Gw: net.ParseIP("fe80::1"), Priority: 100,
	})
	want := route{Dst: netip.MustParsePrefix("::/0"), Links: []int{3}, Gateway: true, Metric: 100}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("fromNetlink = %+v, %v; want %+v", got, ok, want)
	}
}
