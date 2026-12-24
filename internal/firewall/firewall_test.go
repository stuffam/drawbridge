package firewall

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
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

// globalRules are rules with global IPv6 on: the uplink has the current pool's prefix, there is
// one former pool, and one client allows inbound connections.
func globalRules() Rules {
	r := rules
	r.GlobalPool = netip.MustParsePrefix("2001:db8:1234:5600:a1b2:c3d4::/96")
	r.GlobalUplink = "eth0"
	r.FormerPools = []netip.Prefix{netip.MustParsePrefix("2001:db8:ffff:1:a1b2:c3d4::/96")}
	r.InboundAllowed = []netip.Addr{netip.MustParseAddr("2001:db8:1234:5600:a1b2:c3d4:0:23")}
	return r
}

func TestRenderGolden(t *testing.T) {
	// ruleset.nft is what every release before global IPv6 rendered. It must not change while
	// global IPv6 has never been on.
	for name, r := range map[string]Rules{"ruleset.nft": rules, "global.nft": globalRules()} {
		t.Run(name, func(t *testing.T) {
			rs := Render(r)
			golden := filepath.Join("testdata", name)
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
		})
	}
}

// While the uplink lacks the current prefix (early in boot, say), nothing routes the pool back
// here, so it's masqueraded everywhere like a former one, and inbound is still filtered.
func TestGlobalPoolWithoutUplinkIsMasqueraded(t *testing.T) {
	r := globalRules()
	r.GlobalUplink = ""
	text := Render(r).Text
	want := "\t\tip6 saddr 2001:db8:1234:5600:a1b2:c3d4::/96 oifname != \"wg0\" masquerade\n"
	if !strings.Contains(text, want) {
		t.Errorf("the ruleset lacks %q:\n%s", want, text)
	}
	if !strings.Contains(text, inboundDrop) {
		t.Errorf("the ruleset lacks the inbound drop:\n%s", text)
	}
}

const inboundDrop = "ip6 daddr != @inbound_allowed6 ct state != { established, related } drop\n"

// Turned off again, global IPv6 leaves only former pools, which clients' old configs still use:
// they're masqueraded, and no connection from outside reaches them.
func TestFormerPoolsStayFilteredWhenOff(t *testing.T) {
	r := globalRules()
	r.FormerPools = append([]netip.Prefix{r.GlobalPool}, r.FormerPools...)
	r.GlobalPool, r.GlobalUplink, r.InboundAllowed = netip.Prefix{}, "", nil
	text := Render(r).Text
	for _, want := range []string{
		"ip6 daddr { 2001:db8:1234:5600:a1b2:c3d4::/96, 2001:db8:ffff:1:a1b2:c3d4::/96 } " + inboundDrop,
		"ip6 saddr 2001:db8:1234:5600:a1b2:c3d4::/96 oifname != \"wg0\" masquerade\n",
		"ip6 saddr 2001:db8:ffff:1:a1b2:c3d4::/96 oifname != \"wg0\" masquerade\n",
		"\tset inbound_allowed6 {\n\t\ttype ipv6_addr\n\t\tflags interval\n\t}\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the ruleset lacks %q:\n%s", want, text)
		}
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

// kernel is a fake nft that holds the table. Loading a ruleset puts there the real listing in
// testdata/listing.json (what nft 1.1.3 printed for testdata/ruleset.nft), with its handles
// numbered anew, as the kernel numbers them each time the table is loaded. A test edits listing
// to change the table behind the Applier's back.
type kernel struct {
	t        *testing.T
	real     string
	listing  string // "" when there's no table
	loads    int
	calls    []call
	applyOut []byte
	applyErr error
	listOut  []byte
	listErr  error
}

func newKernel(t *testing.T) *kernel {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "listing.json"))
	if err != nil {
		t.Fatal(err)
	}
	return &kernel{t: t, real: string(b)}
}

var handle = regexp.MustCompile(`"handle": (\d+)`)

// loaded returns the real listing as the kernel would print it after its n-th load.
func (k *kernel) loaded(n int) string {
	return handle.ReplaceAllStringFunc(k.real, func(m string) string {
		h, _ := strconv.Atoi(strings.TrimPrefix(m, `"handle": `))
		return `"handle": ` + strconv.Itoa(h+100*n)
	})
}

