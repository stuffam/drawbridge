-- Schema version 12: global IPv6 for clients
-- (docs/superpowers/specs/2026-12-23-global-ipv6-design.md).
--
-- global_ipv6 is the switch, off by default. global_ipv6_tag is the random 32-bit number in
-- every client's global address, 0 until the feature is first turned on. global_ipv6_prefixes
-- is a JSON array of the uplink's /64 prefixes, the current one first and former ones after it,
-- which stay in use so that configs that have their addresses keep working. A client's global
-- addresses are computed from these and its IPv4 address, never stored.
--
-- inbound_ipv6 lets connections that the client didn't start reach its global address. It is
-- off for every client, and belongs to the client's row, so a later client that reuses a
-- deleted one's addresses doesn't inherit it.

ALTER TABLE server ADD COLUMN global_ipv6 INTEGER NOT NULL DEFAULT 0;
ALTER TABLE server ADD COLUMN global_ipv6_tag INTEGER NOT NULL DEFAULT 0;
ALTER TABLE server ADD COLUMN global_ipv6_prefixes TEXT NOT NULL DEFAULT '[]';
ALTER TABLE clients ADD COLUMN inbound_ipv6 INTEGER NOT NULL DEFAULT 0;
