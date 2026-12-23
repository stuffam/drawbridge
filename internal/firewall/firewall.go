// Package firewall renders and applies Drawbridge's nftables table (ADR 0006).
//
// Drawbridge owns only `table inet drawbridge`. It holds NAT and restrictive rules, never
// accepts, because an accept in one table can't override a drop in another
// (docs/PLAN.md §5.3). The whole table is replaced in one `nft -f` transaction.
package firewall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// Table is the nftables table Drawbridge owns.
const Table = "inet drawbridge"

// commentPrefix starts the table's comment, which records the ruleset's revision, so the table
// in the kernel says which ruleset it is.
const commentPrefix = "drawbridge rev "

// Rules are the inputs to the ruleset. Every field is a validated value (model.Settings
// validates the interface name and prefixes), so nothing here needs quoting.
type Rules struct {
	Interface string
	// IPv4 and IPv6 are the VPN subnets to masquerade. A zero IPv6 prefix means no
	// IPv6 NAT.
	IPv4, IPv6      netip.Prefix
	ClientIsolation bool
	// AdminPort, when set, is the web UI's TCP port. Only sources in AdminAllowed can
	// reach it (docs/PLAN.md §6.5), whatever the host firewall or the router allows.
	AdminPort uint16
	// AdminAllowed must be normalized (lan.Allowlist): nftables interval sets reject
	// overlapping elements.
	AdminAllowed []netip.Prefix

	// GlobalPool holds the clients' current global IPv6 addresses. It's zero when global IPv6
	// is off.
	GlobalPool netip.Prefix
	// GlobalUplink is the interface whose network GlobalPool is part of, so its traffic leaves
	// there untranslated. It's "" while no uplink has the prefix: the pool is then masqueraded.
	GlobalUplink string
	// FormerPools are pools that clients' older configs still use. They're masqueraded.
	FormerPools []netip.Prefix
	// InboundAllowed are the addresses in GlobalPool that accept connections from outside the
	// VPN. Every other address in a pool only gets replies.
	InboundAllowed []netip.Addr
}

// Ruleset is a rendered table and its revision.
type Ruleset struct {
	Text     string
	Revision string
}

// Render renders the table.
func Render(r Rules) Ruleset {
	var body strings.Builder
	iface := r.Interface

	if r.AdminPort != 0 {
		var v4, v6 []string
		for _, p := range r.AdminAllowed {
			if p.Addr().Is4() {
				v4 = append(v4, p.String())
			} else {
				v6 = append(v6, p.String())
			}
		}
		writeSet(&body, "admin_allowed4", "ipv4_addr", v4)
		writeSet(&body, "admin_allowed6", "ipv6_addr", v6)
		// The admin UI is never reachable from the internet, even if the router lets
		// inbound IPv6 through to the host. The host's own traffic is exempt.
		body.WriteString("\tchain input {\n")
		body.WriteString("\t\ttype filter hook input priority filter; policy accept;\n")
		body.WriteString("\t\tiif \"lo\" accept\n")
		fmt.Fprintf(&body, "\t\ttcp dport %d ip saddr != @admin_allowed4 drop\n", r.AdminPort)
		fmt.Fprintf(&body, "\t\ttcp dport %d ip6 saddr != @admin_allowed6 drop\n", r.AdminPort)
		body.WriteString("\t}\n")
	}

	pools := r.pools()
	if len(pools) > 0 {
		allowed := make([]string, len(r.InboundAllowed))
		for i, a := range r.InboundAllowed {
			allowed[i] = netip.PrefixFrom(a, a.BitLen()).String()
		}
		writeSet(&body, "inbound_allowed6", "ipv6_addr", allowed)
	}

	body.WriteString("\tchain forward {\n")
	body.WriteString("\t\ttype filter hook forward priority filter; policy accept;\n")
	if len(pools) > 0 {
		// A global address can be reached from the LAN and the internet, so a client only gets
		// replies unless it's one that allows inbound connections.
		fmt.Fprintf(&body, "\t\tiifname != %q oifname %q ip6 daddr { %s } ip6 daddr != @inbound_allowed6 ct state != { established, related } drop\n",
			iface, iface, strings.Join(pools, ", "))
	}
	if r.ClientIsolation {
		fmt.Fprintf(&body, "\t\tiifname %q oifname %q drop\n", iface, iface)
	}
	body.WriteString("\t}\n")

	// Clamp TCP's maximum segment size to the route's MTU in both directions, for paths
	// where MTU discovery is broken (docs/PLAN.md §5.4).
	body.WriteString("\tchain mss_clamp {\n")
	body.WriteString("\t\ttype filter hook forward priority mangle; policy accept;\n")
	fmt.Fprintf(&body, "\t\toifname %q tcp flags syn tcp option maxseg size set rt mtu\n", iface)
	fmt.Fprintf(&body, "\t\tiifname %q tcp flags syn tcp option maxseg size set rt mtu\n", iface)
	body.WriteString("\t}\n")

	// Masquerade the VPN subnets on every interface except the tunnel itself: the
	// internet uplink, and the LAN, whose devices have no route back to the VPN.
	body.WriteString("\tchain postrouting {\n")
	body.WriteString("\t\ttype nat hook postrouting priority srcnat; policy accept;\n")
	fmt.Fprintf(&body, "\t\tip saddr %s oifname != %q masquerade\n", r.IPv4.Masked(), iface)
	if r.IPv6.IsValid() {
		fmt.Fprintf(&body, "\t\tip6 saddr %s oifname != %q masquerade\n", r.IPv6.Masked(), iface)
	}
	// Global addresses leave by their own uplink as they are. Nowhere else is there a route
	// back to them.
	for i, pool := range pools {
		if i == 0 && r.GlobalPool.IsValid() && r.GlobalUplink != "" {
			fmt.Fprintf(&body, "\t\tip6 saddr %s oifname != { %q, %q } masquerade\n", pool, iface, r.GlobalUplink)
			continue
		}
		fmt.Fprintf(&body, "\t\tip6 saddr %s oifname != %q masquerade\n", pool, iface)
	}
	body.WriteString("\t}\n")

	sum := sha256.Sum256([]byte(body.String()))
	rev := hex.EncodeToString(sum[:6])
	var out strings.Builder
	out.WriteString("# Generated by Drawbridge. Do not edit; changes are overwritten.\n")
	fmt.Fprintf(&out, "table %s {\n", Table)
	fmt.Fprintf(&out, "\tcomment %q\n", commentPrefix+rev)
	out.WriteString(body.String())
	out.WriteString("}\n")
	return Ruleset{Text: out.String(), Revision: rev}
}

