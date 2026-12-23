# AGENTS.md

Guidance for coding agents (including Antigravity) working in this repository. Keep this file
under 24 KB so Antigravity loads it in full without truncation. For the full empirical lab log
(environment probes, AdGuard Home wire details, dpkg/mike/Zensical findings), see "Verified facts,
worth not re-deriving" in `CLAUDE.md`.

## What Drawbridge Is and Current Status

Drawbridge is a self-hosted web manager for an in-kernel WireGuard VPN server, installed natively
as a `.deb` (no Docker) on Debian-family Linux with systemd for arm64 and amd64. It supports full
dual-stack IPv4/IPv6, manages clients, server settings, and DNS, and is tested on a Raspberry Pi 5
running Debian 13 (reference platform). `wg-easy` is the feature reference; no code is shared.

- **Stack:** Pure Go (`CGO_ENABLED=0`, Go 1.26+ minimum in `go.mod`, CI on Go 1.27.x), SQLite
  (`modernc.org/sqlite`, WAL mode), `wgctrl`, `vishvananda/netlink`, nftables (`nft -f`), embedded
  Svelte 5 + SvelteKit 3 (`adapter-static` 4) + TypeScript + Tailwind 4 + uPlot + `qrcode` (Node
  24 / npm 11), `nfpm` packaging, Zensical + `mike` user docs.
- **Shipped (M0–M4, `v0.1.0` released 2026-10-14):**
  - Tunnel (`drawbridge-tunnel.service`, `tunnel up|down`) and daemon (`drawbridge.service`,
    reconciler + 30 s drift loop).
  - CLI over Unix control socket: `server`, `client`, `apply`, `events`, `doctor`, `backup`,
    `tls`, `admin`, `version`.
  - Authenticated JSON API over HTTPS on TCP 51821 (`internal/api/openapi.json`), SSE stream
    (`GET /api/stream`), read-only API tokens (for dashboards such as Homepage), TOTP 2FA with
    recovery codes, and custom TLS certificate upload.
  - Web UI: setup wizard (live DNS probe), login, dashboard (health banner), clients (QR, `.conf`,
    key rotation, outdated badge, sessions, DNS log), per-client/total uPlot charts (1 m in-memory
    to 90 d stored), filtered log with CSV export, settings (60 s safe-apply rollback bar, server
    key rotation), System page (diagnostics, encrypted backup, snapshot list, TLS cert), Account
    page, Help icon, and post-upgrade reload bar (`NewVersionBar`).
  - Unreleased: global IPv6 for clients (D14, off by default): public addresses from the LAN's /64
    by proxy NDP, inbound blocked per client.
  - Optional AdGuard Home integration (REST client, name sync, per-client query log).
  - Operations & releases: 14-check `doctor`, encrypted backups + nightly/pre-migration snapshots,
    schema upgrade matrix (`storetest` schemas 1–12 + `make test-upgrade`), state-preserving
    `.deb` maintainer scripts (`make test-packaging`), reproducible GitHub release pipeline
    (`release.yml`, SBOMs, `SHA256SUMS`, `scripts/install.sh`), and versioned docs at
    <https://stuffam.github.io/drawbridge/>.
- **Remaining (`docs/PLAN.md` §14):** M5 router setup guide and remaining real-hardware checks in
  `docs/MANUAL_CHECKLIST.md`; M6 extras (one-time links, client expiry/timed pause, per-client
  access policies, a routed IPv6 /64, routed IPv4, ACME DNS-01, AdGuard Home per-client
  ad-blocking & DNS rewrites, Pi-hole v6).

## Before Writing Code

1. Read `docs/PLAN.md` first — it is the target spec, **not** what is built. Verify in code.
2. Read relevant ADRs in `docs/adr/` (D1–D14, indexed in `docs/adr/README.md`).
3. Check `docs/MANUAL_CHECKLIST.md` for what actually ran on hardware (`[UNVERIFIED]`,
   `[VERIFIED …]`, `[NEXT]`), and keep its tags current when changing behavior a step covers.
4. Update `docs/PLAN.md` (§3, §16) in the same PR when decisions change: reversals add a
   superseding ADR; refinements add a dated "Amended" note to the existing ADR. Update both
   `CLAUDE.md` and `AGENTS.md` when commands, conventions, or invariants change.
