# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this
repository.

## What this is

Drawbridge is a self-hosted web manager for a WireGuard VPN server. It installs natively (a
`.deb`, no Docker) on Debian-family Linux with systemd, for arm64 and amd64, and it manages:

- Clients: add, remove, pause, and view their logs.
- Server settings: FQDN, addresses, and MTU.
- DNS.

It supports both IPv4 and IPv6. wg-easy is the feature reference; none of its code is used.

**Status: M0–M4 are built (the session tracker and traffic history shipped ahead of the rest of
M4, 2026-09-26–28, and the AdGuard Home integration finished it, 2026-10-03), and
`drawbridge doctor` from M5 followed (2026-09-29). Nearly
every check in docs/MANUAL_CHECKLIST.md has passed on the reference platform (a Raspberry Pi 5
running Debian 13); what's left there needs a laptop, a second Tailscale device, or a few days of
traffic history.
docs/REQUIREMENTS.md lists what a host and network need, and the known roadblocks on other
setups.** What exists:

- The tunnel: `drawbridge tunnel up|down`, run by `drawbridge-tunnel.service`.
- The daemon's reconciler and drift loop, and its connection tracker
  (`internal/service/conntrack.go`, docs/PLAN.md §6.4): `connected`/`disconnected`/`roamed`
  events and a `client_sessions` table, built ahead of the rest of M4.
- The traffic-history sampler and rollup/retention job (`internal/service/traffic.go`,
  `internal/store/traffic.go`, docs/PLAN.md §6.4), storing and pruning per-client RX/TX history
  server-side; the API routes that read it and a client's session history
  (`GET /api/clients/{id}/traffic`, `GET /api/traffic`, `GET /api/clients/{id}/sessions`); and
  the uPlot charts and session-history list that use them, on the dashboard and a client's
  detail page. The charts' ranges run from 1 minute to 90 days; the 1-minute range is served
  from the last two minutes of 5 s polls kept in memory (never written to the database), because
  the stored buckets are a minute wide. A Charts page (the chart-line icon in the header, from
  `GET /api/traffic/clients`) draws Received, Sent, and cumulative charts with a line per
  client, and the dashboard and a client's page chart the total or the client's own. One range
  choice covers every chart (`web/src/lib/range.svelte.ts`). The log viewer filters by category,
  event, client, and time, and exports the matching events as CSV. Under systemd every event is
  also a journal entry whose parts are fields (`DRAWBRIDGE_EVENT`, `DRAWBRIDGE_CLIENT`, and so
  on; `internal/journal`). A write-budget test keeps the database
  within what an SD card can take. The dashboard, client pages, and log get their status and
  new events from a Server-Sent Events stream (`GET /api/stream`, `internal/api/stream.go`,
  `web/src/lib/live.svelte.ts`), and poll only when it can't be had. Also ahead of the rest of M4
  (AdGuard Home integration: the API client `internal/adguard`, the connection saved and tested
  from Settings, client name sync, `internal/service/adguardsync.go`, and a client's DNS log,
  `internal/service/dnslog.go`, are all built).
- The CLI, which talks to the daemon over the control socket:
  `server show|set|rotate-key|confirm|revert`,
  `client list|add|show|pause|resume|rename|delete|config|qr|rotate-keys|inbound`, `events`,
  `doctor`, `tls show|install|reset`, and
  `admin setup-token|create|reset-password|disable-2fa`.
- `drawbridge doctor`, the first slice of M5 (2026-09-29): 14 host and network checks (the
  fourteenth, Global IPv6, is a skip while that setting is off), each with a fix hint, run by the
  daemon (`internal/diag`) and printed by the CLI. Exit status 1 when any check fails, 0 otherwise.
  The System page (the pulse icon in the header, `GET /api/system/health`) shows the same checks.
  The dashboard raises the ones that warn or fail in a banner that links to the System page
  (2026-10-04): it asks when it opens, every five minutes while it's showing, and when the settings
  change, and it leaves out the tunnel check and an unset endpoint, which the dashboard already says
  itself from fresher data. The comparison of the endpoint's A record with the current public IPv4
  address isn't built (docs/PLAN.md §16).
- `drawbridge backup create|restore` (2026-10-03), the second slice of M5: one file with a
  consistent snapshot of the database and the secret key, encrypted with a required passphrase
  (`internal/backup`, docs/user_docs/guides/backup-restore.md). `create` goes through the daemon;
  `restore` is root-only with the daemon stopped, checks everything before it changes anything, and
  keeps what it replaces. The host also keeps snapshots of the database alone (`internal/snapshot`,
  in `backups/` beside it): a nightly one, and one before a migration, which `restore` takes too.
  The System page makes the same file (it takes the password again and the passphrase twice) and
  lists the snapshots, which it never offers for download.
