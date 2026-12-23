# Global IPv6 for clients: design

Approved in outline on 2026-12-23. The items under "Calls made while writing this" were settled
afterward, from the code. Nothing here is built yet. It covers the NDP proxy half of
docs/PLAN.md §5.2, item 2.

## Intent

VPN clients get public IPv6 addresses of their own instead of sharing the host's through NAT66.
Internet services then see the client's address, operating systems stop preferring IPv4 because
the source is a ULA (RFC 6724), and the admin can let a client accept inbound connections.

**Goals**

- One setting, off by default, that needs no change on the router.
- Clients stay online when the ISP changes the prefix.
- Nothing on the internet can open a connection to a client unless the admin allowed that client.

**Non-goals:** a /64 routed by the router, routed IPv4, per-port inbound rules, prefixes other than
a /64 on the uplink.

**It has failed if** it reports that it's on while traffic is still translated, exposes a client by
default, or takes the tunnel or existing clients down when it can't work.

## Approaches

| Approach | Trade-off |
|---|---|
| **NDP proxy (picked)** | The host borrows addresses from the LAN's own /64 and answers neighbor discovery for them. It works with any router, but needs a sysctl and proxy entries that must be kept right. |
| Routed /64 | The cleanest network. It needs a delegated prefix larger than a /64 and a router that takes IPv6 static routes, which many don't. It can be added later beside this one. |
| Prefix translation (1:1 NAT) | Configs would survive a prefix change. Clients would still have only a ULA, so they would still prefer IPv4, which defeats much of the purpose. |

## Behavior

- **The setting.** `Global IPv6` in Settings, and `drawbridge server set --global-ipv6 on|off`.
  Turning it on is refused, with the reason, when the VPN has no IPv6 subnet or the uplink has no
  global /64.
- **Client addresses.** A client keeps its IPv4 address and its ULA, and gains a global address.
  DNS and the admin UI stay at the same VPN addresses. A client uses its global address after it
  imports its new config, and shows as outdated until the config is handed out again.
- **Inbound.** New connections to clients' global addresses are dropped by default. A per-client
  switch, on the client's page and in the CLI, allows them. The web UI says that the router's own
  firewall may still block them.
- **A changed prefix.** The daemon adopts the new prefix, records an event, and flags the configs.
  Clients on the old config keep working, with their old address translated as NAT66 does.
- **Turning it off** treats the prefix as a former one, so clients that hold the config keep IPv6.
- **Paused and deleted clients** lose their proxy entry and their inbound permission along with
  their peer.

## How it works

### Addresses

Each installation has a random 32-bit tag, made once. A client's global address is the /64, the tag,
and the client's host number written as in its ULA:
`2001:db8:1234:5600:` + `a1b2:c3d4:` + `0:23`. All of an installation's clients are therefore in one
/96, the *pool*. The random tag makes a clash with a LAN device negligible.

Client addresses are computed, never stored. Storage is a new migration with:

- On `server`: whether it's on, the tag, and the list of prefixes (the current one first, then up to
  8 former ones). All three go in the safe-apply snapshot.
- On `clients`: whether inbound is allowed.

### Kernel state

The reconciler owns all of this, in `Up`, `Sync`, `Plan`, and `Down`:

- **`wg0` addresses:** the server's address (host 1) in each pool, as a /96. The kernel adds the
  route that beats the uplink's /64.
- **Peers:** each client's `AllowedIPs` gain its /128 in each pool, current and former.
- **Proxy entries:** one on the uplink per enabled client, for the current pool only. Entries
  carrying this installation's tag that aren't wanted, on any interface, are removed. Entries
  without it are never touched. `tunnel down` removes ours.
- **`net.ipv6.conf.all.proxy_ndp = 1`:** set by the package's sysctl file, because the units have
  `ProtectKernelTunables=yes`. It does nothing without proxy entries.

### Firewall

All of it is NAT or restrictive, in `table inet drawbridge`:

- The current pool isn't masqueraded when it leaves by the uplink. On any other interface it is,
  since nothing there has a route back.
- Former pools are masqueraded everywhere outside the tunnel. So is the current pool while the
  uplink doesn't have its prefix, such as early in boot.
- Forwarding into `wg0` from outside it, to any pool, is dropped unless the connection is
  established or related, or the destination is in the set of enabled clients that allow inbound.
- Client isolation is unchanged and still wins between clients.
- The uplink's name is checked against the interface-name rule before it is rendered.

### Finding the prefix

A usable prefix is an on-link /64 inside `2000::/3` on the interface with the IPv6 default route,
holding an address of the host's that isn't temporary or deprecated. The current prefix is kept as
long as it is usable. A different one is adopted only after the current one has been unusable, and
the new one usable, for 5 minutes. No usable prefix at all changes nothing in the database.

Only the daemon adopts a prefix. `tunnel up` only reads the settings. Adoption waits while a
settings change is on probation.

### Everything else that names a client's address

- AdGuard Home name sync and the DNS log include the global addresses.
- The client view, the CLI, and the web UI show the current one.
- The doctor gets a **Global IPv6** check: skipped when off, a failure when `proxy_ndp` is off, and
  a warning when the uplink lacks the current prefix or clients still hold configs from a former one.

## Safety

- **Pools never join the admin allowlist.** The current pool is inside the LAN's /64, which is
  already admitted. A former prefix may belong to another ISP customer, so admitting it would open
  the admin UI to them.
- With the setting never turned on, the ruleset and every client's config fingerprint are identical
  to today's, so an upgrade flags nobody.
- A failure to set proxy entries is reported and doesn't stop the tunnel from being configured.
- The guide says that a fixed public address identifies the device to the sites it visits, and that
  the feature suits a prefix that rarely changes.

## Testing

- **Kernel tests, in namespaces:** outbound traffic arrives with the client's own global address; a
  LAN host and an "internet" host behind a router both reach it when inbound is allowed and neither
  does by default; pausing removes the proxy entry; a changed prefix keeps the old config working
  through NAT66; a proxy entry that isn't ours survives; `tunnel down` leaves none of ours. The
  existing NAT44 and NAT66 checks still pass.
- **Unit tests:** address computation, prefix choice and the 5-minute rule, the rendered ruleset, the
  settings snapshot, the unchanged fingerprint, events, and the doctor.
- **Migration:** a `storetest` fixture and the pinned hash.
- **By hand, on the reference platform:** a phone on a mobile network sees its own global address,
  prefers IPv6, and is reachable only when allowed.

## Calls made while writing this

- Inbound from the LAN is blocked by default too, not only from the internet. LAN devices can't open
  connections to clients today, and this keeps it so.
- Turning the setting on or off isn't on safe apply: the private addresses keep working either way.
- Eight former prefixes are kept. A client whose config is older than that loses IPv6 until it
  imports a new one.

## Left to the builder

Names of columns, API fields, and Go types; the CLI's exact spelling for the per-client switch; UI
layout within the existing pages. A new ADR records the decision, and docs/PLAN.md (§3, §5.2, §5.3,
§16), docs/REQUIREMENTS.md, docs/MANUAL_CHECKLIST.md, CLAUDE.md, the changelog, and a user guide are
updated with the code.