5. Never claim a behavior was observed on real hardware if only tested in a fake/container setup.

## Commands and Local Development

Use the `Makefile` (`make help` lists all targets). First lint/spell/package run installs pinned
Go tools (`golangci-lint`, `nfpm`, `misspell`, `cyclonedx-gomod`, `govulncheck`) into `./bin`.

```bash
make check              # lint (Go, web, shell, spelling), tests (Go + web), govulncheck
make test-go            # Go tests with -race, plus TestWriteBudget without -race
make test-web           # web unit tests (Vitest)
make test-e2e           # Playwright Chromium against `drawbridge serve --backend fake`
make lint               # golangci-lint, Prettier/ESLint/svelte-check, shellcheck, misspell
make spell              # U.S. English check on every tracked and untracked text file
make fmt                # format Go (golangci-lint fmt) and web (Prettier)
make vuln               # reachable Go dependency vulnerabilities (needs network)
make web                # build web app and copy into internal/webui/dist/
make build              # build local binary into dist/drawbridge
make deb                # build web app + arm64/amd64 binaries and .deb packages into dist/
make version            # print version string for current HEAD
make release-files      # build packages, SBOMs, install.sh, SHA256SUMS in dist/release/
make test-release       # test release helper scripts (git; dpkg-deb for part)
make test-install       # test scripts/install.sh against a fake release page (Debian dpkg)
make test-integration   # kernel WireGuard tests in netns (root; without it, see CLAUDE.md)
make test-upgrade       # upgrade test from older commits in test/integration/upgrade-from.txt
make test-packaging     # real dpkg + fake systemctl (throwaway Debian container only)
make docs               # docs unit tests, strict Zensical build into site/, list depth check
make docs-serve         # preview docs site at http://localhost:8000
make diagrams           # regenerate docs/diagrams/stack.svg from docs/diagrams/stack.py
```

Single tests and local dev (`--backend fake` runs without root or WireGuard):

```bash
go test ./internal/api -run TestAppFallsBackToShell -v
cd web && npx vitest run src/lib/version.spec.ts

# Local server + Vite dev proxy (run `make web` first to serve embedded UI on :51821)
make web && go run ./cmd/drawbridge serve --backend fake --db /tmp/db.sqlite \
  --secret-key /tmp/secret.key --control /tmp/control.sock --listen 127.0.0.1:51821
cd web && npm run dev   # Vite on :5173 proxying /api and /healthz to https://127.0.0.1:51821
go run ./cmd/drawbridge admin setup-token --control /tmp/control.sock
```

Packaging tests in a throwaway Debian container (requires `DRAWBRIDGE_PACKAGING_TEST=1` and
refuses to run on a host that already has Drawbridge installed):

```bash
docker run --rm -v "$PWD":/work:ro -e DRAWBRIDGE_PACKAGING_TEST=1 debian:13-slim \
  /work/test/packaging/test.sh
```

**Tooling footguns:**

- **Never run `go test ./...`:** it picks up a Go package in `web/node_modules` (`flatted`). Use
  `./cmd/... ./internal/...` or `make test-go`.
- **Never run bare `go build ./cmd/...`:** it drops `./drawbridge` at the repo root. Use
  `make build` or `-o`.
- **Node 24 / npm 11:** npm 10.9.7 (Node 22) fails `npm install` in `web/` (`edgesOut`). On Node
  22 pass `NPM="npx -y npm@11"` to `make`.
- **Go 1.27 `gofmt`:** `go.mod` pins `go 1.26.0` (no `toolchain` line; `golangci-lint` v2.14.0 is
  built on Go 1.26.8), while CI lints on Go 1.27.x whose `gofmt` aligns ragged map literals
  differently. Prefer slices of structs over ragged map literals, or check with Go 1.27 `gofmt`.
- **Raspberry Pi 5 host:** `-race` fails (47-bit VA ThreadSanitizer limit); run
  `go test ./cmd/... ./internal/...` without `-race`, and run Playwright via
  `mcr.microsoft.com/playwright:v1.63.0-noble`.