- Outdated-config tracking and client key rotation (2026-10-04), the third slice of M5. Handing
  out a client's config (a download, a QR code, `client config`) stores its fingerprint
  (`clientconf.Fingerprint`, docs/PLAN.md §6.1); a client whose current fingerprint differs is
  flagged `config_outdated` in the list, on its page, in the dashboard's Outdated count, and in
  `client list`. `client rotate-keys` (and `POST /api/clients/{id}/rotate-keys`, and a button on
  the client's page) gives a client new keys, which cuts the old config off at once.
- Safe apply (2026-10-04), the fourth slice of M5 (docs/PLAN.md §4.3). A settings change that could
  cut the admin off (the listen port, removing an admin-UI source, rotating the server's key) is
  applied at once from the web UI and undone after 60 s unless it's kept, by a bar on every page
  (**Keep Changes** / **Undo Now**). The held change is in the database (`pending_apply`), so a
  restart or a reboot undoes it too. `drawbridge server set --safe`, `server confirm`, and
  `server revert` do the same from the CLI, which otherwise applies at once; `drawbridge apply
  [--dry-run]` reconciles once and lists what changed (or would).
- Rotating the server's key (2026-10-04), the fifth slice of M5 (docs/PLAN.md §6.2).
  `drawbridge server rotate-key [--safe] [--yes]`, `POST /api/server/rotate-key`, and a **Rotate
  the Key…** button in Settings give the server a new key pair. Every client's config holds the
  old public key, so every client stops until it has its new config (the ones that were handed a
  config show as outdated). The web UI always puts it on safe apply, because the admin on the VPN
  is cut off by it.
- Your own TLS certificate (2026-10-04), the sixth slice of M5 (docs/PLAN.md §6.6,
  docs/user_docs/guides/tls-certificate.md). `drawbridge tls install --cert FILE --key FILE`, `PUT
  /api/system/certificate`, and the System page's **Web UI Certificate** card serve a certificate
  the admin brings instead of the self-signed one, checked first (`tlscert.Parse`) and used by the
  next connection with no restart (`tlscert.Store` is the TLS config's `GetCertificate`). `tls
  reset` and `DELETE` go back. The web path asks for the password again.
- TOTP two-factor authentication (2026-10-04), the seventh slice of M5 (docs/PLAN.md §6.5,
  docs/user_docs/guides/two-factor.md). The Account page's **Two-Factor Authentication** section
  turns it on (the password again, a QR code, and the first code from the admin's app), shows ten
  single-use recovery codes once, makes new ones, and turns it off (`POST
  /api/auth/totp/enroll|verify|disable| recovery-codes`, `internal/service/totp.go`,
  `internal/auth/totp.go`, `internal/store/totp.go`). With it on, `POST /api/auth/login` answers a
  right password and no code with a 401 whose error code is `totp_required`, and the login page asks
  for the code in a second step. `drawbridge admin disable-2fa` is the way back for an admin who
  lost the app and the codes.
- The upgrade matrix (2026-10-04), the eighth slice of M5 (docs/PLAN.md §12). Its data half runs in
  `go test`: a database as each schema from 1 to 12 left it, for a used host and one never set up
  (`internal/store/storetest`), is opened by this build and restored from an old backup and an old
  snapshot (`TestUpgradeFromEverySchema`, `TestRestoreFromEverySchema`). Its tunnel half, `make
  test-upgrade`, sets a host up with a real older binary built from each ref in
  `test/integration/upgrade-from.txt`, with a client connected, and swaps in this build the way the
  package does. It found that two processes opening an old database at once failed; `store.Open`
  now re-reads the version inside each migration's transaction. The same slice settled downgrades:
  an older build reads a newer database and never writes it, so the daemon refuses to start on one
  and the tunnel unit carries on (docs/PLAN.md §11).
- The package scripts keep an admin's choices (2026-10-04), the ninth slice of M5 (docs/PLAN.md
  §11). `postinst` enables the units only on a first install and otherwise goes by their state:
  a unit that isn't enabled is left alone, an enabled one has the tunnel started (never
  restarted) and the daemon restarted, so an admin's `systemctl disable` survives an upgrade.
  `remove` stops the units and leaves them enabled, `purge` deletes their links, and a daemon
  that won't restart no longer fails `postinst`. `make test-packaging` runs the real scripts
  through real `dpkg` against a fake `systemctl`.
- The documentation site (2026-10-04, docs/adr/0013-docs-site-zensical.md): `docs/user_docs/` is
  published at https://stuffam.github.io/drawbridge/, built by Zensical (`zensical.toml`) in
  `.github/workflows/docs.yml`, with a home page (`index.md`), a getting-started page, and a nav of
  guides. The rest of `docs/` is for contributors and isn't published. `make docs` builds it
  strictly and checks that every list on every page has the depth GitHub gives it
  (`test/docs/check_lists.py`). It is versioned with mike (2026-10-09, the amendment to that ADR).
  `docs.yml`'s `publish` job commits to the `gh-pages` branch, which is the Pages source: `dev` when
  `main` changes, and a version for each released minor, with `latest` on the highest version, when
  a release is published. `scripts/docs-version.sh` decides a release's version and whether `latest`
  moves. The getting-started page (`docs/user_docs/getting-started.md`, 2026-10-04, rewritten for a
  release's package on 2026-10-09) covers what to have first, downloading and installing a release's
  package (by hand, or with `install.sh`), first-run setup, the doctor, and a first client;
  upgrading and removing are guides beside it, and so is a troubleshooting guide. Left in M5: router
  setup.
- The release pipeline (2026-10-05, the tenth slice of M5, docs/PLAN.md §11.1): a `vX.Y.Z` tag on
  `main` starts `.github/workflows/release.yml`, which checks the tag (`scripts/release-check.sh`),
  runs every CI job on it (`ci.yml` has a `workflow_call` trigger), builds both packages with
  their SBOMs and `SHA256SUMS` (`make release-files`), builds the packages again on another
  machine (they must match byte for byte), and drafts a GitHub release with build provenance and
  the notes from `CHANGELOG.md`. The maintainer installs the draft's own files on real hardware
  and publishes it. `scripts/install.sh` installs the latest release after checking its checksum.
  The scripts have tests (`make test-release`, `make test-install`, CI's "Release scripts" job).
  v0.1.0-rc.1 was tagged (2026-10-07) and never published, because GitHub renames a `~` in an
  asset's name. v0.1.0-rc.2 is the first release candidate, a pre-release published 2026-10-08
  after its files were tried on two Raspberry Pis. v0.1.0, the first release, was published
  2026-10-14, after its own files were tried on a Raspberry Pi and an amd64 virtual server (§11.1,
  docs/MANUAL_CHECKLIST.md §20).
- Global IPv6 for clients (2026-12-23, ahead of the rest of M6,
  docs/adr/0014-global-ipv6-ndp-proxy.md, docs/PLAN.md §5.2, docs/user_docs/guides/global-ipv6.md):
  each client gets a public IPv6 address borrowed from the LAN's /64, and the host answers neighbor
  discovery for it (proxy NDP). One setting, off by default (`server set --global-ipv6=true|false`,
  a checkbox in Settings), and a switch for each client that lets connections in (`client inbound
  NAME allow|block`, a checkbox on its page). The addresses are computed from a stored prefix, a
  random tag, and the client's host number (`internal/model/global.go`, `internal/ipam/global.go`);
  the reconciler applies them; and the daemon follows a new prefix after 5 minutes
  (`internal/service/globalipv6.go`, `serve --global-prefix-settle`) and keeps up to 8 former ones
  working through NAT66. Schema 12. It has run in the kernel tests, and not yet with a real client
  or router. A routed /64 isn't built.
- The authenticated JSON API over HTTPS on port 51821 (`internal/api/openapi.json`): first-run
  setup, sessions, server settings, clients, and the event log, reachable only from the LAN and
  the VPN. A dashboard that can't log in (Homepage) reads the status with a read-only API token,
  made on the Account page (docs/user_docs/guides/api-tokens.md).
- The web UI: setup (account, endpoint, and a DNS step that checks whether the host answers DNS
  on the VPN addresses), login, dashboard, clients (QR codes and downloads), settings (DNS
  included), logs, and account, a **Help** icon in the header that opens the guides for this build,
  and a bar that offers a reload when the daemon under an open page has been upgraded.
- Kernel integration tests, and browser end-to-end tests.

`docs/PLAN.md` is the specification. It covers:

- Architecture and the networking design.
- The feature spec, data model, and API.
- The security design.
- Milestones M0–M6, each with exit criteria.
- The project's decisions (§3, §16).

Read it before writing code here. It describes the target, not what exists. Don't assume
something is built because the plan describes it.

When a decision changes, update `docs/PLAN.md` (§3 and §16) in the same PR: a reversal gets a new
ADR that supersedes the old one, and a refinement gets a dated "Amended" note in the ADR it
refines (`docs/adr/README.md`). When a command, convention, or invariant changes, update this file
too.

## Usually no real host here

**Check before assuming, in both directions.** Development usually happens away from a real
host, in a cloud container or on a laptop. Anything that needs a real network can't be exercised
there: the router, the public endpoint, a DNS resolver on the host, and real clients.

The cloud container was checked on 2026-09-26 (see "Verified facts"):

- It has root, network namespaces, nftables, and TUN devices.
- It has **no kernel WireGuard**, and its CPU is x86_64.

CI runs on GitHub-hosted `ubuntu-24.04` (x86_64), named in every workflow, and cross-compiles for
arm64. Never use `ubuntu-latest`: GitHub moves it to Ubuntu 26.04 over several weeks from
2026-10-19, so for a while one workflow can land on either image, and a failure can't be told
from a bug. Moving up is a deliberate change that tries every job on the new image and updates
the runner facts below (kernel, systemd, ShellCheck, Playwright's system libraries). The kernel
WireGuard integration tests (`test/integration`, the "Integration" job) run on that VM, which has
root through sudo and Ubuntu's kernel. The job loads the kernel modules first, and the tests pass
there (first on 2026-09-26). The tests work only inside network namespaces they create.
`test/integration/preflight.sh` checks every requirement at once before the tests run. They run
without root too, in an unprivileged user namespace (see "Commands").

Keep the Integration job on GitHub-hosted runners. A self-hosted runner (docs/MANUAL_CHECKLIST.md
§4 lists what one needs) must never be attached to this repo while it's public: it would run code
from forks' pull requests.

If a session does have kernel WireGuard or arm64, use it: an observed answer beats a documented
one. Say plainly when a claim is documented but not yet exercised, rather than observed on real
hardware.

`docs/MANUAL_CHECKLIST.md` is the authoritative record of what has actually run on real
hardware (the reference platform in docs/PLAN.md §2). Its
`[UNVERIFIED]`, `[VERIFIED …]`, and `[NEXT]` tags matter; keep them current when you touch the code
a step describes.

## Conventions

- **U.S. English only.** This covers code, comments, docs, UI strings, log messages, and commit
  messages: "color," "canceled," and "behavior," never the British forms. `make spell` (misspell
  with `-locale US`) enforces it on every tracked file, and CI runs it, so don't quote a British
  spelling even as an example. "WireGuard," "AdGuard Home," and "Raspberry Pi" are product
  names and are correct as-is.
- **The repo is public, so nothing in it is personal.** Write for anyone running Drawbridge. The
  spec, the ADRs, and this file call them "the admin" (whoever runs it), "the maintainer"
  (project decisions), and "the host" (the machine it runs on). The web UI and the guides speak to
  the reader as "you". No home-lab specifics: no router models, hostnames, FQDNs, real LAN
  subnets, Tailscale or public addresses, or personal names in fixtures. Use documentation ranges
  (`192.0.2.0/24` and friends, `2001:db8::/32`), generic private ones (`192.168.4.0/22`,
  `100.64.10.0/24`), and `example.com`. "Raspberry Pi 5" and "Debian 13" appear only as the
  tested reference platform. When a feature assumes something about the host or network, say so
  in docs/REQUIREMENTS.md.
- **A secret in an example is its real prefix followed by an ellipsis** (`dbt_…`, as in
  docs/user_docs/guides/api-tokens.md), so a reader can recognize the real one and a copied example
  can't work.
- **Version numbers are prefixed with a lowercase `v`** in prose, git tags, release names, and
  `CHANGELOG.md` headings: `v1.0.0`, never `1.0.0`. This is about Drawbridge's own versions; other
  software's follow its own project's convention ("Go 1.26", "govulncheck v1.8.0"). Four places
  use a bare string because their own rules require it:
  - The Debian package version, which must start with a digit (`drawbridge_1.0.0_arm64.deb`).
  - The version constant set at build time (`make version` shows it): a tag's version, or between
    releases the nearest tag's and `+N` for the commits since it (`0.1.0-rc.2+61`).
  - The OpenAPI spec's `info.version`.
  - A release's file names (`drawbridge_1.0.0-rc.1_arm64.deb`), which are named for the version
    and not the Debian version, because GitHub renames a `~` (see the release invariant below).
- **Licensed under Apache-2.0** (`LICENSE`, also shipped as `/usr/share/doc/drawbridge/copyright`
  in the `.deb`). No copyright or license headers in individual files.
- **Names:** the product is "Drawbridge" in prose. Everything else uses `drawbridge`:
  - The repository, Go module, and binary.
  - The systemd units (`drawbridge.service`, `drawbridge-tunnel.service`) and the system user.
  - The paths (`/etc/drawbridge`, `/var/lib/drawbridge`, `/run/drawbridge`).
  - The nftables table (`inet drawbridge`) and the journald field (`DRAWBRIDGE_CLIENT=`).

  "WireGuard" is a registered trademark. It appears only descriptively ("a web manager for
  WireGuard"), never in the product name.
- **Dependencies are deliberate.** (`golang.org/x/term` was added for the backup passphrase's
  no-echo prompt, on the argument that reading a passphrase with the echo on is not an option and
  hand-rolling termios for each platform is worse.) The plan names the core libraries: `wgctrl`,
  `vishvananda/netlink`, and `modernc.org/sqlite` in §3, Tailwind, uPlot, and `qrcode` in §9, and
  Playwright in §12. The docs site's build tools (Zensical and what it needs) are Python, used only
  for `docs/user_docs/` and pinned in `requirements-docs.txt` (ADR 0013).
  Anything else needs an explicit argument in its PR, and the default answer is no. Everything is
  pure Go (`CGO_ENABLED=0`), so the arm64 build stays a plain cross-compile.
- **When adding behavior, add a test.** This project is most exposed to quiet failures: a change
  that reports success while the kernel disagrees. Examples:
  - A paused client still listed in `wg show`.
  - A rendered nftables rule that was never applied.
  - IPv6 that silently doesn't forward.

  A test that checks only the DB or the rendered text isn't a test of the effect.
- **A test that freezes the service's clock and logs a browser in starts it at the real time.** The
  session cookie expires 12 hours after the service's now, and the cookie jar compares that with the
  real clock, so a fixed date more than 12 hours back drops the cookie and every later request is a
  401. `TestTwoFactorFlow` did that and began failing, on every run, at midnight UTC after the date
  it started at. Fixed dates are fine for data (an event's time, a snapshot's name).
- **Times in the web UI are on a 24-hour clock, and dates are `9 Sep`.** Use `formatClock`,
  `formatDay`, `formatTime`, and `formatChartTime` in `web/src/lib/format.ts`, never
  `toLocaleString` or its relatives, which follow the browser's locale (am and pm, month first).
- **Web UI copy and behavior.**
  - Headings and buttons are in Title Case ("Add Client", "Change Password"). The docs site uses
    Title Case for a page's title and its H2 headings, and sentence case for H3 and below. In both,
    "a", "an", and "the" stay lowercase unless they start the heading.
  - A number and its unit stay together through `white-space: nowrap` on the element that shows
    them, not a non-breaking space in the string (`formatBytes` returns a plain space).
  - A change waits for the server: show a pending state and update when it confirms, because the
    status stream then shows the real state. Optimistic updates are for UI-only state: a filter, a
    sort order, a collapsed panel.
  - A list that can pass about 50 rows pages or has a "Load Older" button, as the Logs page does.
    Don't add a virtualization library.
  - Contrast is held to WCAG 2 AA (the e2e test requires a ratio over 4.5). APCA is a second
    opinion when choosing colors and never decides pass or fail.
  - For a UI review, run the `web-design-guidelines` skill. This file wins where they differ, and
    these of its rules don't apply here: locale-aware dates and numbers (the 24-hour clock
    above), `&` for "and", non-breaking spaces in strings, APCA as the gate, optimistic updates,
    virtualization, and its React-only rules.
- **Formatting:** `gofmt` and `goimports` for Go, and Prettier for the web app. Markdown wraps at
  100 columns.
- **`docs/user_docs/` is for the end user, and the rest of `docs/` is for contributors.** A user
  page covers one topic, in plain words, and never links to a file outside that directory or names
  one of the repository's paths: say what the file said, or leave it out. Go code that prints a
  guide's address (a doctor hint, an error) uses `version.DocsURL("guides/<page>/")`, which names
  the docs of the running build: its minor version's (`v0.1`) for a release, and `dev` for a
  pre-release or a build between releases, because the site publishes only final releases
  (`scripts/docs-version.sh`; a test runs the two against each other). Another test keeps `docs/`
  paths out of the doctor's strings and the package's scripts. The web UI takes the same address
  from the server (`docs` in `GET /api/version`, through `docsUrl` in `web/src/lib/version.ts`),
  and uses `latest` only until it arrives. The README and the package's scripts, which can't, use
  `latest`: `https://stuffam.github.io/drawbridge/latest/guides/<page>/`, which exists from the
  first release. The contributor docs link to a user page by its path in the repository.
- **Docs are GitHub-flavored Markdown that the site must show the same way.** Zensical's parser,
  Python-Markdown, needs what GitHub doesn't: indent a nested list 4 spaces (not 2), indent a
  paragraph or a fenced block inside a list item 4 spaces per level, and put a blank line before a
  list, and before an item that follows a paragraph or a fence of the item above. A page that
  breaks one still builds, with its bullets flattened or folded into a paragraph, so `make docs`
  compares every list with GitHub's reading (`test/docs/check_lists.py`) and CI fails on a
  difference. This is about syntax, not about how a page looks on GitHub: the pages in
  `docs/user_docs/` start with front matter instead of a `# Title`, so GitHub shows them as a table
  with no heading (ADR 0013, amended 2026-10-09). Don't turn on a Markdown extension in
  `zensical.toml` before checking that no page changes: several in Zensical's starter list
  reinterpret `$`, `~`, `^`, and `1/2`. New pages go in the `nav` there.

## Commands

Everything goes through the Makefile, and `make help` lists the targets. The first lint, spelling,
or package run installs the pinned tools (golangci-lint, nfpm, misspell) into `./bin`.

```bash
make check      # everything CI checks: Go and web linting, spelling, and all tests
make test-go    # Go tests, with the race detector
make test-web   # the web app's unit tests (Vitest)
make lint       # golangci-lint; Prettier, ESLint, and svelte-check; misspell
make spell      # the U.S. English check on every tracked file
make vuln       # known vulnerabilities the Go code can reach (govulncheck; needs the network)
make fmt        # format Go (gofmt, goimports) and the web app (Prettier)
make deb        # web build, arm64 and amd64 binaries, and both .deb files in dist/
make version    # the version a build here is named for (a tag's, or 0.1.0-rc.2+61 past one)
make test-integration   # kernel WireGuard end to end (root, IPv6, the wireguard module)
make test-upgrade       # upgrade from each older build (test/integration/upgrade-from.txt)
make test-packaging     # the .deb's scripts through real dpkg, fake systemctl (a throwaway Debian)
make release-files      # the packages, SBOMs, install.sh, and SHA256SUMS in dist/release/, checked
make test-release       # the scripts that decide and check a release (git; dpkg-deb for part)
make test-install       # scripts/install.sh against a fake release page (a Debian-family dpkg)
make lint-shell         # shellcheck on those scripts (skipped where it isn't installed)
make docs               # the docs site: its tests, a strict build into site/, the list check
make docs-serve         # preview the docs site at http://localhost:8000
make diagrams           # draw docs/diagrams/stack.svg (the README's diagram) again from stack.py
make test-e2e   # the web app in Chromium against `serve --backend fake` (Playwright)
```

The integration tests run the built binary: `tunnel up` and `serve` in a server namespace, the
CLI against its control socket, and a client namespace that configures WireGuard from
`client config` and checks NAT44 and NAT66 through an "internet" namespace. Without
`DRAWBRIDGE_INTEGRATION=1` they skip, so they never fail silently on a machine that can't run
them; the Makefile target and CI set it.

`make test-integration` needs root, and sudo may ask for a password, which a session can't type.
Where the kernel modules are loaded and unprivileged user namespaces are allowed, the tests run
without it, in a namespace of their own that never sees the host's network (2026-12-23, on the
reference platform's kernel, 6.18):

```bash
make build && go test -c -tags integration -o /tmp/integration.test ./test/integration
cd test/integration && DRAWBRIDGE_INTEGRATION=1 DRAWBRIDGE_BIN="$PWD/../../dist/drawbridge" \
  unshare -Urnm bash -c 'mount -t tmpfs t /run; mkdir /run/netns; PATH=$PATH:/usr/sbin:/sbin
    exec /tmp/integration.test -test.v -test.count=1 -test.run "^TestGlobalIPv6$"'
```

`preflight.sh` passes inside that `unshare` as well. Two things can't run there, and CI runs both:
the two journal tests skip, because the tmpfs on `/run` hides journald's socket, and the upgrade
test skips without an older build (`DRAWBRIDGE_OLD_BIN`, which `make test-upgrade` sets).

One Go test, or one web test file:

```bash
go test ./internal/api -run TestAppFallsBackToShell -v
cd web && npx vitest run src/lib/version.spec.ts
```

`make test-packaging` installs and purges a package named drawbridge, so it refuses to run unless
`DRAWBRIDGE_PACKAGING_TEST=1` (the target sets it) and on a host that has Drawbridge already. Run
it in a throwaway Debian, which is also how to run it without one:

```bash
docker run --rm -v "$PWD":/work:ro -e DRAWBRIDGE_PACKAGING_TEST=1 debian:13-slim \
  /work/test/packaging/test.sh
```

`make docs` and `make docs-serve` make their own virtualenv (`.venv-docs`) from
`requirements-docs.txt`, and need Python 3.10 or later: where `python3` is older, pass
`PYTHON=python3.13`. Besides them, only `docs/diagrams/stack.py` (`make diagrams`) uses Python, and
it needs nothing but the standard library.

The end-to-end tests start `drawbridge serve --backend fake` on port 51899 (not 51821, so a real
daemon on the same machine is left alone) with a fresh state directory, and use the CLI for the
setup token. Where Playwright can't download its own Chromium, point it at one:
`PLAYWRIGHT_CHROMIUM_PATH=/opt/pw-browsers/chromium-1194/chrome-linux/chrome make test-e2e` in the
cloud container.

Run it locally. Without `make web` first, the embedded UI isn't there and `/` says so.
`--backend fake` keeps the tunnel and the firewall in memory, so the UI works without root or
WireGuard:

```bash
make web && go run ./cmd/drawbridge serve --backend fake --db /tmp/db.sqlite \
  --secret-key /tmp/secret.key --control /tmp/control.sock \
  --listen 127.0.0.1:51821   # https://127.0.0.1:51821
cd web && npm run dev          # Vite on port 5173, proxying /api to https://127.0.0.1:51821
go run ./cmd/drawbridge admin setup-token --control /tmp/control.sock
```

`serve` and `tunnel` need a database, a secret key, and `CAP_NET_ADMIN`. To try them without
installing the package, point them at scratch files: `--db /tmp/db.sqlite --secret-key
/tmp/secret.key` (32 random bytes, mode 0600), and `--control /tmp/control.sock` for `serve` and
every CLI command.
`serve` keeps its self-signed certificate in `tls/` next to the database (`--tls-dir`).
Without `CAP_NET_ADMIN`, or without kernel WireGuard, they report why and keep the database
consistent.

`go build ./cmd/...` at the repository root writes a `drawbridge` binary there, because the
pattern matches one main package. Use `make build` (which writes `dist/`) or `-o`, and never
commit the binary.

**Use npm 11 (Node 24).** npm 10.9.7, the npm bundled with Node 22, fails `npm install` in `web/`
with "Cannot read properties of null (reading 'edgesOut')". CI uses Node 24. On Node 22, pass
`NPM="npx -y npm@11"` to make.

## Invariants (condensed; see docs/PLAN.md for the full design)

These are the rules most likely to get silently broken.

- **The database is the source of truth, and the kernel state is derived from it.**
  - Every change goes: validate → DB transaction → reconcile → event (§4.3).
  - Nothing outside the reconciler changes kernel state (`wgctrl`, netlink, `nft`). The doctor and
    the drift check only read it.
  - Only `drawbridge tunnel up` creates the interface. The daemon's reconcile (`Sync`) leaves
    a missing interface alone, so it never restarts a tunnel the admin stopped (ADR 0008).
  - The management CLI changes state only through the daemon's control socket. It never opens the
    live database, which belongs to the `drawbridge` user. The one exception is
    `backup restore`, which runs as root with the daemon stopped, opens only a temporary copy
    of the restored database, and then replaces the live one. `tunnel up|down` and `serve` are
    the units' own entry points: they run as the `drawbridge` user and open the database
    themselves (see the migration rules below).
  - The reconciler is idempotent and serialized by a lock. It also runs every 30 s to correct
    drift.
  - The firewall's drift check (`firewall.Applier.Check`) compares the whole table with what `nft
    -j list table` showed right after this process applied it, the `metainfo` and the handles
    aside, and never with JSON written by hand, whose shape changes between versions of nft. A
    flushed chain, a changed rule, `flags dormant`, or an extra element is drift, though none of
    them changes the revision in the table's comment. A process that hasn't applied the table
    itself (the daemon, after the tunnel unit) gets `TableUnchecked`, and applies the table once
    without reporting it, so a daemon's start logs no `tunnel.drift_corrected`. `TestEndToEnd`
    checks that, makes each change in a real kernel, and checks that an unchanged table isn't
    loaded again (ADR 0006, amended).
- **Live changes never disrupt other clients.** Peers are diffed and updated in place
  (`ReplaceAllowedIPs`). The interface is never recreated to apply a change. Rotating the
  server's key is the one deliberate exception: every client stops until it has its new config.
- **No root at runtime.** Both units run as the `drawbridge` user with only `CAP_NET_ADMIN`
  (§4.2).
  - Anything that needs root (sysctls, the NetworkManager drop-in, the system user) belongs in
    the package's `postinst`, not in the daemon.
  - The only external program is `nft`, called with an argv list: `-f` to apply the ruleset and
    `-j list` to read it. Never use a shell.
- **No arbitrary command hooks** (`PostUp`/`PostDown` or anything like them). Anything a hook
  would do is a typed, validated setting instead (§10).
- **A client's "config outdated" flag is computed, not stored, and holds no secret.** The
  fingerprint (`clientconf.Fingerprint`) hashes the config with the client's public key where its
  private key goes, so it can sit unsealed in the database and be recomputed on every read
  without a write. Changing how a config is rendered changes every fingerprint and flags every
  client that was handed one, so `TestFingerprintIsTheHashOfAKnownText` pins it: update it on
  purpose, and say so in the release notes.
- **A web settings change that could lock the admin out is on probation, in the database.**
  `needsConfirmation` (`internal/service/safeapply.go`) decides what waits, and the change and the
  settings it replaced are written in one transaction (`store.UpdateSettingsWith`), so there is
  never a change waiting without a way back. While one waits, every other settings change is
  refused, because undoing restores the whole snapshot. A keep that arrives after the deadline
  undoes the change instead. `settingsSnapshot` lists the settings' fields by hand (the server's
  key is sealed apart, never in the JSON): a field added to `model.Settings` must be added there,
  and `TestSnapshotCarriesEveryField` fails until it is. Something that can lock the admin out and
  isn't on that list applies at once and can't be undone, so a new setting like that goes on it.
  The server's key is on it (`Service.RotateServerKey`). A change's description
  (`settingsChanges`, which the event log and the web bar show) carries the server's public key
  and never the private one. An undo restores everything in the snapshot except the global IPv6 tag
  and the known prefixes, which it keeps (`KeepGlobalIdentity`), because a client may hold a config
  made from them.
- **An installed TLS certificate is never replaced unasked, and its key stays out of sight.**
  `tlscert.Store` serves the admin's certificate (`tls/uploaded.pem`, mode 0600) when it loads,
  even after it expires: the doctor warns and fails, and the admin renews it (nothing does). A
  file that can't be loaded is logged and left alone while the self-signed certificate serves, so
  the web UI stays reachable. The key is never in a view, an event, a log line, or a response
  (`TestInstallCertificate` and `TestCertificateOverTheAPI` check), and the web install asks for
  the password again (`TestInstallCertificateForNeedsThePassword`). Neither the key nor the
  certificate is in a backup.
- **Free text never reaches a rendered file.**
  - Client names and notes stay out of nftables rulesets and WireGuard configs.
  - Keys, CIDRs, ports, and MTUs are parsed and validated (`net/netip` and range checks) before
    they're rendered.
- **The VPN doesn't depend on the UI.** `drawbridge-tunnel.service` brings the tunnel up at boot
  from the DB on its own. If `drawbridge.service` stops or crashes, the VPN keeps running.
- **The package scripts keep what the admin chose, and decide on state, never on `$2`.** dpkg
  calls `postinst configure <the version configured last>` for an upgrade, a downgrade, and a
  reinstall after `remove` alike, and only a first install (or one after `purge`) has no `$2`. So
  `postinst` enables the units only when `$2` is empty, and otherwise goes by `systemctl
  is-enabled`: a unit that isn't enabled is left completely alone, the tunnel of an enabled one is
  started and never restarted, and the daemon is restarted. `prerm remove` stops the units and
  never disables them, so a reinstall finds them enabled; `postrm purge` deletes their links.
  `postinst` acts only on `configure`, and a daemon that won't start prints how to see why and
  doesn't fail the script (`set -e` would leave dpkg with a half-configured package, which the
  downgrade guard's exit 78 makes reachable). `test/packaging/test.sh` checks each of these, and
  a change to a script has to keep it passing.
- **Drawbridge owns only `table inet drawbridge`.** Never `flush ruleset` or touch another table.
  Only restrictive rules and NAT go in it, because an `accept` in one table can't override a
  `drop` in another (§5.3).
- **The admin UI is reachable from the home network and the VPN only, never the internet**
  (D11). Two layers enforce this, and both use `lan.Allowlist`:
  - The app's allowlist (`internal/api`, 403): the detected LAN prefixes, loopback, link-local
    addresses, and the VPN subnets. It doesn't trust "private ranges," because LAN devices reach
    the host over the global IPv6 prefix.
  - The nftables `input` chain, which drops TCP 51821 from everyone else. It's part of
    Drawbridge's table, so `tunnel down` removes it too.

  The admin's extra sources are the `admin_allowed` setting (`server set --admin-allow`, for
  Tailscale, say), which both layers read. Each prefix is validated to lie in a private range,
  100.64.0.0/10, or fc00::/7, so no setting can admit a public source.

  The LAN is the uplink's on-link subnets as they are, so on a host whose uplink has a public
  IPv4 subnet (a virtual server at a hosting provider) every address in it counts. That is
  accepted and not detected away: the doctor's "VPN subnets and the LAN" check warns
  (`publicLAN`), and the guides say to limit TCP port 51821 in the provider's firewall.

  Only the TCP connection's address counts. Never trust `X-Forwarded-For` or similar headers.
  Never serve the UI through a reverse proxy on the same host: its requests arrive from the host
  itself and would pass both layers (§6.5).
- **No global IPv6 pool ever joins the admin allowlist**, current or former, in either layer
  (`Settings.AdminSources`). The current one is inside the LAN's /64, which is admitted already. A
  former prefix may belong to another of the ISP's customers by now, so admitting it would open the
  admin UI to them. `TestPoolsAreNotAdminSources` checks.
- **No proxy NDP entry without the rules that filter what it lets in.** When the firewall can't be
  applied, or the current pool's address can't be put on `wg0`, the reconciler wants no proxy NDP
  entry and removes ours until a run succeeds (`TestFirewallFailureRemovesOurProxies`,
  `TestPoolAddressFailureLeavesTheTunnelUp`). `tunnel down` removes the entries before the table.
  Inbound to its global address is off for every client until the admin allows it, and turning it
  off stops new connections: the open ones pass as `established` until they end or the client is
  paused. Failing closed covers a reconcile that runs and fails, and not something else removing the
  table (restarting nftables, whose stock configuration on Debian starts with `flush ruleset`): the
  entries stay, so blocked clients accept connections until the daemon puts the table back, up to
  30 s, and for as long as `drawbridge.service` is stopped.
- **Only proxy NDP entries with this installation's tag are Drawbridge's** (`ipam.HasGlobalTag`), on
  any interface. Any other entry on the host is someone else's and stays
  (`TestForeignProxyEntriesStay`).
- **While global IPv6 has never been turned on, nothing about it shows.** The ruleset's text and
  every client's config fingerprint are what they were before the feature, so an upgrade changes no
  table and flags no client (`TestGlobalIPv6NeverOnTouchesNothing`,
  `TestFingerprintIsTheHashOfAKnownText`). Only the daemon writes an adopted prefix, and `tunnel up`
  reads.
- **Every change is an event.** Service methods that change something call `record` with the
  actor from the context (the web user, the CLI's account from the socket's peer credentials,
  or the daemon). A new change needs its event, and a test that checks it. `record` also logs the
  event for the journal, so a change doesn't get a log line of its own as well.
- **The API and its OpenAPI document agree.** Routes live only in the `routes` table in
  `internal/api/api.go`, and a test fails when it and `openapi.json` differ. Everything except
  the setup and login endpoints needs a session; every change needs the `X-Drawbridge` header.
- **The web app talks to the server only through `web/src/lib/api.ts`**, which adds the CSRF
  header and sends a lapsed session to the login. Internal links and `goto` go through
  SvelteKit's `resolve()` (ESLint enforces it); route IDs include the group, as SvelteKit 3's
  types require: `resolve('/(app)/clients')`, `resolve('/(app)/clients/[id]', { id })`. Imports from
  `src/lib` are `#lib/...` (SvelteKit 3 removed `$lib`; `package.json`'s `imports` declares it), and
  a TypeScript module's path ends in `.js` (`#lib/api.js`).
- **The CSP stays strict.** `script-src` allows `'self'` and the app shell's bootstrap script by
  hash, nothing else. Don't add `'unsafe-inline'` or `'unsafe-eval'` to it; change the UI instead.
- **The two address families are kept in lockstep.** Every networking feature is built and
  tested for both IPv4 and IPv6: addressing, NAT, firewall rules, allowlists, DNS, diagnostics,
  and tests. The quiet failure here is a feature that works on IPv4 and does nothing on IPv6.
- **AdGuard Home is optional at runtime.** VPN management keeps working when it's down, and name
  sync retries in the background (§6.3).
- **Don't default to common ports.** Drawbridge uses only UDP 51820 (WireGuard) and TCP 51821
  (admin UI), because hosts often run other services on the usual ones: a DNS resolver on 53,
  web servers and reverse proxies on 80 and 443, and admin UIs like AdGuard Home's on 3000.
  Never default a port that Drawbridge or its tooling listens on to one of those. That includes
  dev servers and test fixtures that might run on a real host. An address Drawbridge connects to
  may default to the other service's own port: the AdGuard Home integration reaches its API at
  `http://127.0.0.1:3000/control` by default, and that address is a setting (`adguard.base_url`,
  §7), not hard-coded. `make docs-serve` is the one tooling exception: it listens on loopback
  only, on Zensical's default, 8000.
- **The HTTP server has no write timeout**, because one would cut the event stream (ADR 0009). A
  handler that stays open sets a deadline on each write (`http.ResponseController`) and ends when
  `Options.Shutdown` closes, or the daemon's graceful shutdown would wait on it. A connection that
  has sent no request is closed at shutdown too (`freshConns`, `cmd/drawbridge/serve.go`):
  net/http's `Shutdown` counts it as busy for its first five seconds, and a browser's spare
  connection would make `systemctl stop` take that long.
- **Protect the SD card.** Monitoring samples, and the bytes of open sessions, are buffered in
  memory and flushed once per raw interval (a minute by default) in one transaction. Nothing
  writes to the DB on every poll (§6.4). `TestWriteBudget` simulates a day against a real
  database and fails when the writes pass the budget, so a poll-time write shows up there; keep
  new periodic work out of the poll, or in the flush. `make test-go` runs it without the race
  detector, which makes it too slow.
- **A saved password goes only where it was saved to.** The AdGuard Home password is sent to
  the address and account saved with it. A request that changes either (a save, or a test of
  unsaved values) must bring a password of its own, or the service refuses it before anything is
  sent (`accountFor`, `internal/service/adguard.go`). Without that, a hijacked session could
  point the address at its own server and have the daemon send over the saved password. Keep it
  true of every integration, and of anything that later calls AdGuard Home on its own.
- **API tokens are read-only, and closed by default.** A token reaches only the GET routes in
  `tokenReadable` (`internal/api/tokens.go`): the status, the clients, and their traffic. Never
  add a client's config (it has the private key), its DNS log, the events, the stream, the
  settings, the integrations, the System routes (diagnostics, the backup, the snapshot list), or
  anything under `/api/auth`. A test names them and caps the
  list, so adding to it is a decision you have to make out loud, and a test checks that the
  OpenAPI document (`security`) says the same. A request that carries a token is a token's
  request whatever else it has: a cookie doesn't widen it. Making a token takes the password
  again, because it outlives a session. Its last use is written once an hour, not per request,
  and `TestWriteBudget` polls with one to keep it so.
- **A second factor is good once, and a right password forgives nothing.**
  `LoginWithCode` (`internal/service/auth.go`) and `confirmFactors` (`internal/service/totp.go`)
  clear the limiter's failures only after the password *and* the code have both passed. Clearing
  them after the password alone would let someone who has the password guess the six-digit code
  without limit (`TestWrongCodesAreLimitedWhateverThePassword`, `TestDisableTOTPLimitsWrongCodes`).
  So `confirmPassword`, the password-only check (an API token, a certificate), clears them only for
  an account without 2FA (`TestConfirmPasswordDoesNotResetTOTPLimiter`). A right password with no
  code asks for the code (`ErrTOTPRequired`, the error code `totp_required`), in a login and in
  `confirmFactors` alike, and counts for nothing: in `confirmFactors` it's invalid input, a 400.
  `auth.VerifyTOTP` takes only a step later than `totp_last_step`, which `Store.UseTOTPStep`
  advances in one conditional `UPDATE`, so a code is never taken twice and two logins can't share
  one (`TestLoginRefusesACodeUsedAlready`, `TestUseTOTPStepIsAtomic`). Recovery codes are kept
  only as hashes and removed in the transaction that checks them. Turning 2FA on or off, and
  making new codes, take the password again (and a code, except the first), and end the other
  sessions. The web backup takes a code too, because the file holds the secret beside the key. A
  wrong password or code from a logged-in session is a 400, never a 401, which the web app takes
  for a lapsed session. The secret, its `otpauth://` address, and the codes appear in one response
  each and nowhere else: not in a view, an event, or a log line (`TestEnrollAndEnableTOTP`).
- **Never retry an AdGuard Home 401 on a timer.** Five refusals block the daemon's address for
  15 minutes, and then the right password is refused too ("Verified facts"). A test remembers
  a refused account for 30 seconds, and the sync stops on a 401 until the connection changes, or
  a test or Sync Now shows the account works (`refusedLogin`). Anything new that calls AdGuard
  Home on its own must honor `refusedLogin.has` first.
- **Name sync touches only what Drawbridge made.** An AdGuard Home client it has no record of is
  never edited or deleted, unless it's a client's own (`adoptable`): it has exactly the client's
  name, and its ids are both of the client's VPN addresses plus any of that client's own global
  addresses, and nothing else. It's adopted without a write when nothing is missing, and the next
  round adds the global addresses it lacks (without that, reconnecting AdGuard Home after a new
  prefix would be a conflict for every client). It adds clients with the global settings on, and
  changes a client by reading it back and changing only its name and addresses. The tests for each
  of these are in `adguardsync_test.go`; a change to the sync that breaks one is breaking something
  real.
- **A backup holds the key, so it's always encrypted, and restore is never in the web UI.** The
  file carries `secret.key` beside the database it unlocks, so `backup.Write` refuses a
  passphrase under 12 characters, and nothing writes one unencrypted. Restore replaces the
  database, which includes the admin's password hash: only a root CLI command with the daemon
  stopped does it, because a web version would let a hijacked session take everything. Restore
  decrypts into a temporary file and checks it (the file is intact, the schema isn't newer, SQLite's
  integrity check, and the key opens the database) before it moves anything, keeps what it
  replaces with a time in the name, and undoes its moves on a failure. The tests for each of those
  are in `internal/backup/restore_test.go`. Each is a mutation check. The web download
  (`POST /api/system/backup`) takes the account's password again, and a code when 2FA is on
  (`confirmFactors`; without 2FA `confirmPassword`, shared with making an API token), so a wrong
  one counts against the login limits. It uses the code up before it makes the file, so a backup
  that fails after that has spent it (the guide says so). It makes the whole file before it sends
  any of it, and writes each piece under its own deadline. Snapshots are listed
  in the web UI and never downloadable: they have no passphrase.
- **Migrations are append-only, and each ships with its fixture.** A shipped migration is never
  edited, renumbered, or removed: a database that applied it keeps the old text, and records only
  the highest version it applied, so numbers have no gaps. `TestReleasedMigrationsAreNeverChanged`
  pins each migration's statements (not its comments) by hash,
  `TestMigrationsAreNumberedWithoutGaps` catches two branches that each added `0012`, and
  `TestEveryMigrationHasAFixture` fails until the new migration has a feature in
  `internal/store/storetest`: seed rows for what it adds, written as raw SQL against that version's
  tables in the shape the release stored them (sealed secrets under their purposes, times in the
  format of the day), and the check that reads them back through the store. Then
  `TestUpgradeFromEverySchema` and `TestRestoreFromEverySchema` exercise it from every older schema
  for free, and fail on any row an upgrade loses or changes. A migration that changes old rows on
  purpose says so by changing the old fixture, not by loosening `storetest.Kept`. Add the new
  migration's hash to `released`, and the release's tag to `test/integration/upgrade-from.txt`.
- **A database from a newer build is read, never written.** `store.Open` leaves one alone and
  `Store.NewerSchema` says so. `serve` (`openService`) refuses it, exits 78 (`exitDatabaseNewer`),
  and `drawbridge.service` has `RestartPreventExitStatus=78`, so a downgrade doesn't make the daemon
  flap. `tunnel up` and `tunnel down` warn and go on, because on a newer database they only read
  (on an older one `store.Open` migrates it, after its snapshot): keep it so (the reconciler's
  `State` interface is `Settings` and `Clients`, and a write there would be a decision to make out
  loud). Anything new that opens the database and writes must check `NewerSchema` first.
  `TestServeRefusesADatabaseFromANewerBuild` and `TestANewerDatabaseStopsTheDaemonNotTheTunnel`
  check both halves.
- **A migration needs its snapshot first.** `store.Open` with `WithMigrationSnapshots` (both
  units pass it) snapshots a database that has data before applying any migration to it, and
  returns an error without migrating when it can't. Don't make that a warning: a migration that
  goes wrong has nothing to go back to otherwise. The nightly snapshots are one DB-sized file
  written a day (`--snapshot-interval 0` turns them off), so they stay inside the SD card rule
  above, and `snapshot.Prune` touches only files whose names it made.
- **A build is a function of its commit, and a release is never changed.** `release.yml` builds the
  packages twice on two machines and fails unless they match byte for byte, so nothing may put the
  time or the machine into a build. Three things did, and each is fixed where it came from: nfpm
  puts every file's modification time in the package (the Makefile exports `SOURCE_DATE_EPOCH`, the
  commit's time), SvelteKit names each build for the time it was made (`web/vite.config.ts` names it
  for the commit, and it must stay a name that changes with the build: an open page polls it and
  offers a reload when it differs, `NewVersionBar`), and a CycloneDX SBOM carries a serial number
  and a timestamp (the Go ones are made with `-noserial -notimestamp`; the SBOMs aren't compared).
  The commit's own time is allowed: the web UI's footer shows `internal/version.Date`, which the
  Makefile stamps from it (UTC, RFC 3339), never from the clock. So is the version a build between
  releases is named for: the Makefile reads the nearest tag and the commits since it
  (`0.1.0-rc.2+61`, Debian `0.1.0~rc.2+61`, which sorts after that release and before the next, so a
  build installed over a release is an upgrade), and `0.0.0-dev` where git reaches no tag (CI's
  shallow checkouts) or the nearest one isn't a plain `vX.Y.Z[-pre]`: git allows `;` and `$` in a
  tag's name, which is the pusher's text, and the version reaches shell commands. `release.yml`
  gives both its builds the tag's version, or `0.0.0-dev` for a dry run, and leaves nothing to git.
  A tag is never moved and a published release's files are never replaced: a mistake is fixed by the
  next version, because an older build won't write a newer database (docs/PLAN.md §11.1).
  `install.sh` never installs an older version over a newer one, never lets a name from the network
  into a path or URL unchecked, and never reaches `apt-get` before the package's checksum matches;
  its tests break the script to prove each. A release's files are named for the version
  (`1.0.0-rc.1`), never the package's Debian version (`1.0.0~rc.1`): GitHub renames a `~`, so
  `SHA256SUMS` would list names the release doesn't have. `install.sh` takes the Debian version from
  the name (the first `-` becomes `~`) and checks it against the downloaded package's `Version`.
- **Secrets stay secret.** Private keys, PSKs, and the setup token are encrypted at rest (the
  `*_enc` columns) and never logged, except the setup token, which the journal shows until the
  admin account exists (§6.5). Session tokens and API tokens are stored only as SHA-256 hashes,
  and an API token is shown once, when it's made. Views never carry keys, and a 500 response
  never carries the internal error; the journal does (§7, §10).
- **The database is private to its owner whatever the umask.** It holds the admin's password hash,
  the sealed keys, and the event log. `store.Open` (`makePrivate`) creates it 0600 and tightens a
  wider file, with its `-wal` and `-shm` files, before SQLite opens it, so a daemon started by hand
  under umask 022 doesn't leave it 0644. The units' `UMask=0077` and `StateDirectoryMode=0700` are
  a second layer, not the only one. A file another user owns can't be tightened, and isn't an error.

## Verified facts, worth not re-deriving

All of these were established on 2026-09-26 unless noted.

**The reference platform's network stack.** NetworkManager manages the network there, and
systemd-networkd and ifupdown's `networking` are inactive. That's why its IPv6 kept working
without the `accept_ra=2` fix (NetworkManager sets `accept_ra` to 0 on its uplink, so the installer
leaves it alone; docs/PLAN.md §5.5), and why `wg0` must still be marked unmanaged in
NetworkManager. Don't generalize from it: on an ifupdown host, turning on IPv6 forwarding removes
the host's own SLAAC address unless `accept_ra` is 2 (docs/REQUIREMENTS.md). The integration tests
prove that in namespaces; a real ifupdown host hasn't run it.

**AdGuard Home's API** (2026-10-03: AdGuard Home v0.107.79 in a container, with real queries sent
to it; the OpenAPI document says none of the surprises below). `internal/adguard` is written to
this, its fake (`adguardtest`) answers this way, and `TestContract` runs the same checks against
the fake and, when `DRAWBRIDGE_ADGUARD_URL`, `_USER`, and `_PASSWORD` are set, a real one:

- Everything is under `/control`, with HTTP basic auth. `GET /control/status` checks an address
  and an account.
- Persistent clients: `GET /control/clients` (`clients` is `null` when there are none), and
  `POST /control/clients/add`, `/update` (`{name, data}`), and `/delete` (`{name}`). A client's
  `ids` accept IPs, CIDRs, MACs, or ClientIDs. AdGuard Home stores addresses in their short
  lowercase form, lowercases the rest, lists addresses first, and sorts the clients by name.
- **Every refusal is a 400 with a plain-text message**, never a 404 or a 409: a duplicate name
  or address (the message names the other client), an empty name, no `ids`, an invalid ID, and
  an update or delete of a client that isn't there. Names are case-sensitive (`min` and `MIN`
  coexist). A CIDR doesn't clash with an address inside it.
- **A client added with only a name and `ids` is stored with `use_global_settings` and
  `use_global_blocked_services` off, and filtering with them, so it isn't ad-blocked.** A query
  for a blocked domain from such a client's address was answered by the upstream resolver. With
  both flags `true` it was blocked, as for any other address. Name sync must send both.
- **An update replaces the whole client.** An update that sent only `name` and `ids` wiped the
  tags, upstreams, and per-client settings. Send back every field the listing returned.
- **Five failed logins block the caller's address for 15 minutes**, and then even the right
  password gets a bare 401 with no body, so a 401 can't tell a typo from a block. A request with
  no credentials counts as a failure. Never retry a 401 on a timer.
- `/control/querylog?search=` is a **substring** match on the client's address and on the
  domain: `10.8.0.1` also found `10.8.0.12` and `10.8.0.100`, and IPv6 addresses are logged in
  their canonical form (a search for an expanded or uppercase spelling found nothing). It pages
  with `older_than=<the page's oldest time>`, and takes a `limit` as big as 100000. A blocked
  entry has `reason: FilteredBlackList` and the rule in `rules[0].text`.
  `/control/querylog/config` has `enabled` and `anonymize_client_ip`, either of which would
  empty a client's view.
- To run one: `adguard/adguardhome` with a seeded `AdGuardHome.yaml` (an `http.address`, a user
  whose bcrypt hash `htpasswd -bnBC 10 "" password` makes, `dns.bind_hosts`, and a
  `user_rules` entry such as `||blocked.example^`) skips its install wizard. Sources other
  than 127.0.0.1 are easy in a sidecar sharing its network namespace
  (`docker run --network container:<name>`), which can bind any `127.x.y.z` address.
- DNS rewrites are under `/control/rewrite/*` (documented, not yet checked).

**The cloud container** (x86_64, kernel 6.18, Go 1.24.7 and Node 22 with npm 10.9.7
preinstalled, running as root):

- Kernel WireGuard is **not** available: `ip link add … type wireguard` fails with "Unknown
  device type."
- Network namespaces, TUN devices, and nftables 1.0.9 work.
- `nft` and `ip` aren't preinstalled. Install them with
  `apt-get update && apt-get install -y nftables iproute2`.
- The `go` command downloads Go 1.26.0 on its own, because that's `go.mod`'s minimum.
- It has **no IPv6** (`/proc/sys/net/ipv6` doesn't exist, and IPv6 addresses can't be
  added) and no `dummy` module. So the integration tests stop at their first IPv6 address
  here; they need CI.
- The M0 `.deb` installs, removes, and purges cleanly here. There's no running systemd, so
  `postinst` skips the service steps. `systemd-sysusers` created the `drawbridge` user, the
  binary served the UI as that user, and headless Chromium rendered the page with the live
  version.
- The M1 `.deb` installs too. `postinst` created `/etc/drawbridge/secret.key` (32 bytes,
  `root:drawbridge` 0640) and turned on IPv4 forwarding, and it warned and carried on when IPv6
  forwarding failed. Run as the `drawbridge` user with only `CAP_NET_ADMIN` (`setpriv
  --ambient-caps +net_admin`, as systemd will):
  - The daemon's effective capabilities were exactly `CAP_NET_ADMIN` (`CapEff` 0x1000).
  - Its control socket was `drawbridge:drawbridge` 0660, and the CLI worked through it as
    root, names with apostrophes included.
  - `tunnel up` failed with the "is the wireguard module loaded" hint, as it should without
    kernel WireGuard.

**govulncheck and the package's dependencies** (2026-10-06, Go 1.26.8, govulncheck v1.8.0, the
vulnerability database as of 2026-10-01):

