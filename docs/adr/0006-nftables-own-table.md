# ADR 0006: nftables with a table Drawbridge owns

- **Status:** Accepted (2026-09-26); amended 2026-12-13
- **Plan reference:** docs/PLAN.md §3, D6

## Context

The VPN needs NAT and a few restrictive rules. The host may already have its own firewall rules, and
Debian's default `/etc/nftables.conf` starts with `flush ruleset`.

## Decision

Put every rule in one table, `inet drawbridge`, rendered to a file and applied atomically with `nft
-f`. Add only NAT and restrictive rules, never rules that try to open the host firewall, because an
`accept` in one table can't override a `drop` in another.

## Consequences

- Drawbridge never flushes the ruleset or touches another table.
- The ruleset is human-readable at `/var/lib/drawbridge/nftables.conf`.
- The drift check restores the table after `nftables.service` restarts.
- Diagnostics detect a host firewall or a rootful Docker `FORWARD DROP` that blocks VPN traffic, and
  explain the fix.
- The table's `comment` carries a hash of the ruleset (`drawbridge rev <hash>`). The drift check
  reads it with `nft -j list table inet drawbridge` and re-applies only when the table is missing
  or the hash differs (M1).
- NAT masquerades the VPN subnets with `oifname != "wg0"`, so it covers whichever interface is the
  uplink, and the LAN, without detecting the uplink (M1).
- **Amended 2026-12-13: the drift check compares the whole table.** The hash in the comment covers
  what Drawbridge rendered, and a change made to the table in the kernel leaves the comment as it
  was: a flushed chain, a rule replaced by one that lets more through, `flags dormant`, an extra
  element in the admin allowlist. Right after it applies the table, a process now lists it with
  `nft -j list table inet drawbridge` and keeps the listing, without nft's `metainfo` and the
  handles, which the kernel numbers anew at each load. The drift check lists the table the same
  way, and a listing that differs in anything is drift. nft's output is compared only with nft's
  own, never with JSON written by hand: matching each rule against what Drawbridge expects was
  tried and rejected, because it has to know how each version of nft prints each expression (1.0.9
  lists the sets before the chains, 1.1.3 after), and a matcher loose enough to survive that let
  real changes through. A process that hasn't applied the table itself (the daemon, after the
  tunnel unit loaded it at boot) has nothing to compare with, so it applies the table once and
  doesn't report that as drift: it can't tell whether the table differed, and an event on every
  start would be a false alarm. The replacement is atomic, so the clients don't notice it. The
  doctor tells a missing table (a failure) from one that differs (a warning).