- **ShellCheck in CI:** `ubuntu-24.04` runs ShellCheck 0.9.0 (stricter SC2015 than 0.11).
- **Docs venv:** `make docs` builds `.venv-docs` from `requirements-docs.txt` (Python 3.10+;
  override with `PYTHON=python3.13`).

## Architecture and Codebase Map

- `cmd/drawbridge/` — Single binary: `main.go`, `serve.go`, `tunnel.go`, `server_cmd.go`,
  `client_cmd.go`, `apply_cmd.go`, `doctor_cmd.go`, `backup_cmd.go`, `tls_cmd.go`, `admin_cmd.go`.
- `internal/` — Core Go packages:
  - `model/` — Domain types and strict validation (`net/netip`, range checks).
  - `store/` — SQLite store + append-only `migrations/` (`0001`–`0012`) + `storetest/` (test-only
    historical schema builders and upgrade verifiers).
  - `keys/` — WireGuard keys and at-rest secret sealing; `ipam/` — IPv4/IPv6 client allocation.
  - `wg/` — Kernel WireGuard (`wgctrl` + `netlink`) and fake (`--backend fake`).
  - `firewall/` — Renders and atomically applies `table inet drawbridge` (`nft -f`); golden in
    `testdata/`.
  - `reconcile/` — Serialized, idempotent DB-to-kernel reconciler (`Sync`) + drift detection.
  - `service/` — Business logic: `service.go` (clients/settings), `auth.go`, `totp.go`,
    `safeapply.go`, `events.go`, `eventbus.go`, `conntrack.go`, `traffic.go`, `adguardsync.go`,
    `dnslog.go`, diagnostics.
  - `api/` — HTTPS JSON API (`api.go` `routes` table, `openapi.json`, `middleware.go`,
    `stream.go`, `tokens.go`) and SPA fallback; `control/` — Unix socket RPC; `views/` — shared
    JSON shapes.
  - `auth/` — Argon2id hashing, SHA-256 tokens, login rate limiter, TOTP & recovery codes.
  - `lan/` — Uplink on-link LAN detection and admin allowlist; `tlscert/` — self-signed cert,
    live `GetCertificate` `Store`, and `tlscerttest/`.
  - `clientconf/` — `.conf` rendering, `Fingerprint`, terminal QR (`rsc.io/qr`).
  - `diag/` — 14 health checks behind `diag.Host` (`fs.FS` + hooks, testable via `fstest.MapFS`;
    unreadable probes skip, never fail).
  - `adguard/` — AdGuard Home REST client + `adguardtest/` realistic fake (always use in tests).
  - `backup/` — Chunked XChaCha20-Poly1305 + Argon2id encrypted backup & atomic `Restore`;
    `snapshot/` — nightly/pre-migration SQLite snapshot naming, listing, pruning.
  - `journal/` — Native journald socket logger (`DRAWBRIDGE_<KEY>` fields); `webui/` — `go:embed`
    for `internal/webui/dist/`; `sdnotify/` — systemd readiness; `version/` — version + `DocsURL`.
- `web/` — Svelte 5 + SvelteKit 3 SPA; config in `web/vite.config.ts` (no `svelte.config.js`).
  `src/routes/(auth)/` (setup, login), `src/routes/(app)/` (session-guarded via `+layout.ts`,
  which retries dropped reads with `retry.ts`), `+error.svelte` (cause from `hooks.client.ts`),
  `src/lib/` (`api.ts`, `format.ts`, `*.svelte.ts`, `components/`, `*.spec.ts`), `e2e/`
  (Playwright against `serve --backend fake` on port 51899).
- `packaging/` — systemd units, `nfpm.yaml`, `deb/{postinst,prerm,postrm}`, `sysusers/`,
  `sysctl/`, `modules-load/`, `networkmanager/`, `libexec/accept-ra`.
- `scripts/` — `install.sh`, `release-{check,notes,verify,install-url}.sh`,
  `changelog-release.sh`, `docs-version.sh`.
- `test/` — `integration/` (tag `integration`, `preflight.sh`, `upgrade.sh`, `upgrade-from.txt`),
  `packaging/`, `release/`, `install/`, `docs/` (`check_lists.py`, `test_references.py`,
  `test_diagrams.py`).