// pools returns every global pool, the current one first when there is one.
func (r Rules) pools() []string {
	var pools []string
	if r.GlobalPool.IsValid() {
		pools = append(pools, r.GlobalPool.Masked().String())
	}
	for _, p := range r.FormerPools {
		pools = append(pools, p.Masked().String())
	}
	return pools
}

// writeSet writes an interval set of prefixes. An empty set is valid, and matches
// nothing.
func writeSet(b *strings.Builder, name, typ string, elements []string) {
	fmt.Fprintf(b, "\tset %s {\n", name)
	fmt.Fprintf(b, "\t\ttype %s\n", typ)
	b.WriteString("\t\tflags interval\n")
	if len(elements) > 0 {
		fmt.Fprintf(b, "\t\telements = { %s }\n", strings.Join(elements, ", "))
	}
	b.WriteString("\t}\n")
}

// Runner runs nft with the given arguments and standard input, and returns its combined
// output. Tests and the integration suite replace it.
type Runner func(ctx context.Context, stdin string, args ...string) ([]byte, error)

// Nft runs the nft binary. The daemon's ambient CAP_NET_ADMIN passes to it. It's the
// only external command Drawbridge runs, always with an argument list and never through
// a shell (ADR 0007).
func Nft(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	path, err := exec.LookPath("nft")
	if err != nil {
		path = "/usr/sbin/nft"
	}
	// path is nft from PATH (or its standard location), and args are Drawbridge's own
	// constants, never user input.
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // G204, see above.
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if errors.Is(err, exec.ErrNotFound) {
		return out, errors.New("nft isn't installed; Drawbridge needs the nftables package")
	}
	return out, err
}

// Applier applies and inspects Drawbridge's table.
//
// The drift check compares the whole table, not its revision alone. Right after Apply loads a
// ruleset, the Applier lists the table as the kernel has it and keeps that listing; a later
// listing that differs in anything (a rule, an element of a set, a chain's hook or priority, the
// table's flags) means something else changed the table. nft's output is only ever compared with
// nft's own output, never with a listing written out by hand, so the check doesn't depend on how
// a version of nft prints its JSON.
type Applier struct {
	Run Runner
	// SavePath, when set, receives a copy of each ruleset Apply loads, so the admin can
	// read what's in the kernel (docs/PLAN.md §4.4).
	SavePath string

	mu sync.Mutex
	// applied is the table as the kernel listed it right after the last Apply (normalized), and
	// appliedRev the revision of that ruleset. Both are empty until this Applier has applied one:
	// a table loaded by another process, or by this one before it restarted, is never taken on
	// trust, so Check reports it as TableUnchecked.
	applied    []byte
	appliedRev string
}

// TableState is what Check found in the kernel.
type TableState int

const (
	// TableMissing means the kernel has no `table inet drawbridge`.
	TableMissing TableState = iota
	// TableUnchecked means the table is there, but this Applier has applied none to compare it
	// with: another process loaded it (the tunnel unit, at boot), or this one did before it
	// restarted. It may well be right; nothing can tell.
	TableUnchecked
	// TableDiffers means the table is there, but isn't the one this Applier last applied for the
	// ruleset: something changed it, or it was applied for other settings.
	TableDiffers
	// TableMatches means the table is exactly the one this Applier applied for the ruleset.
	TableMatches
)

func (s TableState) String() string {
	switch s {
	case TableMissing:
		return "missing"
	case TableUnchecked:
		return "unchecked"
	case TableDiffers:
		return "differs"
	case TableMatches:
		return "matches"
	}
	return "TableState(" + strconv.Itoa(int(s)) + ")"
}