func (k *kernel) run(_ context.Context, stdin string, args ...string) ([]byte, error) {
	k.calls = append(k.calls, call{stdin, args})
	switch strings.Join(args, " ") {
	case "-f -":
		if k.applyErr != nil {
			return k.applyOut, k.applyErr
		}
		k.loads++
		k.listing = k.loaded(k.loads)
		if stdin == replacePrefix {
			k.listing = ""
		}
		return nil, nil
	case "-j list table inet drawbridge":
		if k.listErr != nil {
			return k.listOut, k.listErr
		}
		if k.listing == "" {
			return []byte("Error: No such file or directory\nlist table inet drawbridge"), errors.New("exit status 1")
		}
		return []byte(k.listing), nil
	}
	k.t.Errorf("unexpected nft %v", args)
	return nil, errors.New("unexpected")
}

func TestApplyReplacesTableAtomically(t *testing.T) {
	k := newKernel(t)
	a := &Applier{Run: k.run}
	rs := Render(rules)
	if err := a.Apply(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
	c := k.calls[0]
	if strings.Join(c.args, " ") != "-f -" {
		t.Fatalf("args %v", c.args)
	}
	if !strings.HasPrefix(c.stdin, "table inet drawbridge\ndelete table inet drawbridge\n") {
		t.Fatalf("the transaction doesn't replace the table:\n%s", c.stdin)
	}
	if !strings.HasSuffix(c.stdin, rs.Text) {
		t.Fatal("the transaction doesn't end with the ruleset")
	}
	// It lists the table back, for the drift check to compare with.
	if len(k.calls) != 2 || strings.Join(k.calls[1].args, " ") != "-j list table inet drawbridge" {
		t.Fatalf("calls after the load: %v", k.calls[1:])
	}
}

func TestApplySavesACopy(t *testing.T) {
	a := &Applier{Run: newKernel(t).run}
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
	k := newKernel(t)
	k.applyOut, k.applyErr = []byte("Error: syntax error"), errors.New("exit status 1")
	a := &Applier{Run: k.run}
	err := a.Apply(context.Background(), Render(rules))
	if err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("err %v, want nft's message", err)
	}
}

// The drift check compares the whole table, so every change something else makes to it is seen,
// although none of them changes the revision in the table's comment.
func TestCheck(t *testing.T) {
	ctx := context.Background()
	rs := Render(rules)
	k := newKernel(t)
	a := &Applier{Run: k.run}
	want := func(what string, rs Ruleset, want TableState) {
		t.Helper()
		if got, err := a.Check(ctx, rs); err != nil || got != want {
			t.Errorf("%s: Check = %v, %v; want %v", what, got, err, want)
		}
	}

	want("no table", rs, TableMissing)
	// The tunnel unit's table, or this process's before it restarted, isn't taken on trust.
	k.listing = k.loaded(1)
	want("a table this Applier didn't load", rs, TableUnchecked)

	if err := a.Apply(ctx, rs); err != nil {
		t.Fatal(err)
	}
	want("the table just applied", rs, TableMatches)
	k.listing = k.loaded(7)
	want("the same table loaded again elsewhere, with new handles", rs, TableMatches)
	other := rules
	other.ClientIsolation = false
	want("the table for other settings", Render(other), TableDiffers)

	forwardRule := regexp.MustCompile(`\{"rule": \{"family": "inet", "table": "drawbridge", "chain": "forward", [^\]]*\]\}\}, `)
	changes := []struct {
		name   string
		change func(string) string
	}{
		{"the table made dormant", replace(`"comment": "drawbridge rev`, `"flags": ["dormant"], "comment": "drawbridge rev`)},
		{"the loopback accept on another interface", replace(`"right": "lo"`, `"right": "eth0"`)},
		{"client isolation narrowed to one source", replace(`"right": "wg0"}}, {"drop": null}`,
			`"right": "wg0"}}, {"match": {"op": "==", "left": {"payload": {"protocol": "ip", "field": "saddr"}}, "right": "192.0.2.1"}}, {"drop": null}`)},
		{"the IPv4 admin drop narrowed to one source", replace(`"right": "@admin_allowed4"}}, {"drop": null}`,
			`"right": "@admin_allowed4"}}, {"match": {"op": "==", "left": {"payload": {"protocol": "ip", "field": "saddr"}}, "right": "192.0.2.1"}}, {"drop": null}`)},
		{"the MSS clamp set to 500", replace(`"value": {"rt": {"key": "mtu"}}`, `"value": 500`)},
		{"a chain's priority", replace(`"prio": -150`, `"prio": 0`)},
		{"the admin allowlist opened to everyone", replace(`{"prefix": {"addr": "10.8.0.0", "len": 24}}, {"prefix": {"addr": "127.0.0.0"`,
			`{"prefix": {"addr": "0.0.0.0", "len": 0}}, {"prefix": {"addr": "127.0.0.0"`)},
		{"the forward chain flushed", func(s string) string { return forwardRule.ReplaceAllString(s, "") }},
		{"a rule added", replace(`]}}]}`, `]}}, {"rule": {"family": "inet", "table": "drawbridge", "chain": "input", "handle": 999, "expr": [{"accept": null}]}}]}`)},
	}
	for _, c := range changes {
		base := k.loaded(1)
		changed := c.change(base)
		if changed == base {
			t.Fatalf("%s: the change didn't apply to the listing", c.name)
		}
		k.listing = changed
		want(c.name, rs, TableDiffers)
	}
	k.listing = k.loaded(1)
	want("the table as it was applied", rs, TableMatches)

	if err := a.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	want("removed", rs, TableMissing)
	k.listing = k.loaded(9)
	want("a table loaded elsewhere after a Remove", rs, TableUnchecked)
}