- `docs/` — Contributor docs (`PLAN.md`, `REQUIREMENTS.md`, `MANUAL_CHECKLIST.md`, `releasing.md`,
  `adr/`, `agents/`, `diagrams/stack.py`) and end-user site (`docs/user_docs/`, built via
  `zensical.toml` and `.github/workflows/docs.yml`).

## Hard Invariants (Do Not Break)

### State, Kernel, and Privileges

- **DB is source of truth; kernel state is derived.** Mutations go: `validate → DB tx → reconcile
  → event`. Only `internal/reconcile` mutates kernel state (`wgctrl`, netlink, `nft`); `diag` and
  drift checks are read-only.
- **Only `tunnel up` creates `wg0`.** `reconcile.Sync` leaves a missing interface alone so the
  daemon never restarts a tunnel the admin stopped (ADR 0008).
- **CLI talks only via the control socket.** It never opens the live DB (owned by `drawbridge`),
  except root-only `backup restore` with the daemon stopped.
- **Live changes never disrupt other peers.** Diff/update peers in place (`ReplaceAllowedIPs`);
  never recreate `wg0` (server key rotation is the sole deliberate exception).
- **No root at runtime, no shells, no hooks.** Both units run as `drawbridge` with `CAP_NET_ADMIN`
  only. Root host setup lives in `packaging/deb/postinst`. Only external binary is `nft` via argv
  (`-f`, `-j list`), never a shell. Never add `PostUp`/`PostDown` or arbitrary command hooks.
- **VPN is independent of the UI.** `drawbridge-tunnel.service` brings up the tunnel from the DB
  at boot; stopping or crashing `drawbridge.service` keeps the VPN up.
- **Own only `table inet drawbridge`.** Never `flush ruleset` or touch other tables; put only
  restrictive rules and NAT in Drawbridge's table (`fwd` is a reserved nftables keyword).
- **Global IPv6 fails closed.** No proxy NDP entry without the firewall and the pool's route on
  `wg0`; touch only entries with our tag (`ipam.HasGlobalTag`); never add a pool to the admin
  allowlist (a former prefix may be a stranger's); only the daemon adopts a prefix. While it has
  never been on, the ruleset and config fingerprints must not change. Limit: a table something
  else flushes leaves clients unfiltered until the daemon's next run (30 s; never if it's stopped).
- **IPv4 and IPv6 stay in lockstep.** Build and test every networking feature for both families.
- **Never default listening ports to common ports** (53, 80, 443, 3000), including dev/test
  fixtures. Drawbridge uses UDP 51820 and TCP 51821 (exception: `make docs-serve` loopback 8000).

### Security, Auth, and Secrets

- **Admin UI is LAN + VPN only (D11).** Enforced independently by `internal/api` (403) and
  nftables `input` drop on TCP 51821 via `lan.Allowlist` + `admin_allowed` (private ranges,
  `100.64.0.0/10`, or `fc00::/7` only). Use TCP peer IP only; never trust `X-Forwarded-For` or
  recommend a same-host reverse proxy.
- **Free text never enters rendered files.** Keep client names/notes out of nftables and WireGuard
  configs; parse/validate keys, CIDRs, ports, and MTUs before rendering.
- **Secrets stay secret.** Encrypt private keys, PSKs, and setup token at rest (`*_enc`); store
  session/API tokens as SHA-256 hashes (API token shown once); omit secrets from views, events,
  logs, and 500s (exception: setup token logged to journal until admin exists).
- **DB is 0600 regardless of umask.** `store.Open` (`makePrivate`) tightens the DB, `-wal`, and
  `-shm` before SQLite opens them.
- **API tokens are read-only and closed by default.** Only GET routes in `tokenReadable`
  (`internal/api/tokens.go`: status, clients, traffic) accept them — never configs, DNS logs,
  events, stream, settings, integrations, System routes, or `/api/auth`. A token-bearing request
  stays token-scoped even with a session cookie. Last-use updates at most hourly
  (`TestWriteBudget`); creation requires password confirmation.
- **TOTP 2FA is single-use and strictly rate-limited.** Clear limiter failures only after **both**
  password and code pass (`LoginWithCode`, `confirmFactors`). `Store.UseTOTPStep` advances
  `totp_last_step` atomically. Recovery codes are hashed and deleted in the verifying transaction.
  Wrong password/code in a logged-in session returns **400**, never 401.