- The Go packages have no vulnerability they can reach, and `govulncheck` exits 0. It reports one
  more in a module the code requires and doesn't call (GO-2026-5932, x/crypto's unmaintained
  `openpgp` package, with no fix). A reachable finding makes it exit non-zero (3, by its
  documentation; not observed here), and CI's "Vulnerabilities (Go)" job fails on it, so a
  vulnerability newly disclosed in a dependency can fail a change that didn't cause it: update what
  the finding names.
- govulncheck judges the standard library by the Go that runs it, so a finding there fails CI until
  CI's Go has the fix (2026-12-16, GO-2026-7052: x/net v0.62.0 and Go 1.27.4, fixed in v0.64.0 and
  1.27.5). `GO_VERSION: "1.27.x"` alone gave every job the runner's cached 1.27.4 that day, so each
  `setup-go` step in `ci.yml` and `release.yml` sets `check-latest: true`.
- nfpm writes an alternative through to the control file: `recommends: systemd-timesyncd |
  time-daemon` gives `Recommends: wireguard-tools, systemd-timesyncd | time-daemon`. The package's
  fields are `Depends: nftables` and those recommendations, and `scripts/release-verify.sh` checks
  them in every package it's given (a substring like `libnftables1` doesn't count as `nftables`).

**Reproducible builds and the release tools** (2026-10-05, in Docker with Go 1.26 and Node 24, by
building twice with every source file's modification time changed between the builds):

- Without `SOURCE_DATE_EPOCH` the two `.deb` files differed and the Go binaries inside them
  didn't. With it, both packages and both binaries were identical. The web build differed in dozens
  of files until its version name stopped being the build's time (`_app/version.json` held a
  `Date.now()`); named for the commit, 43 files were identical across builds.