// NewApplier returns an Applier that runs the nft binary and saves each applied ruleset
// at savePath ("" to not save it).
func NewApplier(savePath string) *Applier {
	return &Applier{Run: Nft, SavePath: savePath}
}

// replacePrefix makes the transaction replace the table: create it if it's missing,
// delete it, then define it. nft applies the whole file atomically.
const replacePrefix = "table " + Table + "\ndelete table " + Table + "\n"

// Apply replaces the table with the ruleset in one transaction, then lists it back for Check.
func (a *Applier) Apply(ctx context.Context, rs Ruleset) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied, a.appliedRev = nil, ""
	if out, err := a.Run(ctx, replacePrefix+rs.Text, "-f", "-"); err != nil {
		return fmt.Errorf("applying the nftables ruleset: %w: %s", err, bytes.TrimSpace(out))
	}
	listed, exists, err := a.list(ctx)
	if err != nil {
		return fmt.Errorf("the ruleset is applied, but listing it back failed: %w", err)
	}
	if !exists {
		return errors.New("the ruleset is applied, but listing it back found no table")
	}
	a.applied, a.appliedRev = listed, rs.Revision
	if a.SavePath != "" {
		if err := os.WriteFile(a.SavePath, []byte(rs.Text), 0o600); err != nil {
			return fmt.Errorf("the ruleset is applied, but saving a copy failed: %w", err)
		}
	}
	return nil
}

// Remove deletes the table. A missing table isn't an error.
func (a *Applier) Remove(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.applied, a.appliedRev = nil, ""
	if out, err := a.Run(ctx, replacePrefix, "-f", "-"); err != nil {
		return fmt.Errorf("removing the nftables table: %w: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Check compares the table in the kernel with the one this Applier last applied for rs.
func (a *Applier) Check(ctx context.Context, rs Ruleset) (TableState, error) {
	listed, exists, err := a.list(ctx)
	if errors.As(err, new(*unreadableError)) {
		// nft listed the table, but not as JSON. nft 1.0.9 garbles a dormant table's flags: in
		// Docker Desktop's VM it printed the table's comment in their place, and on CI's
		// ubuntu-24.04 runner (2026-12-16) its output didn't parse at all. Every table this
		// process applies lists as JSON, so this one isn't it.
		listed, exists, err = nil, true, nil
	}
	if err != nil {
		return TableMissing, err
	}
	if !exists {
		return TableMissing, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.applied == nil:
		return TableUnchecked, nil
	case a.appliedRev == rs.Revision && bytes.Equal(listed, a.applied):
		return TableMatches, nil
	default:
		return TableDiffers, nil
	}
}

// list returns the table as the kernel has it, normalized, and false if there is none.
func (a *Applier) list(ctx context.Context) ([]byte, bool, error) {
	out, err := a.Run(ctx, "", "-j", "list", "table", "inet", "drawbridge")
	if err != nil {
		if bytes.Contains(out, []byte("No such file or directory")) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("listing the nftables table: %w: %s", err, bytes.TrimSpace(out))
	}
	listed, exists, err := normalize(out)
	if err != nil {
		return nil, false, &unreadableError{err}
	}
	return listed, exists, nil
}

// unreadableError is a listing nft printed without an error that isn't JSON.
type unreadableError struct{ err error }

func (e *unreadableError) Error() string { return "parsing nft's JSON output: " + e.err.Error() }
func (e *unreadableError) Unwrap() error { return e.err }

// normalize drops from nft's JSON listing what changes when the table hasn't: the metainfo (the
// version of nft) and the handles, which the kernel numbers anew each time the table is loaded.
// It keeps everything else in nft's order, and reports whether the listing has a table.
func normalize(out []byte) ([]byte, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()
	var listing struct {
		Nftables []map[string]any `json:"nftables"`
	}
	if err := dec.Decode(&listing); err != nil {
		return nil, false, err
	}
	items := make([]map[string]any, 0, len(listing.Nftables))
	hasTable := false
	for _, item := range listing.Nftables {
		if _, ok := item["metainfo"]; ok {
			continue
		}
		if _, ok := item["table"]; ok {
			hasTable = true
		}
		for _, v := range item {
			if obj, ok := v.(map[string]any); ok {
				delete(obj, "handle")
			}
		}
		items = append(items, item)
	}
	b, err := json.Marshal(items)
	return b, hasTable, err
}

// Memory holds the ruleset in memory instead of the kernel. `drawbridge serve --backend
// fake` uses it, so the web UI can be developed without root.
type Memory struct {
	mu  sync.Mutex
	rev string
}

// Apply records the ruleset's revision.
func (m *Memory) Apply(_ context.Context, rs Ruleset) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rev = rs.Revision
	return nil
}

// Remove forgets the ruleset.
func (m *Memory) Remove(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rev = ""
	return nil
}

// Check compares the recorded revision with rs's.
func (m *Memory) Check(_ context.Context, rs Ruleset) (TableState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch m.rev {
	case "":
		return TableMissing, nil
	case rs.Revision:
		return TableMatches, nil
	default:
		return TableDiffers, nil
	}
}