- **Saved integration passwords go only to their saved URL and username.** Any request changing
  either must bring its own password (`accountFor`, `internal/service/adguard.go`).
- **Uploaded TLS certs are never silently replaced; keys stay hidden.** `tlscert.Store` serves
  `tls/uploaded.pem` (0600) even when expired; unreadable files fall back to self-signed without
  deletion. Cert and key are excluded from backups; web install requires password confirmation.
- **Backups are always encrypted; restore is CLI root-only.** `backup.Write` rejects passphrases
  under 12 chars. `backup restore` decrypts to a temp file, validates schema/integrity/key before
  swapping, keeps timestamped originals, and rolls back on failure. Snapshots are never
  downloadable via web UI.

### API, Web UI, Monitoring, and Safe Operations

- **API and `openapi.json` must agree.** Register routes only in `routes` in `internal/api/api.go`
  (tested). Non-setup/login routes require auth; mutations require `X-Drawbridge` CSRF header.
- **Strict CSP.** `script-src` allows `'self'` and the bootstrap hash only; never `'unsafe-inline'`
  or `'unsafe-eval'`.
- **Web app rules:** talk to server only through `web/src/lib/api.ts`; use `resolve()` with route
  groups (`resolve('/(app)/clients/[id]', { id })`); import via `#lib/...` with `.js` extensions
  (`#lib/api.js`, SvelteKit 3 removed `$lib`); never use `toLocaleString` — use `format.ts`
  (24-hour clock, `9 Sep`); Title Case headings/buttons (lowercase `a`/`an`/`the` mid-heading);
  `white-space: nowrap` instead of NBSPs; wait for server confirmation on mutations (optimistic
  only for UI-only state); paginate / "Load Older" past ~50 rows (no virtualization); WCAG 2 AA
  (>4.5 contrast).
- **Every mutation records an event.** Call `service.record` with the context actor; it also logs
  to journald, so do not double-log.
- **No HTTP write timeout (SSE).** Long-lived handlers set per-write deadlines
  (`http.ResponseController`) and exit on `Options.Shutdown`; `freshConns` closes idle pre-request
  conns on shutdown.
- **Protect SD cards.** Buffer 5 s polls and open-session byte counters in memory; flush once per
  raw interval (1 min) in one transaction. Never write DB on every poll; keep `TestWriteBudget`
  passing.
- **Safe apply for lockout-risk settings.** `needsConfirmation` (`internal/service/safeapply.go`)
  holds risky changes (listen port, removing `admin_allowed`, server key rotation) in
  `pending_apply` atomically (`store.UpdateSettingsWith`) with 60 s rollback. Add any new
  `model.Settings` field to `settingsSnapshot` (`TestSnapshotCarriesEveryField`). Never include
  the server private key in `settingsChanges`.
- **Computed `config_outdated` fingerprint.** `clientconf.Fingerprint` hashes the config with
  public key in place of private key (`TestFingerprintIsTheHashOfAKnownText`). Changing config
  rendering flips fingerprints and must be deliberate and noted in release notes.

### AdGuard Home

- Optional at runtime: VPN management works when down; name sync retries in the background.
- **Never retry a 401 on a timer:** 5 failures block the daemon IP for 15 min. Check
  `refusedLogin.has` before background calls.
- Name sync touches only Drawbridge-managed clients (or adopts one with a client's exact name, both
  its VPN addresses, and nothing but its own global ones), sets
  `use_global_settings: true` and `use_global_blocked_services: true` on add (else clients bypass
  ad-blocking), and resends all fields on `/update` (full replacement). Test with `adguardtest`.

### Migrations, Packaging, and Releases

- **Append-only migrations with fixtures.** Never edit/renumber/delete shipped migrations. Every
  new migration needs sequential numbering, a `storetest` fixture + verifier, its hash in
  `released`, and (on release) its tag in `test/integration/upgrade-from.txt`.
- **Pre-migration snapshot is mandatory.** `store.Open` with `WithMigrationSnapshots` must error
  (never warn) if snapshotting a populated DB fails.
- **Newer DB schemas are read-only.** `serve` checks `Store.NewerSchema` and exits `78`
  (`RestartPreventExitStatus=78`); `tunnel up|down` warn and continue (read-only). Any new writer
  must check `NewerSchema` first.
