# ADR 0014: Global IPv6 for clients by proxying neighbor discovery

- **Status:** Accepted (2026-12-23)
- **Plan reference:** docs/PLAN.md §3, D14

## Context

NAT66 gives clients working IPv6 behind the host's address, with costs. Every client looks like the
host, nothing can connect to one, and because its own address is a ULA, many operating systems
prefer IPv4 for a destination that has both (RFC 6724). Public addresses for clients fix all three,
and there are three ways to give them:

| Approach | Trade-off |
|---|---|
| **Proxy NDP** | The host borrows addresses from the LAN's own /64 and answers neighbor discovery for them. It asks nothing of the router, but needs a sysctl and a kernel entry per client that must be kept right. |
| A routed /64 | The cleanest network. It needs a delegated prefix larger than a /64 and a router that accepts IPv6 static routes, which many don't. |
| Prefix translation (1:1 NAT) | Configs would survive a new prefix. Clients would still have only a ULA, so they would still prefer IPv4. |

## Decision

Build proxy NDP, as one setting that is off by default (`global_ipv6`, `drawbridge server set
--global-ipv6=true`). A routed /64 isn't built, and can be added beside it.

- **Addresses are computed, never stored.** A client's is the uplink's /64, a random 32-bit tag made
  once for the installation, and its host number in the same digits as in its ULA. So all of an
  installation's clients are in one /96, the *pool*, and the tag tells Drawbridge's addresses from
  the LAN's. The database holds the switch, the tag, and the prefixes: the current one and at most
  8 former ones.
- **A usable prefix** is an on-link /64 inside `2000::/3` on an interface with the IPv6 default
  route, holding an address of the host's that is neither temporary nor deprecated. Turning the
  setting on is refused without one. With several, one that was used before is preferred, so
  clients keep their addresses, and then the one on the interface whose IPv6 default route has the
  lowest metric.
- **A new prefix is adopted by the daemon only**, once the current one has been unusable and the new
  one usable for 5 minutes (`serve --global-prefix-settle`). `tunnel up` only reads. Former pools
  keep their peers' `AllowedIPs` and are masqueraded, so a client on an old config stays online.
  Turning the setting off makes every pool a former one.
- **Inbound to a client's global addresses is blocked by default**, from the LAN as well as the
  internet, with a switch for each client (`inbound_ipv6`). The rule doesn't cover the client's VPN
  addresses (IPv4 and ULA).

## Consequences

- The reconciler owns three more things: the server's address in each pool on `wg0` (its /96 route
  beats the uplink's /64), a proxy entry on the uplink for each enabled client's current address,
  and rules in `table inet drawbridge`. The current pool isn't masqueraded when it leaves by its own
  uplink, and is everywhere else. Forwarding into `wg0` from outside it, to any pool, is dropped
  unless it's a reply or goes to a client that allows inbound.
- **It fails closed.** If the firewall can't be applied, or the current pool's address can't be put
  on `wg0`, every proxy entry of ours is removed until a run succeeds: without the rules, an entry
  would put a client on the internet unfiltered. Clients then have no IPv6 of their own, and
  none can be reached at its global address. It isn't instant, because a neighbor that has the
  address cached keeps using it for a while. Neither failure stops the tunnel from being configured.
- **Failing closed covers a reconcile that runs and fails, and nothing more.** If something else
  removes the rules, the proxy entries stay, and blocked clients accept connections until the daemon
  puts the table back: up to 30 seconds, and for as long as `drawbridge.service` is stopped.
  Restarting nftables does that, because its stock configuration on Debian starts with `flush
  ruleset`. Restarting `drawbridge-tunnel.service` puts the table back too. A connection opened in
  that time passes as `established` afterward.
- **Only entries with the installation's tag are Drawbridge's.** Any other proxy entry on the host
  stays.
- **No pool joins the admin allowlist** (ADR 0011). The current one is inside the LAN's /64, which
  is admitted already. A former prefix may belong to another of the provider's customers by now, so
  admitting it would open the admin UI to them. A client reaches the UI at its VPN addresses, as
  before.
- Blocking a client's inbound stops new connections. One that is open passes as `established` until
  it ends or the client is paused.
- `net.ipv6.conf.all.proxy_ndp = 1` comes from the package's sysctl file, because the units can't
  write sysctls (`ProtectKernelTunables=yes`). Without entries it does nothing.
- Taking the uplink down deletes its proxy entries, and bringing it up doesn't restore them. The
  next reconcile does, within 30 seconds.
- The daemon keeps its last answer when it can't read the host's prefixes, so one failed read
  doesn't take the addresses away. An answer of "none" counts.
- Undoing a settings change on probation puts the switch back and keeps the tag and the known
  prefixes, because a client may already hold a config made from them (docs/PLAN.md §4.3).
- With the setting never turned on, the ruleset and every client's config fingerprint are what they
  were before, so an upgrade flags nobody.
- Every new prefix means new configs for every client. The feature suits a prefix that rarely
  changes, and the guide says so. It also says that a fixed public address identifies the device to
  the sites it visits.
- The kernel test (`TestGlobalIPv6`) passes in network namespaces. No real client, router, or
  provider has been tried yet (docs/MANUAL_CHECKLIST.md §21).