- nfpm v2.47.0 turns the versions `0.1.0`, `1.0.0-rc.1`, and `0.0.0-dev` into the Debian versions
  `0.1.0`, `1.0.0~rc.1`, and `0.0.0~dev`, and keeps a `+` suffix as it is: `0.1.0-rc.2+61` becomes
  `0.1.0~rc.2+61`. dpkg in Debian 13 orders (2026-10-10) `0.0.0~dev` < `0.1.0~rc.2` <
  `0.1.0~rc.2+61` < `0.1.0` < `0.1.0+2` < `0.1.1`. `0.1.0~dev` would still sort below `0.1.0~rc.2`
  (d before r), which is why a build between releases isn't named for `~dev`.
- `cyclonedx-gomod` v1.12.0 (`bin` mode, on a stripped binary: the build info survives `-s -w`) has
  no `-reproducible` flag; `-noserial -notimestamp` makes two runs identical. It lists the modules
  (21 here) and the main module at the `-version` given.
- `npm sbom --sbom-format cyclonedx` fails with `EINVALIDPURLTYPE` when `package.json` has no
  `version`, which is why `web/package.json` has one (`0.0.0`, which nothing else reads).
- Since SvelteKit 3 (2026-12-16, npm 11), `npm sbom` fails with `EINVALIDPACKAGENAME` after a web
  build: SvelteKit writes its generated config to `node_modules/$app`, which npm lists as an
  extraneous package named `$app`. `make sbom` passes `--package-lock-only`, which reads the
  lockfile. That SBOM had every package the `node_modules` one had, and 37 more: the optional
  packages for other platforms (rolldown's prebuilt bindings) that npm didn't install. The release
  dry run, which runs only when `release.yml` changes, found it.
- GitHub (checked against a repository with releases, and this one, with none): `/releases/latest`
  redirects to `/releases/tag/<tag>`, or to `/releases` when there's no release, and
  `/releases/download/<tag>/<file>` resolves to the file. A draft release's files need a login, so
  `install.sh` can't be tried on one. A `~` in an uploaded asset's name is rewritten to a `.`
  (v0.1.0-rc.1, 2026-10-07: `drawbridge_0.1.0~rc.1_arm64.deb` became
  `drawbridge_0.1.0.rc.1_arm64.deb`), while `-`, `_`, and `.` are kept (a throwaway draft release
  with eight such names kept all eight, and was deleted). So a release's files are named for the
  version (`0.1.0-rc.2`), and the package's own `Version` (`0.1.0~rc.2`) is read from the `.deb`.
- CI's ubuntu-24.04 runner has ShellCheck 0.9.0, which is stricter than the current one in places:
  it flags `[ a ] && [ b ] || {` (SC2015), where 0.11 doesn't. Lint with both,
  `koalaman/shellcheck:v0.9.0` and `:stable`.
- actionlint (rhysd/actionlint 1.7.12) checks `release.yml` and `ci.yml` and runs shellcheck over
  their `run:` blocks. Run it in Docker: `docker run --rm -v "$PWD":/repo -w /repo
  rhysd/actionlint:latest`.

**Build tooling:**

- The latest Go is 1.27.1. `go.mod` says `go 1.26.0` with no `toolchain` line, because
  golangci-lint v2.14.0 (built with Go 1.26.8) refuses to run when the toolchain line targets a
  newer Go than it was built with.
- The sv CLI (0.17.1) puts SvelteKit's configuration inside `web/vite.config.ts`. There's no
  `svelte.config.js`.
- nfpm expands `${ARCH}` and `${VERSION}` in `arch` and `version`, but not in `contents` paths.
  It turns version `0.0.0-dev` into the Debian version `0.0.0~dev`.
- `systemd-analyze verify` (systemd 255) accepts both units. `systemd-analyze security
  --offline=true` rated the M0 unit 1.5 ("OK"); with `CAP_NET_ADMIN` (M1), both units rate 1.8
  ("OK").
- Go 1.27's gofmt aligns key-value tables differently from 1.26's (a map literal whose keys vary
  a lot in length), and CI's golangci-lint follows Go 1.27. Check with
  `"$(GOTOOLCHAIN=go1.27.1 go env GOROOT)/bin/gofmt" -l cmd internal test`, or write such tables
  as slices of structs, which have no alignment to disagree about.
- Go's `http.ServeMux` answers a path containing `..` with a 307 redirect to the cleaned path,
  and it refuses to register `GET /` alongside a method-less `/api/` pattern (it panics about
  the conflict).
- nftables 1.0.9 keeps a table's `comment` and reports it in `nft -j list table`, so the
  revision is part of what the drift check compares. A transaction of `table …; delete table …;
  table … { … }` replaces the table atomically, even when it doesn't exist yet.
- `nft -j list table inet drawbridge` (2026-12-13, nftables 1.1.3 in `golang:1.26` and 1.0.9 in
  `ubuntu:24.04`, in Docker with `CAP_NET_ADMIN`; the kernel tests in Docker Desktop's VM too):
  with the `metainfo` item and every `handle` dropped, two listings of an unchanged table are
  identical, and so is a listing after the same ruleset is loaded again. Each of these changed it,
  on both versions: `flags dormant`, a flushed chain or set, an added element or rule, the
  loopback accept replaced by `iif eth0 accept`, and the MSS clamp set to 500. The two versions
  list the items in different orders (1.1.3 puts the sets after the chains), which is why a
  listing is only compared with one the same nft printed. Loading the table again changes what
  `nft -a list` shows, which is how the kernel test tells a reload apart.
- nft 1.0.9 garbles a dormant table's `flags` in `nft -j` (2026-12-16): in Docker Desktop's VM it
  printed the table's comment in their place, and on CI's ubuntu-24.04 runner its output didn't
  parse (`unexpected EOF`), which failed every reconcile until `Check` took a listing it can't
  parse for a table that differs. The plain `nft list` showed `flags dormant` correctly on both.
- The terminal QR code (rsc.io/qr, which always uses mask 0) decodes byte for byte back to the
  rendered config with zbarimg.
- `go test ./...` also finds a Go package inside `web/node_modules` (from `flatted`). The
  Makefile lists Drawbridge's own packages instead, and golangci-lint excludes `web/`.
- `nft_rt` and `nft_exthdr` (the MSS clamp's `rt mtu` and `tcp option maxseg`) are compiled
  into `nf_tables.ko`, as are meta, payload, and the set types (`nf_tables-objs` in the
  kernel's `net/netfilter/Makefile`). They never appear in `/sys/module` or to `modprobe`. The
  ruleset's only separate nftables modules are `nft_chain_nat` and `nft_masq`, and `nft_ct` for the
  `ct state` rule once global IPv6 has been turned on (2026-12-23, `modinfo` on a 6.18 kernel).
- GitHub's `ubuntu-24.04` runner (2026-09-26): kernel 6.17.0-1022-azure, `ip` and `nft`
  preinstalled, and root through passwordless sudo. The modules load without
  `linux-modules-extra`, the preflight's probes all pass, and the kernel tests pass there
  (about 40 seconds).
- On that runner (2026-10-04), the drawbridge processes the kernel tests start printed nothing to
  standard error, and the journal is reachable there (the journal tests don't skip). Setting
  `JOURNAL_STREAM` with a journal socket present reproduces the silence exactly, so the runner
  evidently hands `JOURNAL_STREAM` to every step: a binary that sees it logs to the journal
  (`newLoggerAt`). `TestMain` unsets it, and the journal tests set it on their own daemon. A test
  that reads a child's output needs that, or it passes in a container and fails in CI.
- Current GitHub Actions majors: `actions/checkout@v7`, `actions/setup-go@v7`,
  `actions/setup-node@v7`, `actions/upload-artifact@v7`, `actions/download-artifact@v8`, and
  `golangci/golangci-lint-action@v9`. All run on Node 24.

**The reference platform as a dev host** (a session can run there: a Raspberry Pi 5 on Debian
13, aarch64, a 6.18 Raspberry Pi kernel, passwordless sudo, real IPv6, kernel WireGuard):

- `make test-integration` passes there (about 40 seconds), and the M1–M3 `.deb` installs, runs,
  upgrades in place, and keeps the tunnel up.
- `make test-go` fails on every package with "ThreadSanitizer: unsupported VMA range": the
  kernel's 47-bit address space is one bit short of what the race detector supports. Run
  `go test ./cmd/... ./internal/...` without `-race` there; CI runs the race detector.
- `make test-e2e` can't start Playwright's Chromium: the host is headless and lacks its libraries
  (`libatk`, `libgbm`, and others). Run the tests in Playwright's container instead, which is
  rootless and leaves the host alone: `docker run --rm --ipc=host -v "$PWD":/work -w /work/web
  -e DRAWBRIDGE_BIN=/work/dist/drawbridge mcr.microsoft.com/playwright:v1.63.0-noble npx
  playwright test` (after `make deb` or `make build`; the image's version matches
  `@playwright/test`).
- Where Go and Node were installed by hand (`/usr/local/go/bin`, nvm's `bin`), the tools' PATH
  can miss them until the shell is restarted.

**The upgrade matrix** (2026-10-04, Docker Desktop's VM, a 7.0 aarch64 kernel with WireGuard):

- The repository's history starts at the "Initial commit" (`72174d0`, 2026-09-29), which is schema
  5. Schemas 1 to 4 can't be built again, which is why the data half of the matrix writes its old
  databases by hand. From schema 5 on, every schema's build is in the history and builds with a
  plain `go build` (`CGO_ENABLED=0`, no web build needed: the daemon starts without the UI).
- The oldest build's CLI has what the upgrade test uses: `tunnel up`, `serve` with
  `--drift-interval`, `server set --endpoint`, `client add|pause|config`, `admin create`, and
  `events`. A flag added since (`--safe-apply-window`) is passed only to this build.
- The units order the daemon after the tunnel unit (`After=`), so under systemd the two shouldn't
  open an old database together. Two processes that did, in a test, failed before the fix: one on
  a snapshot name that `snapshot.NewPath` had picked for both, the other on `table users already
  exists`, from the migration the first had applied.

**dpkg's maintainer script arguments** (2026-10-04, a Debian 13 container with a dummy package):
`postinst configure <old-version>` is the call for an upgrade, a downgrade, and a reinstall after a
plain `remove` (not a purge), all alike. Only a first install, or an install after `purge`, has an
empty `$2`. A script can't tell the first three apart by its arguments.

**The docs site** (2026-10-04, Zensical 0.0.67, Python 3.13):

- Zensical is alpha (its PyPI classifier says so). `zensical build --strict` aborts with exit status
  1 (and a Python traceback) on a link to a page that doesn't exist and on an anchor that doesn't;
  `zensical serve --strict` is unsupported. A build of the whole of `docs/user_docs/` takes under
  half a second.
- It builds with Python-Markdown 3.11. Two GitHub habits quietly break there: a nested list
  indented 2 spaces comes out flat (a numbered sub-list becomes sibling bullets), and a list right
  after a paragraph, or an item right after the block paragraph or fence of the item above, is
  folded into that paragraph. `--strict` says nothing about either. Zensical gives the Markdown
  parser no `tab_length` option, so the fix is in the sources.
- GitHub's own renderer is available as `gh api markdown -X POST -f mode=markdown -F
  text=@FILE` (use `mode=markdown`; `mode=gfm` renders newlines as `<br>`, as a comment does). It
  proved that re-indenting `docs/PLAN.md` and three other pages changed nothing on GitHub: the
  HTML of every old and new page was identical once a random `data-identity` on the mermaid
  placeholder was masked.
- `zensical.toml` is the native config (`[project]`, `[project.theme]`, and
  `[project.markdown_extensions]`); `mkdocs.yml` also works but isn't used. The theme's `variant`
  is `modern` by default, and `classic` keeps Material's look. Zensical writes a `.cache/`
  directory that ignores itself.
- What publishes it: mike, Zensical's fork of it, run by `docs.yml`'s `publish` job, with
  `actions/setup-python@v7` at its current major. The Pages artifact actions (`configure-pages`,
  `upload-pages-artifact`, `deploy-pages`) aren't used any more: the Pages source is the `gh-pages`
  branch, a setting the maintainer switched by hand on 2026-10-09, along with allowing that branch
  in the `github-pages` environment.
- **mike** (2026-10-09, run against a local bare remote with Zensical 0.0.67 and the fork's
  `2.2.0+zensical-0.1.0`, and then by the workflow's first run on GitHub, which made `gh-pages`
  with `dev` in it, and by Pages once its source was switched, which served it; a release's
  publish hasn't been observed):
    - It isn't on PyPI: `requirements-docs.txt` pins `git+https://github.com/squidfunk/mike.git`
      to that tag, and both pip and uv accept the `+` in it.
    - It reads `zensical.toml` before `mkdocs.yml`, so no `mkdocs.yml` is needed, and builds with
      `zensical build --clean`, which isn't strict: `make docs` runs first in the workflow.
    - Aliases are symlinks unless `--alias-type redirect`, which is what the workflow and the
      release guide use, because whether Pages serves a symlink wasn't observed.
    - `mike list ALIAS` exits 1 when the alias doesn't exist (the workflow's test for "no release
      yet"). Publishing identical docs again warns "nothing changed in commit" and exits 0, so
      `--allow-empty` isn't needed.
    - The version selector shows an alias (`v0.1 latest`) only with `alias = true` under
      `[project.extra.version]`, which `zensical.toml` sets. It reads `versions.json`, which lists
      versions newest first.
    - mike never fetches (2026-10-10, against a local bare remote). It reads the clone's local
      `gh-pages`, or `origin/gh-pages` as of the last fetch when there's no local one, so in an old
      clone `mike list` is stale and a `--push` is refused as not a fast-forward, exit status 1,
      leaving its commit on the local branch (mike then warns that it has diverged). After `git
      fetch origin`, a local branch that is only behind is brought forward and the push works;
      after a refused push, `git branch -D gh-pages` and a fetch are the way back. The same
      refusal is what the loser of two overlapping publishes in `docs.yml` gets: its checkout
      fetches every branch, so it starts current and is refused only by a push in between.

**Proxy NDP and global IPv6** (2026-12-23, kernel 6.18 with real WireGuard, in unprivileged
namespaces on the reference platform; no real client, router, or ISP yet):

- `net.ipv6.conf.all.proxy_ndp=1` is enough: the interface's own `proxy_ndp` can stay 0.
- The pool's /96 on `wg0` beats the uplink's /64, so a client's address inside the LAN's prefix is
  routed into the tunnel.
- Replies keep coming after repeated unicast neighbor probes.
- The forward rule (`ct state != { established, related } drop`) blocks and allows as intended, with
  nft 1.0.9 and with the host's own.
- **Taking the uplink down deletes its proxy entries**, and bringing it up doesn't restore them. The
  next reconcile does.

**The plan's example ruleset** (§5.3) passes `nft -c` and loads in a network namespace with
nftables 1.0.9.

**M2 in the cloud container** (no WireGuard needed), with the daemon in a network namespace whose
uplink (the interface with the default route) is on 192.0.2.0/24, and a second interface on
198.51.100.0/24:

- LAN detection found exactly 192.0.2.0/24.
- With only the app's allowlist, `/healthz` answered 200 from the LAN and 403 from the other
  network. With the rendered ruleset loaded as well, the other network's connection timed out
  (dropped) and the LAN still got 200.
- Headless Chromium loaded the real SvelteKit build under the CSP with no violations, and an
  injected inline script didn't run.
- The M2 `.deb`'s daemon, run as the `drawbridge` user with only `CAP_NET_ADMIN`, created its
  certificate in `/var/lib/drawbridge/tls` (key 0600, directory 0700), logged the fingerprint
  and the setup token, served HTTPS on `:51821` to loopback and to the container's LAN address,
  and `drawbridge admin setup-token` showed both.
- Go's `tls.LoadX509KeyPair` fills in `Certificate.Leaf` (Go 1.23 and later).

**Still unverified** (plan §16): global IPv6 with a real client, router, and ISP
(docs/MANUAL_CHECKLIST.md §21), and CI's 6.17 kernel hasn't run its test yet. A routed /64 (M6, not
built) depends on the router accepting IPv6 static routes and on the ISP's delegated prefix size,
which vary by network.

**Verified on the reference platform** (docs/MANUAL_CHECKLIST.md): an IPv6 endpoint works when
the router allows inbound UDP 51820 to the host's stable address (with a real client,
2026-09-28).

**`drawbridge doctor`** (2026-09-29, the reference platform):

- Run as `drawbridge.service`'s sandbox (a transient `systemd-run` unit with the unit file's
  hardening properties, `--backend fake`, and a scratch state directory), every read worked:
  `/proc/sys`, `/sys/module`, `/run/systemd/timesync/synchronized`, netlink, `statfs`, the
  system resolver, and `nft -j list ruleset` with only `CAP_NET_ADMIN`. A binary under `/home`
  can't run in such a unit (`ProtectHome=yes`), so copy it somewhere under `/usr/local` first.
- The integration test (`test/integration/doctor_test.go`) drives the real kernel and real
  `nft -j` output: `accept_ra` 1 fails and 2 passes, forwarding off fails for each family, and
  another table's `policy drop` forward chain warns until a rule accepts `wg0`.
- `fwd` is an nftables keyword, so a chain can't be named that.

## Where things live

- `docs/PLAN.md` is the specification. Read it first. §13 has the planned repository layout.
- `docs/adr/` holds one decision record per decision in the plan's §3 (D1–D14).
- `docs/MANUAL_CHECKLIST.md` records what has actually run on real hardware.
- `docs/user_docs/` is the end user's documentation, and the only part of `docs/` the site
  publishes: `index.md` (what Drawbridge is), `getting-started.md` (what to have first, installing a
  release's package, and setting up after), and `guides/`, an index (the web UI's Help icon opens
  it) and one page for each topic: backup and restore, database snapshots, the web UI's TLS
  certificate, two-factor authentication, global IPv6, read-only API tokens, the Homepage dashboard,
  upgrading, and removing. A guide that says "Coming soon..." is a placeholder, and the index says
  so too.
- `docs/REQUIREMENTS.md` lists what a host and network need, and the known roadblocks. It's for
  contributors; the user docs say what an end user needs in their own words.
- `docs/releasing.md` is the maintainer's guide to cutting a release: the changelog pull request
  (the **Prepare release** workflow, `.github/workflows/prepare-release.yml`), checking and pushing
  the tag, trying the draft's own files on the Pi, publishing, and what to do when a step fails.
- `cmd/drawbridge/` is the binary: `serve` (serve.go), `tunnel`, `server`, `client`,
  `events` and `admin` (admin_cmd.go), `doctor` (doctor_cmd.go), `version`, and `help`.
- The core engine, in `internal/`:
  - `model/` holds the domain types and validation, and `store/` is SQLite with embedded
    migrations.
  - `keys/` generates keys and seals secrets; `ipam/` allocates addresses, and computes clients'
    global ones (global.go).
  - `wg/` is the WireGuard backend, a kernel implementation plus a fake for tests, and it lists,
    adds, and removes proxy NDP entries. `firewall/` renders and applies the nftables table; its
    golden files are in `testdata/`.
  - `reconcile/` applies the database to the kernel.
  - `service/` is the management logic: clients and settings (service.go), setup, logins, and
    sessions (auth.go), the event log (events.go), and global IPv6 (globalipv6.go). `control/` is
    the Unix-socket API and its client, and `views/` holds the JSON shapes both APIs share.
  - `clientconf/` renders client configs and terminal QR codes.
  - `diag/` holds the doctor's checks. The daemon runs them, not the CLI, because `nft -j list
    ruleset` needs `CAP_NET_ADMIN`. Every read goes through `diag.Host` (an `fs.FS` rooted at
    `/`, plus hooks for the routing table, the resolver, `statfs`, and nft), so a check is
    tested by handing it a `fstest.MapFS`. A check that can't read what it needs is a skip,
    never a fail. `service.Diagnose` feeds it the database's and the tunnel's state.
  - The event bus is in `service/eventbus.go`: `record` publishes each event it stores, and the
    stream subscribes. It never waits for a subscriber.
  - `journal/` logs to journald's native protocol, so a log record's attributes become fields
    (`DRAWBRIDGE_<KEY>`). `service.record` logs every event through it.
  - `adguard/` is the AdGuard Home REST client (persistent clients and the query log), and
    `adguard/adguardtest` an in-memory AdGuard Home that answers the way the real one was
    observed to ("Verified facts"). Tests use it, never a hand-written stub, so they fail the way
    the real one would.
  - `backup/` is the encrypted backup file (a chunked XChaCha20-Poly1305 stream under an Argon2id
    key, holding a gzipped tar of the manifest, the key, and the database) and `Restore`, which
    swaps it in. `store.Snapshot` is the `VACUUM INTO` copy it's made from.
  - `snapshot/` names, lists, and prunes the host's database snapshots, with no dependency on
    the store, which uses it for the one before a migration.
  - `store/storetest/` builds the databases older releases left (`Build`, with
    `store.WithSchemaLimit` making the schema) and reads them back through the current store
    (`Verify`); it has one feature per migration, and `Kept`, `Rows`, and `Schema` compare a
    database before and after an upgrade. Only tests import it.
  - `auth/` has password hashing, tokens, the login rate limiter, and TOTP codes and recovery codes
    (totp.go); `lan/` detects the LAN and the uplink's usable global prefixes, and builds the admin
    allowlist; `tlscert/` makes the self-signed certificate and holds the one in use (`Store`, which
    swaps it live and keeps the admin's own). `tlscert/tlscerttest` makes certificates for tests, so
    none is checked into the repository.
- `internal/api/` serves the JSON API (documented in `openapi.json`, with the security
  middleware in middleware.go) and the embedded web app. `internal/webui/` embeds the
  build that `make web` copies into `internal/webui/dist/`. `internal/sdnotify/` reports
  readiness to systemd, and `internal/version/` holds the build-time version.
- `zensical.toml` configures the docs site (the nav, the theme, the Markdown extensions) and
  `requirements-docs.txt` pins its build tools. `test/docs/` has the list check, a check that no
  tracked file names a `docs/….md` path that doesn't exist, and the diagram check below, all run by
  `make docs`.
- `docs/diagrams/stack.py` draws `stack.svg`, the diagram of the stack that the README shows. Only
  the script makes the SVG: change the drawing there, run `make diagrams`, and commit both.
  `test/docs/test_diagrams.py` fails when the two differ or a line of text won't fit its box, and
  the Docs workflow runs it when either file changes. `.gitattributes` marks the SVG
  `linguist-generated`, so a pull request's diff folds it and the script is what gets reviewed. Its
  facts come from the code as built, so a change to the units, the package's files, a default path
  or port, or the CLI's commands changes the drawing too, with `AS_OF` in the script set to the
  release it shows.
- `scripts/` holds the release's scripts (docs/PLAN.md §11.1): `install.sh` (what an admin runs),
  and `release-check.sh`, `release-notes.sh`, `release-verify.sh`, and `release-install-url.sh`
  (what `release.yml` runs; `release-notes.sh --unwrap` joins a section's wrapped lines, because
  GitHub shows a newline in a release's description as a line break, and `release-install-url.sh`
  makes the install guide's link for a release's notes), and
  `changelog-release.sh` (what the Prepare release workflow runs: it turns `[Unreleased]` into a
  version's section and rebuilds the links at the foot of `CHANGELOG.md`), and `docs-version.sh`
  (what `docs.yml` runs for a published release: the docs version it publishes as, and whether
  `latest` moves).
  `test/release/test.sh` and `test/install/test.sh` test them with throwaway repositories and a fake
  release page, and install nothing. `CHANGELOG.md` is in Keep a Changelog's form, with a section
  for each release (`## [vX.Y.Z] — date`) under `[Unreleased]`, which is the release's notes.
  `.github/workflows/release.yml` is the workflow.
- `test/packaging/test.sh` runs the maintainer scripts through real `dpkg`, with a fake
  `systemctl` that models what the scripts use (a unit is enabled when its link resolves, active
  by a marker, and a flag makes it fail to start), and records the calls.
- `test/integration/` holds the kernel tests (build tag `integration`), and the upgrade test with
  its list of older builds (`upgrade-from.txt`) and the script that builds and runs them
  (`upgrade.sh`).
- `web/` is the SvelteKit app. `src/routes/(auth)/` holds setup and login, and
  `src/routes/(app)/` everything behind a session (its `+layout.ts` is the guard, and asks
  again after a dropped request, `src/lib/retry.ts`, because a load that throws ends in the
  error page). `src/routes/+error.svelte` is that page: it says what failed
  (`src/hooks.client.ts` puts the cause in the error) and has Try Again. `src/lib/` has the API
  client (`api.ts`), formatting (`format.ts`), and components. `e2e/` holds the Playwright tests.
- `packaging/` holds:
  - Both systemd units.
  - The sysusers.d, sysctl.d, modules-load.d, and NetworkManager drop-ins.
  - `libexec/accept-ra`, which `postinst` runs (installed at `/usr/lib/drawbridge/accept-ra`).
  - The maintainer scripts and `nfpm.yaml`.
- `.github/workflows/ci.yml` is CI. Its golangci-lint version must match the Makefile's.
- `README.md` is the short project description.

## Agent skills

### Issue tracker

Issues live in GitHub Issues for `stuffam/drawbridge`, through the `gh` CLI. See
`docs/agents/issue-tracker.md`.

### Triage labels

The five default labels: `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, and
`wontfix`. See `docs/agents/triage-labels.md`.

### Domain docs

Single-context: `docs/adr/` at the repo root, and a `CONTEXT.md` glossary once terms get resolved
(none exists yet; the `domain-modeling` skill creates it). See `docs/agents/domain.md`.