- **Maintainer scripts decide on unit state, never `$2`** (except empty `$2` = first install or
  post-purge). On upgrade/downgrade/reinstall, `postinst` leaves disabled units alone, starts
  (never restarts) an enabled tunnel, restarts an enabled daemon, and never fails dpkg if the
  daemon fails to start. Keep `test/packaging/test.sh` passing.
- **Reproducible packages and immutable releases.** Never embed build wall-clock time or host info
  (`SOURCE_DATE_EPOCH`, commit-based SvelteKit version name so `NewVersionBar` still detects
  upgrades, `-noserial -notimestamp` SBOMs). Never move tags or replace published assets. Name
  release assets with bare versions (`1.0.0-rc.1`), never `~` (GitHub rewrites `~` to `.`). Keep
  `scripts/install.sh` downgrade-safe and checksum-verified before `apt`.

## Conventions and Testing Rules

- **U.S. English only** across all code, comments, docs, UI, logs, and commits (`make spell` runs
  `misspell -locale US -error` on every tracked/untracked text file — never even quote British
  spellings).
- **Public repo hygiene:** Use "the admin," "the maintainer," "the host" ("you" in web UI and user
  guides). No personal names, real FQDNs, home LAN subnets, Tailscale/public IPs, or router
  models; use `192.0.2.0/24`, `2001:db8::/32`, `192.168.4.0/22`, `100.64.10.0/24`, `example.com`,
  and prefix + ellipsis for example secrets (`dbt_…`).
- **Versions & license:** Prefix Drawbridge versions with lowercase `v` in prose, tags, and
  `CHANGELOG.md` (`v0.1.0`); bare only in `.deb` metadata, build constant, OpenAPI `info.version`,
  and release filenames. Apache-2.0 (`LICENSE`); no per-file headers. "WireGuard" is descriptive
  only, never in the product name.
- **Dependencies & formatting:** Pure Go (`CGO_ENABLED=0`), minimal deps (new deps need explicit
  PR justification). Format with `gofmt`/`goimports` and Prettier; wrap Markdown at 100 columns.
- **Docs split & Markdown parity:**
  - `docs/user_docs/` is end-user only: never name repo paths or link outside `docs/user_docs/`.
    Use `version.DocsURL("guides/<page>/")` in Go, `docsUrl` (`GET /api/version`) in web, and
    `.../latest/guides/<page>/` in README and maintainer scripts.
  - User docs use YAML front matter (no `# Title`) and Python-Markdown list rules (4-space nested
    lists, 4 spaces/level for paragraphs/fences inside list items, blank lines before lists and
    after nested blocks). Always run `make docs`.
  - Never hand-edit `docs/diagrams/stack.svg`; edit `docs/diagrams/stack.py` and run
    `make diagrams`.
- **Testing & CI rules:**
  - Test observable effects (kernel/API/UI), not only DB rows or rendered text.
  - Browser tests freezing the service clock must start at real time (12 h session cookie jar).
  - Unset `JOURNAL_STREAM` when capturing child stderr (CI sets it on `ubuntu-24.04`).
  - Pin `ubuntu-24.04` in workflows (never `ubuntu-latest`); never attach a self-hosted runner
    while the repo is public.
  - For UI reviews, run `.claude/skills/web-design-guidelines/SKILL.md` with Drawbridge's web
    rules above taking precedence.

## Agent Workflows and Deep References

- **Issues & triage:** GitHub Issues on `stuffam/drawbridge` via `gh` CLI. See
  `docs/agents/issue-tracker.md` and `docs/agents/triage-labels.md` (`needs-triage`, `needs-info`,
  `ready-for-agent`, `ready-for-human`, `wontfix`).
- **Domain docs:** Single-context repo (`docs/adr/`, optional `CONTEXT.md`). See
  `docs/agents/domain.md`.
- **Deep references:** `CLAUDE.md` (full verified-facts lab log), `docs/PLAN.md` (spec & roadmap),
  `docs/adr/README.md` (ADRs D1–D14), `docs/REQUIREMENTS.md` (host/network prerequisites),
  `docs/MANUAL_CHECKLIST.md` (real-hardware verification), `docs/releasing.md` (release process).