func replace(from, to string) func(string) string {
	return func(s string) string { return strings.Replace(s, from, to, 1) }
}

func TestCheckErrors(t *testing.T) {
	ctx := context.Background()
	rs := Render(rules)

	k := newKernel(t)
	k.listOut, k.listErr = []byte("Error: Operation not permitted"), errors.New("exit status 1")
	if _, err := (&Applier{Run: k.run}).Check(ctx, rs); err == nil {
		t.Fatal("a permission error was reported as a missing table")
	}

	// A listing that isn't JSON (nft 1.0.9's, for a dormant table) is no table this Applier
	// applied: unchecked before it has applied one, and changed after.
	k = newKernel(t)
	a := &Applier{Run: k.run}
	k.listing = "{not json"
	if got, err := a.Check(ctx, rs); err != nil || got != TableUnchecked {
		t.Fatalf("Check of a listing that isn't JSON = %v, %v; want TableUnchecked", got, err)
	}
	if err := a.Apply(ctx, rs); err != nil {
		t.Fatal(err)
	}
	k.listing = k.listing[:len(k.listing)/2]
	if got, err := a.Check(ctx, rs); err != nil || got != TableDiffers {
		t.Fatalf("Check of a listing cut off = %v, %v; want TableDiffers", got, err)
	}

	// Apply still says when the table it loaded doesn't list back as JSON.
	k = newKernel(t)
	garbled := func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
		out, err := k.run(ctx, stdin, args...)
		if args[0] == "-j" {
			return []byte("{not json"), nil
		}
		return out, err
	}
	if err := (&Applier{Run: garbled}).Apply(ctx, rs); err == nil ||
		!strings.Contains(err.Error(), "parsing nft's JSON output") {
		t.Fatalf("Apply = %v, want the listing's failure", err)
	}

	// A table that can't be listed back after a load leaves nothing to compare with: Apply says
	// so, and the next check reapplies.
	k = newKernel(t)
	a = &Applier{Run: k.run}
	k.listOut, k.listErr = []byte("Error: Operation not permitted"), errors.New("exit status 1")
	if err := a.Apply(ctx, rs); err == nil || !strings.Contains(err.Error(), "listing it back") {
		t.Fatalf("Apply = %v, want the listing's failure", err)
	}
	k.listErr = nil
	if got, err := a.Check(ctx, rs); err != nil || got != TableUnchecked {
		t.Fatalf("Check = %v, %v; want TableUnchecked", got, err)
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
	for _, golden := range []string{"testdata/ruleset.nft", "testdata/global.nft"} {
		out, err := exec.Command("nft", "-c", "-f", golden).CombinedOutput() //nolint:gosec // G204: constants.
		if err != nil {
			t.Errorf("nft -c rejects %s: %v\n%s", golden, err, out)
		}
	}
}

func TestMemory(t *testing.T) {
	ctx := context.Background()
	var m Memory
	rs := Render(rules)
	if got, _ := m.Check(ctx, rs); got != TableMissing {
		t.Fatalf("a new Memory: %v", got)
	}
	_ = m.Apply(ctx, rs)
	if got, _ := m.Check(ctx, rs); got != TableMatches {
		t.Fatalf("after Apply: %v", got)
	}
	other := rules
	other.ClientIsolation = false
	if got, _ := m.Check(ctx, Render(other)); got != TableDiffers {
		t.Fatalf("another ruleset: %v", got)
	}
	_ = m.Remove(ctx)
	if got, _ := m.Check(ctx, rs); got != TableMissing {
		t.Fatalf("after Remove: %v", got)
	}
}
