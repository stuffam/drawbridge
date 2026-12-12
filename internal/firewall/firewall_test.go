package firewall

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stuffam/drawbridge/internal/lan"
)

var rules = Rules{
	Interface:       "wg0",
	IPv4:            netip.MustParsePrefix("10.8.0.0/24"),
	IPv6:            netip.MustParsePrefix("fd3a:5c1e:92b0:1::/64"),
	ClientIsolation: true,
	AdminPort:       51821,
	AdminAllowed: lan.Allowlist(
		[]netip.Prefix{netip.MustParsePrefix("10.8.0.0/24"), netip.MustParsePrefix("fd3a:5c1e:92b0:1::/64")},
		[]netip.Prefix{netip.MustParsePrefix("192.168.4.0/22"), netip.MustParsePrefix("2001:db8:1234:5600::/64")},
	),
}

func TestRenderGolden(t *testing.T) {
	rs := Render(rules)
	golden := filepath.Join("testdata", "ruleset.nft")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(golden, []byte(rs.Text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if rs.Text != string(want) {
		t.Fatalf("ruleset differs from %s (UPDATE_GOLDEN=1 rewrites it):\n%s", golden, rs.Text)
	}
	if !strings.Contains(rs.Text, `comment "drawbridge rev `+rs.Revision+`"`) {
		t.Fatal("the table comment doesn't carry the revision")
	}
}

func TestRenderVariants(t *testing.T) {
	open := rules
	open.ClientIsolation = false
	if strings.Contains(Render(open).Text, `oifname "wg0" drop`) {
		t.Error("isolation off still renders the isolation rule")
	}

	v4only := rules
	v4only.IPv6 = netip.Prefix{}
	if strings.Contains(Render(v4only).Text, "ip6 saddr fd") {
		t.Error("IPv6 off still renders NAT66")
	}

	noAdmin := rules
	noAdmin.AdminPort = 0
	if text := Render(noAdmin).Text; strings.Contains(text, "admin_allowed") || strings.Contains(text, "chain input") {
		t.Error("no admin port still renders the admin chain")
	}

	// A LAN change changes the revision, so the drift check applies it.
	moved := rules
	moved.AdminAllowed = lan.Allowlist(nil, []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")})
	if Render(moved).Revision == Render(rules).Revision {
		t.Error("a different admin allowlist has the same revision")
	}

	empty := rules
	empty.AdminAllowed = nil
	if text := Render(empty).Text; strings.Contains(text, "elements") || !strings.Contains(text, "set admin_allowed6 {") {
		t.Errorf("an empty allowlist should render empty sets:\n%s", text)
	}

	if Render(rules).Revision == Render(open).Revision {
		t.Error("different rulesets have the same revision")
	}
	first, second := Render(rules), Render(rules)
	if first.Revision != second.Revision {
		t.Error("rendering isn't deterministic")
	}
}

type call struct {
	stdin string
	args  []string
}

func recorder(out []byte, err error) (*Applier, *[]call) {
	var calls []call
	return &Applier{Run: func(_ context.Context, stdin string, args ...string) ([]byte, error) {
		calls = append(calls, call{stdin, args})
		return out, err
	}}, &calls
}

func TestApplyReplacesTableAtomically(t *testing.T) {
	a, calls := recorder(nil, nil)
	rs := Render(rules)
	if err := a.Apply(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
	c := (*calls)[0]
	if strings.Join(c.args, " ") != "-f -" {
		t.Fatalf("args %v", c.args)
	}
	if !strings.HasPrefix(c.stdin, "table inet drawbridge\ndelete table inet drawbridge\n") {
		t.Fatalf("the transaction doesn't replace the table:\n%s", c.stdin)
	}
	if !strings.HasSuffix(c.stdin, rs.Text) {
		t.Fatal("the transaction doesn't end with the ruleset")
	}
}

func TestApplySavesACopy(t *testing.T) {
	a, _ := recorder(nil, nil)
	a.SavePath = filepath.Join(t.TempDir(), "nftables.conf")
	rs := Render(rules)
	if err := a.Apply(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(a.SavePath)
	if err != nil || string(saved) != rs.Text {
		t.Fatalf("saved copy %q, %v", saved, err)
	}
	if info, _ := os.Stat(a.SavePath); info.Mode().Perm() != 0o600 {
		t.Fatalf("saved copy mode %o, want 0600", info.Mode().Perm())
	}
}

func TestApplyReportsNftOutput(t *testing.T) {
	a, _ := recorder([]byte("Error: syntax error"), errors.New("exit status 1"))
	err := a.Apply(context.Background(), Render(rules))
	if err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("err %v, want nft's message", err)
	}
}

type nftFixture struct {
	comment    string
	admin4     []json.RawMessage
	admin6     []json.RawMessage
	omitSets   bool
	omitInput  bool
	noIsolate  bool
	noIPv6Nat  bool
	adminPort  uint16
	extraChain bool
	extraRule  bool
	dropRule   string // "input-v4", "forward", "mss", "postrouting"
}

func makeNFTListing(f nftFixture) []byte {
	const iface = "wg0"
	port := f.adminPort
	if port == 0 && !f.omitInput {
		port = 51821
	}
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	var items []any
	items = append(items, map[string]any{"metainfo": map[string]any{"version": "1.0.9"}})
	items = append(items, map[string]any{"table": map[string]any{
		"family": "inet", "name": "drawbridge", "handle": 3, "comment": f.comment,
	}})
	if !f.omitSets {
		items = append(items,
			map[string]any{"set": map[string]any{
				"family": "inet", "table": "drawbridge", "name": "admin_allowed4", "type": "ipv4_addr",
				"flags": []string{"interval"}, "elem": f.admin4,
			}},
			map[string]any{"set": map[string]any{
				"family": "inet", "table": "drawbridge", "name": "admin_allowed6", "type": "ipv6_addr",
				"flags": []string{"interval"}, "elem": f.admin6,
			}},
		)
	}
	if !f.omitInput {
		items = append(items, map[string]any{"chain": map[string]any{
			"family": "inet", "table": "drawbridge", "name": "input", "type": "filter", "hook": "input", "policy": "accept",
		}})
		items = append(items, map[string]any{"rule": map[string]any{
			"family": "inet", "table": "drawbridge", "chain": "input",
			"expr": []json.RawMessage{
				raw(`{"match":{"op":"==","left":{"meta":{"key":"iif"}},"right":"lo"}}`),
				raw(`{"accept":null}`),
			},
		}})
		if f.dropRule != "input-v4" {
			items = append(items, map[string]any{"rule": map[string]any{
				"family": "inet", "table": "drawbridge", "chain": "input",
				"expr": []json.RawMessage{
					raw(`{"match":{"op":"==","left":{"payload":{"protocol":"tcp","field":"dport"}},"right":` + jsonNumber(port) + `}}`),
					raw(`{"match":{"op":"!=","left":{"payload":{"protocol":"ip","field":"saddr"}},"right":"@admin_allowed4"}}`),
					raw(`{"drop":null}`),
				},
			}})
		}
		items = append(items, map[string]any{"rule": map[string]any{
			"family": "inet", "table": "drawbridge", "chain": "input",
			"expr": []json.RawMessage{
				raw(`{"match":{"op":"==","left":{"payload":{"protocol":"tcp","field":"dport"}},"right":` + jsonNumber(port) + `}}`),
				raw(`{"match":{"op":"!=","left":{"payload":{"protocol":"ip6","field":"saddr"}},"right":"@admin_allowed6"}}`),
				raw(`{"drop":null}`),
			},
		}})
	}
	items = append(items, map[string]any{"chain": map[string]any{
		"family": "inet", "table": "drawbridge", "name": "forward", "type": "filter", "hook": "forward", "policy": "accept",
	}})
	if !f.noIsolate && f.dropRule != "forward" {
		items = append(items, map[string]any{"rule": map[string]any{
			"family": "inet", "table": "drawbridge", "chain": "forward",
			"expr": []json.RawMessage{
				raw(`{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"` + iface + `"}}`),
				raw(`{"match":{"op":"==","left":{"meta":{"key":"oifname"}},"right":"` + iface + `"}}`),
				raw(`{"drop":null}`),
			},
		}})
	}
	if f.extraRule {
		items = append(items, map[string]any{"rule": map[string]any{
			"family": "inet", "table": "drawbridge", "chain": "forward",
			"expr": []json.RawMessage{raw(`{"accept":null}`)},
		}})
	}
	items = append(items, map[string]any{"chain": map[string]any{
		"family": "inet", "table": "drawbridge", "name": "mss_clamp", "type": "filter", "hook": "forward", "policy": "accept",
	}})
	items = append(items, map[string]any{"rule": map[string]any{
		"family": "inet", "table": "drawbridge", "chain": "mss_clamp",
		"expr": []json.RawMessage{
			raw(`{"match":{"op":"==","left":{"meta":{"key":"oifname"}},"right":"` + iface + `"}}`),
			raw(`{"mangle":{"key":{"tcp option":{"name":"maxseg","field":"size"}},"value":{"rt":{"key":"mtu"}}}}`),
		},
	}})
	if f.dropRule != "mss" {
		items = append(items, map[string]any{"rule": map[string]any{
			"family": "inet", "table": "drawbridge", "chain": "mss_clamp",
			"expr": []json.RawMessage{
				raw(`{"match":{"op":"==","left":{"meta":{"key":"iifname"}},"right":"` + iface + `"}}`),
				raw(`{"mangle":{"key":{"tcp option":{"name":"maxseg","field":"size"}},"value":{"rt":{"key":"mtu"}}}}`),
			},
		}})
	}
	items = append(items, map[string]any{"chain": map[string]any{
		"family": "inet", "table": "drawbridge", "name": "postrouting", "type": "nat", "hook": "postrouting", "policy": "accept",
	}})
	if f.dropRule != "postrouting" {
		items = append(items, map[string]any{"rule": map[string]any{
			"family": "inet", "table": "drawbridge", "chain": "postrouting",
			"expr": []json.RawMessage{
				raw(`{"match":{"op":"==","left":{"payload":{"protocol":"ip","field":"saddr"}},"right":{"prefix":{"addr":"10.8.0.0","len":24}}}}`),
				raw(`{"match":{"op":"!=","left":{"meta":{"key":"oifname"}},"right":"` + iface + `"}}`),
				raw(`{"masquerade":null}`),
			},
		}})
	}
	if !f.noIPv6Nat {
		items = append(items, map[string]any{"rule": map[string]any{
			"family": "inet", "table": "drawbridge", "chain": "postrouting",
			"expr": []json.RawMessage{
				raw(`{"match":{"op":"==","left":{"payload":{"protocol":"ip6","field":"saddr"}},"right":{"prefix":{"addr":"fd3a:5c1e:92b0:1::","len":64}}}}`),
				raw(`{"match":{"op":"!=","left":{"meta":{"key":"oifname"}},"right":"` + iface + `"}}`),
				raw(`{"masquerade":null}`),
			},
		}})
	}
	if f.extraChain {
		items = append(items, map[string]any{"chain": map[string]any{
			"family": "inet", "table": "drawbridge", "name": "extra", "type": "filter", "hook": "input", "policy": "accept",
		}})
	}
	b, _ := json.Marshal(map[string]any{"nftables": items})
	return b
}

func jsonNumber(v uint16) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMatches(t *testing.T) {
	rs := Render(rules)
	baseAdmin4 := []json.RawMessage{
		json.RawMessage(`{"prefix":{"addr":"10.8.0.0","len":24}}`),
		json.RawMessage(`{"prefix":{"addr":"127.0.0.0","len":8}}`),
		json.RawMessage(`{"prefix":{"addr":"169.254.0.0","len":16}}`),
		json.RawMessage(`{"prefix":{"addr":"192.168.4.0","len":22}}`),
	}
	baseAdmin6 := []json.RawMessage{
		json.RawMessage(`"::1"`),
		json.RawMessage(`{"prefix":{"addr":"2001:db8:1234:5600::","len":64}}`),
		json.RawMessage(`{"prefix":{"addr":"fd3a:5c1e:92b0:1::","len":64}}`),
		json.RawMessage(`{"prefix":{"addr":"fe80::","len":10}}`),
	}
	base := nftFixture{comment: "drawbridge rev " + rs.Revision, admin4: baseAdmin4, admin6: baseAdmin6}

	a, calls := recorder(makeNFTListing(base), nil)
	ok, err := a.Matches(context.Background(), rs)
	if err != nil || !ok {
		t.Fatalf("full ruleset Matches = %v, %v", ok, err)
	}
	if strings.Join((*calls)[0].args, " ") != "-j list table inet drawbridge" {
		t.Fatalf("args %v", (*calls)[0].args)
	}

	// Variants without isolation, IPv6 NAT, admin port, or allowlist elements.
	openRules := rules
	openRules.ClientIsolation = false
	openRS := Render(openRules)
	openFix := base
	openFix.comment = "drawbridge rev " + openRS.Revision
	openFix.noIsolate = true
	if ok, err := func() (bool, error) {
		ap, _ := recorder(makeNFTListing(openFix), nil)
		return ap.Matches(context.Background(), openRS)
	}(); err != nil || !ok {
		t.Fatalf("isolation off: %v, %v", ok, err)
	}

	v4Rules := rules
	v4Rules.IPv6 = netip.Prefix{}
	v4RS := Render(v4Rules)
	v4Fix := base
	v4Fix.comment = "drawbridge rev " + v4RS.Revision
	v4Fix.noIPv6Nat = true
	if ok, err := func() (bool, error) {
		ap, _ := recorder(makeNFTListing(v4Fix), nil)
		return ap.Matches(context.Background(), v4RS)
	}(); err != nil || !ok {
		t.Fatalf("v4 only: %v, %v", ok, err)
	}

	noAdminRules := rules
	noAdminRules.AdminPort = 0
	noAdminRS := Render(noAdminRules)
	noAdminFix := base
	noAdminFix.comment = "drawbridge rev " + noAdminRS.Revision
	noAdminFix.omitSets = true
	noAdminFix.omitInput = true
	if ok, err := func() (bool, error) {
		ap, _ := recorder(makeNFTListing(noAdminFix), nil)
		return ap.Matches(context.Background(), noAdminRS)
	}(); err != nil || !ok {
		t.Fatalf("no admin port: %v, %v", ok, err)
	}

	emptyRules := rules
	emptyRules.AdminAllowed = nil
	emptyRS := Render(emptyRules)
	emptyFix := base
	emptyFix.comment = "drawbridge rev " + emptyRS.Revision
	emptyFix.admin4 = nil
	emptyFix.admin6 = nil
	if ok, err := func() (bool, error) {
		ap, _ := recorder(makeNFTListing(emptyFix), nil)
		return ap.Matches(context.Background(), emptyRS)
	}(); err != nil || !ok {
		t.Fatalf("empty allowlist: %v, %v", ok, err)
	}

	// Drift cases where the table comment STILL matches rs.Revision: every one must return false, nil.
	driftCases := []struct {
		name string
		out  []byte
	}{
		{"table flushed (comment only)", []byte(`{"nftables": [{"table": {"family": "inet", "name": "drawbridge", "comment": "drawbridge rev ` + rs.Revision + `"}}]}`)},
		{"wrong comment", makeNFTListing(func() nftFixture { f := base; f.comment = "drawbridge rev deadbeef0000"; return f }())},
		{"forward isolation rule deleted", makeNFTListing(func() nftFixture { f := base; f.dropRule = "forward"; return f }())},
		{"input v4 drop rule deleted", makeNFTListing(func() nftFixture { f := base; f.dropRule = "input-v4"; return f }())},
		{"mss_clamp rule deleted", makeNFTListing(func() nftFixture { f := base; f.dropRule = "mss"; return f }())},
		{"postrouting masquerade deleted", makeNFTListing(func() nftFixture { f := base; f.dropRule = "postrouting"; return f }())},
		{"admin_allowed4 flushed", makeNFTListing(func() nftFixture { f := base; f.admin4 = nil; return f }())},
		{"admin_allowed4 widened to 0.0.0.0/0", makeNFTListing(func() nftFixture {
			f := base
			f.admin4 = append(slices.Clone(baseAdmin4), json.RawMessage(`{"prefix":{"addr":"0.0.0.0","len":0}}`))
			return f
		}())},
		{"wrong admin port in input rule", makeNFTListing(func() nftFixture { f := base; f.adminPort = 8080; return f }())},
		{"extra chain in table", makeNFTListing(func() nftFixture { f := base; f.extraChain = true; return f }())},
		{"extra rule in forward", makeNFTListing(func() nftFixture { f := base; f.extraRule = true; return f }())},
	}
	for _, tc := range driftCases {
		ap, _ := recorder(tc.out, nil)
		ok, err := ap.Matches(context.Background(), rs)
		if err != nil || ok {
			t.Errorf("%s: Matches = %v, %v; want false, nil", tc.name, ok, err)
		}
	}

	missing, _ := recorder([]byte("Error: No such file or directory\nlist table inet drawbridge"), errors.New("exit status 1"))
	if ok, err := missing.Matches(context.Background(), rs); ok || err != nil {
		t.Fatalf("missing table: ok %v, err %v", ok, err)
	}

	broken, _ := recorder([]byte("Error: Operation not permitted"), errors.New("exit status 1"))
	if _, err := broken.Matches(context.Background(), rs); err == nil {
		t.Fatal("a permission error was reported as a missing table")
	}

	malformed, _ := recorder([]byte("{not json"), nil)
	if _, err := malformed.Matches(context.Background(), rs); err == nil {
		t.Fatal("malformed JSON didn't fail")
	}
}

// TestRulesetLoads checks the rendered ruleset with nft itself when it can. nft -c is a
// dry run, but it still asks the kernel, so it needs CAP_NET_ADMIN; the integration tests
// load the ruleset for real.
func TestRulesetLoads(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft isn't installed")
	}
	if os.Geteuid() != 0 {
		t.Skip("nft -c needs root (CAP_NET_ADMIN)")
	}
	out, err := exec.Command("nft", "-c", "-f", "testdata/ruleset.nft").CombinedOutput()
	if err != nil {
		t.Fatalf("nft -c rejects the ruleset: %v\n%s", err, out)
	}
}

func TestMemory(t *testing.T) {
	ctx := context.Background()
	var m Memory
	rs := Render(rules)
	if ok, _ := m.Matches(ctx, rs); ok {
		t.Fatal("a new Memory matches a ruleset")
	}
	_ = m.Apply(ctx, rs)
	if ok, _ := m.Matches(ctx, rs); !ok {
		t.Fatal("Matches = false after Apply")
	}
	_ = m.Remove(ctx)
	if ok, _ := m.Matches(ctx, rs); ok {
		t.Fatal("Remove left the table")
	}
}
