# Changelog

All notable changes to Trinetra (formerly serverwatch) are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
uses [semantic versioning](https://semver.org/spec/v2.0.0.html). Dates are
YYYY-MM-DD. Preview builds are cut as `vX.Y.Z-beta.N` tags on the `develop`
branch; stable releases are tagged on `main`.

## [Unreleased]

## [0.8.0] - 2026-12-15

The stable cut of the `0.7.0-beta.1`…`beta.4` and `0.8.0-beta.1`…`beta.3`
lines (no stable 0.7.0 was released). Everything below is the beta content
promoted unchanged; see the beta entries for full detail. Highlights:

- **Plugins.** Installable, signed and sandboxed plugins from the
  [registry](https://github.com/InfoDiveLabs/trinetra-plugins), each running
  with only the permissions you approve, in the strongest isolation the host
  offers (systemd, a namespace jail as root, or a user-namespace jail). Managed
  with `trinetra plugin` and the **Integrations** page, pushed across a fleet
  with per-node consent. First-party plugins include uptime, slo, containers,
  issues, channels (Teams, Matrix, PagerDuty, Opsgenie, Pushover), digest,
  forecast, correlate, heartbeat, logwatch, proxmox, gpu, assets, noise,
  prometheus and mcp.
- **Plugins on the core screens.** Plugin actions, columns and drawer sections
  on Monitoring, Fleet, Alerts and Errors; every action asks in a dialog that
  names the plugin, verb, target and node. Installing or updating a plugin
  shows where it appears, and an update that adds a place waits for approval.
- **Container control.** `docker.control`, `docker.prune` and `docker.update`
  permissions, each through a broker that re-checks the target, never touches
  Trinetra's own container, and writes an audit log.
- **Error journal and crash reports.** Warnings, errors and panics of the
  daemon, web UI, brokers and plugins are recorded, redacted, under
  `/var/lib/trinetra/errors`; daemon loops recover from panics; `trinetra
  errors`, `trinetra doctor` and the admin **Errors** page show them, fleet-wide
  on a master.
- **Staged fleet rollouts.** A master rolls signed releases out to its
  children in stages (canary, batches, soak, automatic pause on failure), with
  a **Fleet updates** page. (#143)
- **ZFS pools**, Telegram dashboard cards with `/mute` (#104), per-container
  CPU and memory history and live log follow (#111, #115), per-channel delivery
  outcomes in alert history, and a one-line install script.
- **Reproducible, static release binaries** with a rebuild check before the
  maintainer co-signs (#137); the 0.6.0 amd64 binaries did not run on musl.
- **Plugin SDK** as its own module (`github.com/InfoDiveLabs/trinetra/sdk`,
  v0.4.0, host_api 1.5) with the `trinetra-plugin` developer CLI.
- **Fixes** for fleet alert history and incident timelines (#184, #192),
  duplicate down pages after a partition (#144), double-escaped alert text
  (#185), `trinetra-web` outliving the daemon (#190), passkey errors on the
  login page (#193), and SMART on hosts without smartmontools.

### Upgrading from 0.6.0

- Plugins need isolation to run. Hosts running as root under systemd need
  nothing; for a non-root daemon on Ubuntu 23.10 or later, run
  `sudo trinetra apparmor-install`. `sudo trinetra doctor` says what a host
  lacks.
- `plugins.*` config keys can be changed only on the host (the config file
  plus `SIGHUP`, or `sudo trinetra config set`), not from the web UI, the
  control socket or a fleet push.
- `go install github.com/InfoDiveLabs/trinetra/cmd/trinetra@<version>` no
  longer works. Use a release binary or build from a checkout.
- Fleet: upgrade the master and its children together. A plugin push between
  a master and a node on different versions can be refused (it fails closed)
  until both run 0.8.0.

## [0.8.0-beta.3] - 2026-12-12

### Added

- Plugin actions, columns and drawer sections on the core screens (host_api 1.5): plugin row actions and columns now appear on Monitoring (containers get actions and columns; services and processes get columns only), Fleet nodes, Alerts and Errors, and drawer sections in container details, the host page and alert details. A button runs from the row or the drawer, and the table and an open drawer refresh in place afterwards. An alert page can carry a plugin section (`alert.section`). Plugin authors: see `sdk/CHANGELOG.md` for SDK v0.4.0.
- A confirmation dialog for every plugin action. It names the plugin, verb, target and node (not the permission id), and shows the plugin's own text, cut to 160 runes, apart from Trinetra's. A critical action still asks for the typed host name and a passkey.
- A page reference may carry one parameter: `trinetra:page/<id>?<key>=<val>`. Trinetra passes it to that plugin's own page only, never to another slot or plugin.
- Sidebar: at most 8 plugin pages sit under each core heading (Monitor and the others); the rest form a Plugins group directly under Monitor. A page your role cannot open is not listed. A plugin page that is turned off now says so, with a link to Integrations for an admin, instead of "Not found".
- `systemd.read` (tier low) and `proc.read` (tier medium) can be granted. They open no host method; they gate service and process columns.

### Changed

- Placement consent. Installing or updating a plugin now shows "Appears in", the places on the core screens it adds itself to, on the web consent and plan pages and in the CLI. An update that adds a place waits for your approval, as one that adds a permission does, so an updated plugin that gains an action, column, section or tile (the first-party plugins that add one) waits for one re-consent. A sidebar place under Monitor counts too: proxmox, forecast and logwatch gain one in their next update, so each asks for approval again, as the plugins that gained an action, column or section do. It is enforced for every slot that appears on a core screen, at every host_api, through the same list the consent digest covers. A plugin you approved before this release keeps the places it already had: an update that adds none asks for nothing and keeps its sections.
- Older plugins with sections get new consent digests. A plugin that declares host_api ^1.4 or older and has sections (or nav pages) now has its sections counted as places, so its digest differs from beta.2's. A node that counts these sections refuses a push whose consent digest was made without them, so a push of such a plugin between a master and a node on different versions is refused, failing closed, until both are upgraded.
- A scripted `trinetra plugin enable <id> --accept=...` for a plugin that has sections now also needs `--consent <digest>`, because the sections count as places. Run the command once without `--consent`: it prints the digest to pass.
- New slots need host_api 1.5. `alert.section`, and nav pages under Monitor or Settings, are refused for a plugin that declares less. `alert.section` always needs `alerts.read`.
- Text with a bidi or C1 control character is handled at every host_api, including plugins that declared 1.4 or older. A widget title, key, name or label (and a table cell's text in a widget) makes only that widget show a refusal card; the rest of the view renders. A plugin action's label or confirm text is replaced with Trinetra's own wording. A cell in a row column is left empty. Dashboard tile text makes the tile absent.
- Every plugin action runs by POST with the CSRF token. Opening the confirmation by GET only shows it, so a link from another site cannot run an action.
- A meter outside 0 to 1 is set to the nearest end; a NaN meter is dropped. A row-column cell longer than 120 bytes is cut and ends in "…".
- A plugin dashboard tile whose value does not start with a digit is drawn in the small word style (like "Online") and takes no tone. Saving the dashboard with more than 4 tiles shows "Pick at most 4 tiles."
- The refusal shown for a container that was created but never started names the reason and says to start it once with Docker.
- Empty plugin cells use the same dash as core cells in the same table.
- Confirmation is a dialog with no "Run it" checkbox, for every plugin action, Start included. `min_role` is now enforced on `action` and `form` widgets, so a viewer no longer sees buttons such as the digest's "Send now".
- Empty plugin panels and sections disappear from the dashboard and the host page.
- Stop, restart and other disruptive plugin actions use the danger style in the container drawer and in the dialog, and the result reads "Stopped ua-api-gateway on audit-host." in place of "Trinetra ran ...".
- On Monitoring, State and Container stay in view on the left when a table with plugin columns scrolls sideways. Names wrap at word boundaries, and a wrapped plugin cell is cut at two lines with the full text on hover.
- Updated first-party plugins move off their own pages: containers and issues act on Monitoring, Errors and Alerts, and correlate's reports are an alert-detail section. A plugin's row hooks for a child node in a fleet also need the plugin installed on the master.
- Sidebar order is Monitor, Fleet (Fleet, Incidents, Fleet updates, Silences), Status page, Settings. Alerting, Fleet admin, Managed config and Audit moved from Fleet to the end of Settings, so Settings and Plugins no longer sit below the fold. A sidebar taller than the window shows a shadow at the edge that has more entries.
- Dashboard: the Active alerts panel lists six alerts, critical first and oldest first, with "View all N alerts". Alerts raised by a plugin read "from Uptime" instead of showing the plugin's key. The seven resource tiles fill two even rows, plugin panels pack two to a row, and a disk trend needs 48 hours of history before it shows "full in N days" (until then the cell shows a dash). The panel picker lists Tiles and Panels separately.
- Alerts: the Severity column shows critical or warning (it said "active" on every row), the zero-count tiles are no longer red or amber, and on a phone each alert card drops the duplicate Ack and Draft buttons that the alert drawer carries. The drawer shows the Source (a link to the plugin's page) and keeps the internal key at the bottom.
- Monitoring: a refused Start on a container that never ran says why next to the button in the table row, as in the drawer. The Container column keeps at least 16 characters, and on a phone the select checkbox sits in the card's header.
- Integrations: cards list failing and degraded plugins first, then ones with an update to review, show only the badges that are not the default, and offer one update button. A plugin's page opens with its settings, alert rules, targets and push; permissions, "Appears in", consents, logs and Remove are under "About this plugin". The update consent page reads "Review the Container control 0.1.0 → 0.2.0 update" with Approve update and Not now, and lists "Appears in" once with the new places marked.
- Action results drop "Trinetra ran": a plain action reads "Ran Send now: done.", and a stopped or restarted container reads "Stopped web on node." with Trinetra's own note "The container list updates within a minute." The result line always starts with Trinetra's words; the plugin's text comes after it, marked "The plugin says".
- Errors: the same warning from several plugins is one row ("16 plugins: running without cgroup limits (rlimits only)") with the plugins listed under it.
- Plugin charts start at their first data point instead of showing a 6 hour axis with a sliver at the edge, and say "No data yet" when empty. Chart legends no longer use the table-header capitals. Fleet count tiles at zero are not toned, and the node table comes first on a phone.

### Fixed

- SMART on a host without smartmontools: the smart collector is skipped instead of failing, so a fresh install no longer fires a critical "collector smart failing" alert. An installed smartctl that fails still reports.

## [0.8.0-beta.2] - 2026-12-11

### Added

- An error journal: every warning, error and panic of the daemon, `trinetra-web`, the plugin brokers and the plugins is recorded in `/var/lib/trinetra/errors/journal.jsonl` (`0700` directory, `0600` files, rotated at 8 MiB with three old files kept). Repeats of the same error within a minute are folded into a count under one stable `err_id`. A full or read-only disk never blocks or stops the daemon. Stderr lines are unchanged.
- Panic safety: every daemon goroutine runs under a recover. A panicking loop is journaled and restarted with a backoff from 1 s to 5 minutes; after 5 panics in 10 minutes it stops and raises one warning alert, `component <name> stopped after repeated panics`. The control socket, fleet and plugin host listeners stop at the first panic. Monitoring and alerting keep running. A test fails the build on a new bare `go` statement.
- Crash reports: a panic on the main goroutine, a fatal exit, or a Go runtime crash of the daemon or `trinetra-web` leaves `errors/crash-<time>.json` with every goroutine's stack (at most 1 MiB, redacted), the version, uptime and the config file's SHA-256, never the config. The newest 10 are kept.
- `trinetra errors [--since 24h] [--component C] [--host H] [--json]` and `trinetra errors show <err_id>`. They read through the daemon, or the files when the daemon is not running.
- `trinetra doctor` prints `errors: N in the last 24 h, M crash reports (latest ...)`, with the journal's size and fixes for a missing, mis-permissioned or unreadable directory.
- The Errors page (`/errors`, admins only): error groups with time, component and host filters, one page per error with its stack, fields and recent occurrences, and the crash reports.
- `trinetra-web` sends its warnings, errors and panics to the daemon's journal, and a handler panic answers `500` instead of dropping the connection.
- Every journal record is redacted as it is written, the daemon's own log lines included, so a Telegram bot token in a failed send's URL does not reach the Errors page or `trinetra errors show`. Stderr is unchanged.
- Plugins: a handler panic (SDK v0.3.0), `ReportError`, `warn` and `error` log lines, and an unrequested exit with the last 4 KiB of output are journaled under `plugin:<id>`, capped at 60 records and 256 KiB a minute per plugin.
- `errors.read` (tier medium, host_api 1.4): a plugin may read the journal, redacted, without command lines or command output, at most 100 groups a call and 120 calls a minute.
- The `link` widget (host_api 1.4): up to 4 https links per widget, opened in a new tab, with the destination host shown in punycode. IP hosts, credentials in the URL, bidi and C1 controls in labels, and URLs that carry something the redactor would remove are refused. A refused link widget shows `this link was refused: <reason>` in its place, the reason is journaled, and the rest of the view still renders.
- Fleet: children send their journal records to the master once a minute (at most 200 records and 128 KiB a batch), redacted and without command lines or output, through their own `outbox-errors/` spool. The master files them under the node's name, scopes their `err_id` to the node and rate-limits each node. An older master ignores them.
- Plugin SDK v0.3.0 and host_api 1.4. See `sdk/CHANGELOG.md`.

### Changed

- Behaviour change: failed plugin Docker actions are journal records under `broker:<permission>`, read with `trinetra errors --component broker`, and no longer go to `<state>/plugins/broker-errors.jsonl`. Existing `broker-errors.jsonl` files are imported into the journal once at the next start and removed.
- The plugin crash-loop line is logged at error level.
- TLS handshake errors from the web server and the fleet listener are logged at info level, so internet scanners do not fill the journal. IP addresses in a message no longer split its `err_id`, so repeats from different peers fold.
- `trinetra alerts --since` accepts whole days (`7d`), as its help text says, and `trinetra alerts --since 24h` without `list` lists. It now refuses zero and negative values.
- Plugin pages and container drawers no longer show an action button whose target Trinetra would refuse as protected: its own container, a container sharing its network or process namespace, a name in `plugins.control_deny`, or a Compose project holding one of these. The check at the click still decides.
- The web audit line of a plugin action the plugin reported as failed now ends `[sent; plugin reported failure]` instead of `[sent]`.
- The targets picker clears the ticked names when you choose **All** or **Only labelled**, and picks **Only the names below** when you tick a name.

### Fixed

- A plugin setting that fails its schema (for example a `pattern`) is shown on the web settings form next to the field, with status 400, instead of an HTTP 500 and a generic message. The field errors were lost crossing the control socket. A pattern failure reads `does not match the expected format: <the field's description>`.
- Re-enabling a plugin that had `failed` no longer drops its container targets. The consent page shows the kept targets and can clear them.
- Accepting a plugin update on the web no longer touches the targets of permissions the update does not show.
- A non-root daemon fell back to isolation tier `none` when a file or filesystem was mounted below `/usr`, `/lib*`, `/bin` or `/sbin`, as `docker run --init` does with `/sbin/docker-init`. In the user-namespace tier the jail now binds those directories with every mount below them, makes each of those mounts read-only, nosuid and nodev, and refuses to start a plugin if any is not. Files and sockets inside such mounts are reachable read-only from the jail, so do not mount sockets or secrets below these directories. The root tiers are unchanged and do not show those mounts. `doctor` no longer blames user namespaces when the jail's mounts are what failed.
- `trinetra plugin info` prints the verbs and targets granted to each permission, as the handbook said it did.
- `trinetra plugin enable <id> --consent <digest>` takes the digest as a separate argument, before or after the id. The usage lines list `--consent`.
- The handbook said Compose files for `docker.update` may be owned by root or the daemon's user, and that build contexts and Dockerfiles are checked. Files must be owned by root, and build contexts are not read, since `up` runs with `--no-build`. The refusal now reads `is owned by uid N, not root`.

### Documentation

- Installation lists the directories a non-root daemon started without systemd must own, and what follows from that for `config set` and `plugin install <file>`.
- The security chapter states the remaining container-control limits: Docker error lines and Compose output can name host paths, containers Trinetra depends on without sharing a namespace are not protected (list them in `plugins.control_deny`), one bind-mounted, joined-network layout hides the network owner, and docker-in-docker or unrecognised cgroup v1 layouts turn container control off.

## [0.8.0-beta.1] - 2026-12-11

### Added

- Plugin SDK v0.2.0: container permissions and table row actions. See `sdk/CHANGELOG.md`.
- Grantable container permissions, each with its broker: `docker.control` (start, stop, restart, pause, unpause or kill an admin-picked container), `docker.prune` (dangling images, build cache, or images no container uses created more than 24 hours ago) and `docker.update` (`docker compose pull` and `up -d --no-build` on an admin-picked Compose project whose files are root- or daemon-owned and not writable by others). Trinetra's own container, and any container sharing its network namespace, is never a target.
- `docker.read` plugins see each container's image, health, restarts, start time, Compose project and allow-listed labels, and can read the `docker.df` disk-usage summary.
- Plugin tables can carry per-row action buttons; the confirm line names the target the host bound into the click.
- Trinetra detects whether it runs in a container and logs the result at start.
- The `containers` plugin (registry, 0.1.0): Start, Stop and Restart buttons in the container drawer and a Containers page for the containers an admin picks. Needs Trinetra 0.8.0-beta.1.
- `trinetra doctor` prints `Trinetra's own container:`, a `plugin docker` line for each plugin Docker path (read, control, prune, compose) naming the sudoers rule it still needs, a `plugin unisolated:` warning that unisolated plugins are not a security boundary and what the daemon's user reaches (Docker by sudo or socket), `docker compose plugin:` and `plugin audit log:`. `sudo trinetra doctor` shows the running daemon's own report, and otherwise checks sudo (including NOPASSWD) and the Docker socket (`DOCKER_HOST`) as the unit's user, or says `unknown`.
- The plugin audit log rotates at 8 MiB and keeps three old files, under a file lock shared by the daemon and the command line; a rotation that fails refuses the action.
- A plugin that provides a capability and holds unattended use of a ticketed permission shows a `shared:` line at consent.
- Plugin SDK v0.1.1: `trinetra-plugin check --changed --list` and `check --build-only`, `new` regenerates CODEOWNERS, the placeholder maintainer is refused, and `go.mod` is read exactly. See `sdk/CHANGELOG.md`.
- host_api 1.3 groundwork for plugin permissions: risk tiers, scoped grants with admin-picked targets, click tickets, an action and audit framework, a job runner and a probe runner. No new grantable permission yet; each lands with its broker in a later release.
- Plugin consent is grouped by tier. Unverified plugins are capped at `high` and need the plugin id typed. Critical permissions are registry-only unless `plugins.unverified_max_risk` is raised.
- `plugins.control_deny`, `plugins.accept_pushed_control` and `plugins.unverified_max_risk` config keys.
- `trinetra plugin info`, `trinetra plugin scope <id> [--containers a,b|none]` and `--confirm-id`.
- `trinetra doctor` prints a `plugin control:` line.
- `trinetra-plugin check` warns about a manifest with more than 8 permissions or 2 critical ones.
- The plugin SDK is its own Go module, `github.com/InfoDiveLabs/trinetra/sdk`, tagged `sdk/vX.Y.Z` from `sdk/v0.1.0`. Plugins import `github.com/InfoDiveLabs/trinetra/sdk/pluginsdk` (and `.../sdk/pluginsdktest`) in place of `pkg/pluginsdk`. See [`sdk/README.md`](sdk/README.md).
- `trinetra-plugin`, the plugin developer CLI: `new`, `test`, `run`, `check`, `fmt`, `bump`, `build` and `package`. Install it with `go install github.com/InfoDiveLabs/trinetra/sdk/cmd/trinetra-plugin@latest`.

### Changed

- `docker.update` checks every file Compose reads (includes, extends, env files, label files, secret and config files) for ownership and refuses a project it cannot check statically, including nested includes. A plugin sees a generic refusal; the detail goes to the audit log.
- A Docker command that times out under `sudo` is stopped by signalling `sudo` (SIGTERM, then SIGKILL after 5 s), and the container stays busy until the command has exited. Each failed plugin Docker action is recorded in `<state>/plugins/broker-errors.jsonl`.
- Container actions re-inspect the container just before acting, protect the container whose process namespace Trinetra joined, refuse unknown and ungranted names with the same text, and are rate-limited before they start (admin clicks have their own limit).
- Web click tickets cannot be replayed after a restart, a clock change or a suspend, and are capped per user. A plugin restarts when an admin changes its targets.
- Plugins that run unisolated under a non-root daemon start with `no_new_privs`, and the daemon makes itself non-dumpable before the first one starts, so they cannot use `sudo` or ptrace the daemon. They still run as the daemon's user and are not a security boundary.
- Plugins, first-party ones included, are built, checked and published from the [registry](https://github.com/InfoDiveLabs/trinetra-plugins), no longer from this repository. The plugin author handbook moved to the registry's [`docs/`](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/docs); [`docs/plugins`](docs/plugins/README.md) here points to it.
- Behaviour change: `go install github.com/InfoDiveLabs/trinetra/cmd/trinetra@<version>` no longer works, because the root `go.mod` replaces the SDK with `./sdk`. Use a release binary or build from a checkout.
- `trinetra-release cosign` shows the SDK version, Go version and origin a plugin draft was built with, and checks its `build-info.json` against the `trinetra-build:` line of the release notes. A missing, unreadable or mismatched file needs the typed `<id>@<version>` and is refused when `TRINETRA_MAINT_PASSPHRASE_FILE` is set.
- Behaviour change: `plugins.*` config keys can be changed only on the host (config file plus `SIGHUP`, or `sudo trinetra config set`). The web UI, the control socket and fleet pushes now refuse to change them.

### Removed

- Behaviour change: `trinetra plugin lint`. It now prints where the check moved and exits 2; use `trinetra-plugin check`.
- `trinetra-registry check`, `source-digest` and `bump-check`. The registry runs `trinetra-plugin check`, `digest` and `bump` instead.
- A Trinetra release co-sign no longer starts the registry's `release.yml`.

## [0.7.0-beta.4] - 2026-12-09

Plugin CI and release tooling: version-bump enforcement, a single registry
dispatch per co-sign run, and a smoke test that uses plugins built from the
checkout.

### Changed

- The `uptime`, `slo` and `prometheus` plugins are rebuilt on the current Go
  (0.4.1, 0.3.1 and 0.2.1).
- `trinetra-release cosign` batches plugin signatures and starts the
  registry's `release.yml` once per run, once the registry update lands; Ctrl-C still dispatches the
  signatures already uploaded. The co-sign screen shows the CI-reported build
  info, labelled unsigned.
- The plugin smoke test uses plugins built from the checkout, and a daily
  `registry-live` job checks the live registry.
- First-party plugins are published from Trinetra releases; the registry runs
  a single `release.yml` that also re-signs the index and serves as the manual
  retry, once the registry update lands.

### Added

- `scripts/check-plugin-versions.sh` (CI job `plugin-versions`) fails a change
  to a plugin that does not raise its version.
- A weekly `go-latest` workflow checks `go.mod` against the latest stable Go.

## [0.7.0-beta.3] - 2026-12-09

Plugins, batch 2: isolation on every host, host log files, ping and resource
requests, and plugins that build on each other. Also new: ZFS pool
monitoring, more first-party plugins, plugin alert channels and per-channel
delivery outcomes in alert history.

### Upgrading

- **Plugins now need isolation to run.** A host without a usable systemd and
  without namespace support for the user the daemon runs as stops starting
  plugins ("not started: this host cannot isolate plugins") unless
  `plugins.allow_unisolated` is set to `true`. `sudo trinetra doctor` says why
  and how to fix it; on Ubuntu 23.10 and later with a non-root daemon, run
  `sudo trinetra apparmor-install`. Hosts running as root on systemd are
  unaffected.
- **Plugins built with an older SDK must be updated.** A plugin now has to
  carry its own identity; one that does not (such as the first `uptime` and
  `prometheus` releases) is refused with "rebuild with pluginsdk" and shows
  as failed. `trinetra plugin update` fetches the new versions; a plugin that
  was not running when it is updated stays stopped, and the update says
  "updated; enable to start". Run `trinetra plugin enable <id>` for each.
  A fresh install of those first releases is refused by the manifest check
  (for example "config_schema property ... needs a title"); install the
  latest version instead.
- **Plugins can no longer open `/var/log` directly** on systemd hosts. Reading
  host logs is now the `logs.files` permission.
- **beta.2 hosts cannot run the new plugin versions.** Plugins that need host
  API ^1.2 (`uptime` 0.4.0, `slo` 0.3.0) install only on this release or
  newer; `trinetra plugin install` on a beta.2 host refuses them with a
  manifest error ("unknown field"), and pinning an older version still works.

### Added

- **Bind filter.** Plugins without `net.listen` can no longer bind a fixed TCP
  or UDP port in the systemd and root-namespace tiers, including on systemd
  builds without BPF support (Ubuntu 22.04 and 24.04, Debian 12), where
  `SocketBindDeny` enforced nothing. The daemon loads the filter itself with
  `bpf(2)`; explicit port-0 binds keep working, and choosing the ephemeral port with `IP_LOCAL_PORT_RANGE` is refused. Tier-1 plugins can open only
  TCP and UDP inet sockets (no SCTP, MPTCP or ping sockets), as in tier 2. A
  non-root daemon cannot load it and says `no UDP bind restriction`.
- **Four isolation tiers.** Plugins run in the strongest isolation the host
  offers: systemd, then Trinetra's own namespace jail as root, then the same
  jail through a user namespace for a non-root daemon. The tier is probed at
  every start and shown by `trinetra plugin list`, `plugin status`, the
  Integrations page and `trinetra doctor`; a start that finds a weaker tier
  raises the info alert `plugins.isolation.weakened`. `plugins.allow_unisolated`
  opts in to running with no isolation (a standing warning is shown).
  `trinetra apparmor-install` installs the AppArmor profile non-root user
  namespaces need on Ubuntu 23.10 and later.
- **`logs.files` permission.** A plugin can read the host log files its
  manifest names (up to 8 patterns, such as `/var/log/nginx/*.log`), through
  the daemon. Patterns must lie in `plugins.log_roots` (default `/var/log`);
  authentication, audit and journal logs are never served, and symbolic links
  are never followed. The consent screen lists the exact patterns.
- **`net.icmp` permission.** A plugin can ping through the daemon, up to 5
  echoes a call, without any network access of its own.
- **`resources.raise` permission.** A plugin can ask for more than the default
  256M memory, 50% CPU and 64 tasks, up to the ceilings `plugins.max_memory`
  (1G), `plugins.max_cpu` (200%) and `plugins.max_tasks` (512). A request above
  a ceiling refuses the install. The consent screen shows the requested values.
- **Scope-aware consent.** An update that adds a log pattern or asks for more
  resources now waits for your consent, like a new permission.
- **Capabilities.** Plugins can provide named services and data to other
  plugins (`checks@1`) and require them, through contracts the host enforces.
  `trinetra plugin bind <consumer> <capability> <provider>` chooses between
  providers; the plugin pages show what a plugin uses and provides.
  `trinetra plugin remove --force` disables the plugins that depend on the one
  being removed. The registry signs a capabilities catalog next to the plugin
  index. See the [capabilities guide](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/capabilities.md).
- **Install plans.** Installing a plugin that needs a provider shows it and
  installs the verified default provider with it; fleet pushes confirm the
  providers once for all nodes.
- **Author tooling.** `trinetra plugin lint` checks a plugin's manifest and
  source (undeclared and unused permissions, host API minimums, naming,
  capabilities); `--fix` writes the README permissions block. Plugins embed
  their `plugin.json`, and `<binary> manifest` prints it. Manifests gain
  `permission_reasons`, shown on the consent screens.
- **ZFS pools.** When `zpool` is installed, each pool gets a health check, a
  capacity check, a data-errors alert and a scrub-age warning
  (`collect.zfs`, `collect.zfs_scrub_max_days`), with a pools table on the host
  page and a `zpool:` line in `trinetra doctor`.
- **Plugin alert channels.** A plugin with `alerts.deliver` can add channel
  types (`plugin:<id>/<kind>`), listed by `trinetra channel types` and the web
  Notifications page. The new `channels` plugin adds Microsoft Teams, Matrix,
  PagerDuty, Opsgenie and Pushover; PagerDuty and Opsgenie alerts resolve when
  the alert recovers.
- **`notify.send` permission.** A plugin can send a one-off report (such as a
  digest) through your notification channels, at most 6 an hour; it appears in
  alert history as a report and is never an active alert.
- **Delivery outcomes in alert history.** `trinetra alerts` and the history
  page show, per channel, whether each notification was delivered, with
  retries. Outcomes are kept in a separate `alertlog-deliveries.jsonl`.
- **Channel health.** The `channels` plugin reports `ok` once started and `degraded`
  with the last delivery error until the next success.
- **More first-party plugins.** `forecast` (capacity forecasting), `correlate`
  (what changed when an alert fired), `heartbeat` (cron and backup check-ins),
  `mcp` (read-only assistant access), `slo` (error budgets and burn-rate
  alerts), `assets` (costs and renewals), `digest` (daily or weekly report),
  `logwatch` (alerts on container log patterns), `proxmox` (Proxmox VE and
  Backup Server, including PBS namespaces and unavailable datastores), `gpu`
  (NVIDIA, AMD and Intel) and `noise` (suggests fixes for alerts that cry
  wolf).
- **First-party plugins.** `uptime` 0.4.0 provides `checks@1`; `slo` 0.3.0 can
  track an uptime check with `series=checks:<name>`. Both need host API ^1.2.

### Changed

- **`trinetra plugin install` now asks before installing required providers;
  scripts pass `--yes`.**
- **`trinetra-release cosign` asks `Co-sign <target>? [y/N]`** instead of
  making you retype the version; typing the version still works.
- **uptime** gains domain-expiry (RDAP), SMTP and IMAP checks, per-check
  availability objectives (`slo=`, `slo_window=`) with burn-rate alerts,
  per-location results on a fleet master and a `down_everywhere` alert.
- The web channel form now offers every built-in type (including Discord and
  Gotify) and shows the selected type's settings; plugin panels on the
  dashboard pack stat tiles in a grid; plugin chart legends show values on
  hover.
- History charts at automatic resolution fall back to raw samples when the
  rollup does not cover the range.
- Each plugin now gets its own user and group id where the host allows it, so
  plugins cannot read each other's tokens or data. The host also refuses any
  plugin call until the plugin has identified itself and matches its installed
  manifest.

### Security

- **Plugin token files.** Fixed how a plugin's token file is created on hosts
  that run plugins without systemd, so a plugin can no longer interfere with
  it. The token is now staged out of the plugin's reach and opened without
  following links. This also affected 0.7.0-beta.2.

## [0.7.0-beta.2] - 2026-12-08

Beta of the plugin system. Install it on a beta-channel host
(`sudo trinetra config set update.channel beta`) to try it before 0.7.0.

### Added

- **Plugins.** Trinetra can now run installable plugins: separate programs
  that add checks, metrics, exporters or pages without changing the core.
  Each plugin runs as its own sandboxed systemd service under a per-plugin
  dynamic user, gets only the permissions you approve when enabling it, and
  talks to the daemon over a local socket with its own token. A crashed
  plugin is restarted; after 5 crashes in 10 minutes it is marked failed and
  an alert is raised. Plugins stop with the daemon.
  Managed with `trinetra plugin` and the new **Integrations** page. See the
  [handbook](docs/handbook/15-plugins.md).
- **Signed plugin registry.** Plugins come from
  [InfoDiveLabs/trinetra-plugins](https://github.com/InfoDiveLabs/trinetra-plugins).
  A plugin is shown as verified only when its manifest carries both the CI
  and the maintainer signature, checked against the release keys compiled
  into your build; the catalog index is signed with the pointer key, expires
  after 21 days and can revoke versions. Unverified local plugins need
  `plugins.allow_unverified`.
- **First plugins.** `uptime` (HTTP(S), TCP, TLS-expiry and DNS checks with
  latency graphs and alerts) and `prometheus` (a `/metrics` endpoint for this host and, on a
  fleet master, every node, with a Grafana dashboard).
- **Fleet plugin push.** A fleet master can offer a plugin to its children;
  each child verifies the signatures and records consent before installing.
  Pending offers survive a master restart.
- **Plugin SDK.** `pkg/pluginsdk` and the [author docs](docs/plugins/README.md)
  for writing plugins; `trinetra plugin dev` runs a local build after asking
  you to allow each permission.
- **Maintainer co-sign.** `trinetra-release cosign` now co-signs registry
  plugin drafts as well as releases (`<id>-vX.Y.Z`), and with `--key` alone
  shows a menu of every draft awaiting a signature.

## [0.7.0-beta.1] - 2026-12-08

Beta of staged fleet rollouts. Install it on a beta-channel host
(`sudo trinetra config set update.channel beta`) to try it before 0.7.0.

### Added

- **Staged fleet rollouts.** A fleet master now rolls signed releases out to
  its children in stages: optionally itself first, then a canary group, then
  batches, with a soak time between stages and an automatic pause on failure.
  Children download through the master and still verify both signatures and
  apply their own channel and downgrade policy before installing. A failed
  rollout opens one incident (the child's own rollback alert is folded into
  it), and nodes restarting for their update are not paged as down. Resume is
  refused while a canary or the master stage has failed: retry it, or abort.
  Manual or auto mode, maintenance windows, pins and holds. Managed with
  `trinetra fleet rollout` and the master's new **Fleet updates** page;
  children can also take `update.source=fleet`. See the
  [handbook](docs/handbook/13-fleet.md). (#143)
- **Telegram dashboards.** `/stats`, `/docker` and alert messages are
  restyled as compact dashboard cards, with `/mute` and `/unmute`. (#104)
- **Container drawer.** Per-container CPU and memory history, a pause
  monitoring control (#115), and live follow mode for container logs (#111).
- **One-line install.** `curl -fsSL https://www.infodivelabs.com/products/trinetra/install.sh | sudo sh`
  downloads the release for the host and runs `trinetra install --require-signed`.
- **Reproducible rebuild check.** `trinetra-release cosign --rebuild` rebuilds
  the release from its tag and refuses to co-sign unless every hash matches.
  Release binaries are now statically linked and reproducible; the 0.6.0
  amd64 binaries were linked against glibc and did not run on musl distros.
  (#137)

### Fixed

- **Alert text** is no longer escaped twice, so history and non-Telegram
  channels stop showing `&#34;` and similar entities (#185).
- **Fleet:** a child-routed alert is logged once on the master instead of a
  new "fired" history event every few seconds (#184); the incident timeline
  never shows the same fire twice (#192); no duplicate down page after a short
  partition followed by a master restart (#144); local-fallback alerts say the
  master did not confirm delivery instead of "master unreachable" (#191); the
  outbox no longer reappears after `fleet leave --purge` (#197).
- **Web:** `trinetra-web` stops with the daemon instead of holding the port
  after a restart (#190); browsers without an authenticator no longer see a
  passkey-creation error on the login page (#193).

## [0.6.0] - 2026-10-13

The stable cut of the `0.6.0-beta.1`…`beta.3` line. Everything below is the
beta content promoted unchanged; see the beta entries for full detail.
Highlights:

- **Public status page.** Publish the containers, services and servers your
  customers depend on as named services, with a plain-language banner, 90-day
  uptime bars, incidents with team-posted updates, and Atom and JSON feeds.
  Add services straight from Monitoring. Internal names never appear publicly.
  (#157)
- **Guided first run, Telegram optional.** `sudo trinetra cli` on a new server
  walks through the web UI, the first admin's enroll link and where alerts go.
  Every step can be skipped, and Telegram is one alert channel among the
  others, not a requirement.
- **Users from the terminal.** `trinetra users list`, `invite`, `set-role` and
  `remove`, also while the daemon is stopped. A new `responder` role sits
  between viewer and admin.
- **Reworked web UI.** Grouped sidebar, tabbed Settings, Notifications and
  Updates, every page usable on a phone, and channel secrets no longer shown
  (#139).
- **Passkeys that show up everywhere.** Discoverable credentials, sign-in by
  name for older keys, and no more false clone rejections (#170).
- **Sturdier self-update.** Works on `noexec` and SELinux hosts (#141), keeps
  retrying a failed restore (#136), fails closed on an unreadable version floor
  (#138), reports every outcome (#142), no longer offers the installed release
  (#167), and the watchdog fires after reinstall (#140).
- **Reliability.** `trinetra cli` right after install waits for the daemon
  (#162); the web UI recovers after sitting idle and keeps its real config
  across a daemon restart; user, invite and session stores are locked across
  processes; downtime history is paged server-side (#117).

### Upgrading from 0.5.0

- The first admin sign-up now needs an invite link
  (`sudo trinetra users invite --role admin`) unless the web UI is local-only.
  Existing accounts are unaffected.
- "View public page" now opens `/status`; old `/public` links redirect there.

## [0.6.0-beta.3] - 2026-10-09

Third beta of 0.6.0: a guided first run that doesn't need Telegram, user
management from the terminal, and fixes for the web UI after idling or a
daemon restart.

### Added

- **Guided first run.** `sudo trinetra cli` on a new server walks through the
  web UI, the first admin's enroll link and where alerts go. Every step can be
  skipped, and Telegram is now just one of the alert channels, not a
  requirement.
- **`trinetra users`.** `list`, `invite`, `set-role` and `remove` from the
  terminal. They also work while the daemon is stopped, and `invite` prints the
  enroll URL.
- **No-channel reminders.** When no alert channel is enabled, the dashboard,
  `trinetra status` and `trinetra cli` say so and point to where to add one.
- The Notifications and Updates pages are split into tabs.

### Changed

- **First admin sign-up.** It needs an invite link
  (`sudo trinetra users invite --role admin`) unless the web UI is local-only:
  listening on loopback, with a loopback origin if one is set.
- `trinetra install` ends with next steps instead of a Telegram prompt, and
  `trinetra schedule off` turns the scheduled reports off.
- Enrolling a Telegram chat adds the telegram alert channel right away.
- "View public page" opens the public status page at `/status`, signed in or
  not; old `/public` links redirect there.
- The README is rebuilt around short clips of each feature.

### Fixed

- The web UI no longer shows an empty dashboard after sitting idle: the
  control socket connection is re-dialed once the daemon drops it for idling.
- After a daemon restart, the web UI keeps the real config instead of falling
  back to defaults. It re-reads the control token on reconnect.
- The user, invite and session stores are locked across processes, so the
  terminal and the web UI can't overwrite each other's changes.

## [0.6.0-beta.2] - 2026-10-09

Second beta of 0.6.0: easier status page setup, a reworked web UI, passkey
sign-in that works on every device, and self-update fixes.

### Added

- **Status page services from Monitoring.** Admins tick containers or systemd
  services on Monitoring (this server or any fleet node) and add them to a new
  status page service, in a new or existing group, or to an existing one. The
  Services form picks targets from a per-server checklist and suggests existing
  groups.
- **Sign in by name.** The login page has an optional name field, so passkeys
  that browsers can't list (older security keys, passkeys registered before
  this release) still sign in. Where the browser supports it, the field offers
  saved passkeys as autofill.
- The anonymous pages (public status, history, login, enroll) end with a small
  "powered by trinetra · GitHub · studio" footer and carry a JSON-LD
  `SoftwareApplication` description for crawlers.

### Changed

- **Web UI.** The sidebar is grouped into Fleet, Monitor, Status page and
  Settings, with one SVG icon set. Every page fits phones and tablets without
  sideways scrolling, with 44 px touch targets. Column headers and controls
  have tooltips.
- **Settings.** Server settings are split into tabs (General, Alerts, What to
  monitor, Reports, Data & performance) with one Save button and plain-language
  labels. Users has People, Invite someone and role tabs, with a Copy button
  for invite links.
- **Public status page.** The banner says what is happening in words, services
  come first with their state and 90-day uptime, a colour key explains the
  bars, and incidents show their latest update first.

### Fixed

- **Passkeys** are now created as discoverable credentials where the device
  supports it, so they show up at sign-in on Android and elsewhere. Synced
  passkeys that stop counting sign-ins are no longer rejected as clones, and
  the login page explains plain-`http://` or IP-address access, where browsers
  block passkeys (#170).
- **`trinetra cli` right after `install`** no longer fails on a missing control
  socket: `install` waits for the daemon, and `cli` and `web` retry while it
  starts (#162).
- **Self-update** works on hosts where `/var/lib` is `noexec` or blocked by
  SELinux (#141), and every update and rollback outcome is notified, not just
  the last (#142).
- **Updates** no longer offer a release that is already installed, in the web
  UI, Telegram `/version` or the "update available" alert (#167).

## [0.6.0-beta.1] - 2026-10-08

Beta of the public status page. Install it on a beta-channel host
(`sudo trinetra config set update.channel beta`) to try it before 0.6.0.

### Added

- **Public status page and incidents.** Admins define public services mapped to
  a host, fleet nodes, tags, containers, systemd units or mounts. Their status
  (operational, degraded, outage, maintenance) is evaluated on the slow sampler
  tick with a per-service hold-down, shown on `/` with a banner and 90 day bars,
  and published at `/status/history`, `/status/feed.atom` and `/status/api.json`.
  Outages and degraded service open incidents automatically and responders post updates, echoed to
  `status.echo_channels`. Internal names never appear publicly. Managed with
  `trinetra status-page` and the new `status.*` keys; see the
  [handbook](docs/handbook/08-web-ui.md#public-status-page).
- **`responder` web role** (viewer < responder < admin): can ack alerts and fleet
  incidents and run status-page incidents, without admin rights.

### Fixed

- **Self-update rollback** keeps the pending update when restoring the previous
  build fails, so the watchdog retries the restore (without re-running the
  health gate), and the web UI shows the failed restore (#136).
- **Update floor**: an unreadable persisted floor version now fails closed
  instead of being treated as "no floor" (#138).
- **Update watchdog** timer fires shortly after it is (re)installed (#140).
- **Channel secrets** are no longer shown on `/channels`: leaving a secret blank
  keeps it, and a separate clear control removes it (#139).
- **Downtime history** pages `/api/downtime` with `limit`/`offset`, and the
  downtime bar is drawn from a server-side timeline, so paging can't hide
  incidents (#117).
- **Release notes** now come from this changelog instead of a placeholder.

### Changed

- Release and channel workflows use `actions/checkout` v7, `actions/setup-go` v7
  and `actions/attest-build-provenance` v4 (Node 24 runtime).

## [0.5.0] - 2026-09-30

The first release since the serverwatch rename, and the biggest yet: fleet
mode (master/child, phases 1-3 -- replication and local fallback, a full
alerting/incidents/routing engine, and a fleet web UI), signed releases with
a maintainer-verified, self-rolling-back update path, and a round of web UI
polish, all documented in a new [security chapter](docs/handbook/14-security.md).
Releases are Linux-only from this version on; v0.4.1 was the last to also
ship macOS (darwin) binaries. The license also changes, see below.

### Added

- **Fleet mode (master/child), phase 1.** A master enrolls children with a
  one-line join code that pins its CA (no trust-on-first-use); children then
  talk to it over mutual TLS with 90-day client certificates that renew
  themselves, and can be revoked. Each child spools a copy of its samples, down
  events and alert log into a durable, capped outbox and ships it to the
  master, which keeps a per-node replica. A master outage loses nothing: the
  backlog drains in order when it returns, and if the outbox cap was hit the
  dropped range is rebuilt from the child's local store before newer data is
  sent. The master raises node-down alerts (folded into one fleet-connectivity
  alert when most of the fleet drops at once); a child warns locally when its
  link has been down for ten minutes.
- **`trinetra fleet` commands:** `init`, `join`, `leave`, `disable`,
  `status`, `nodes`, `node revoke|rename|tag`, and `token create|list|delete`.
  See the [command reference](docs/handbook/11-command-reference.md#trinetra-fleet).
- **Config keys** `fleet.listen` (default `:9443`), `fleet.outbox_max_mb`
  (default `512`) and `fleet.node_down_after` (default `2m`). The role and
  identity keys are managed by `trinetra fleet` and refused by `config set`.
- **Control socket:** requests take an optional `node` to read a remote node's
  replica through the same methods, plus new `Fleet.*` methods for fleet
  management. Both are backward compatible: requests without `node` behave as
  before.
- **Fleet mode, phases 2 and 3: fleet alerting and the fleet web UI.** The
  master now decides delivery for the whole fleet instead of just relaying
  node-down alerts. A child holding a valid lease routes its firing alerts to
  the master instead of delivering them itself, and falls back to local
  delivery (prefixed "via local fallback") if no receipt arrives within
  `fleet.fallback_after` or the lease expires -- at-least-once, deduplicated
  by `(node, alert key, fired_at)`, never doubled up. On the master, every
  alert runs through a full pipeline -- silence, dependency fold, grouping,
  routing, escalation, delivery, receipt -- all recorded and explainable with
  `fleet explain`. New: ordered routes with matchers and `continue` fan-out
  to several escalation policies at once; multi-step escalation policies with
  `repeat_every`; silences and recurring maintenance windows (matched by tag,
  node name-glob-or-id, rule, and severity, and pushed to children so local
  fallback honours them too); incident grouping and dependency folding;
  fixed-grammar aggregate rules (`count`, `avg`/`max`/`min`, `online`,
  `absent`) evaluated fleet-wide on the master; and managed config, a closed
  10-key allowlist a master can push to children by tag, read-only locally
  and re-imposed on every apply. The master's Telegram messages gain Ack and
  Silence-1h inline buttons on incident fire notifications. New `trinetra
  fleet` subcommands: `incidents`, `incident`, `ack`, `explain`, `silence
  add|list|expire`, `maintenance add|list|delete`, `route test`, `alerting
  show|apply`, `rules`, `managed list|set|delete|status`, and `node depends`.
  New config keys `fleet.fallback_after` (default `2m`) and
  `fleet.link_down_warn_after` (default `10m`), both child-only and
  live-applied. See [Fleet
  alerting](docs/handbook/06-alerting-and-channels.md#fleet-alerting).
- **The fleet web UI.** Every existing page is now also reachable per node
  under `/n/{id}/...`, with a replica banner and a stale-data indicator for
  remote pages, a top-bar node switcher, and a Ctrl/Cmd-K fuzzy palette
  (recent nodes, and a "web1 history"-style page-type jump). `/fleet` gains a
  health strip, a heatmap, top-N panels, a sortable/filterable live node
  table, and a compare view (up to 10 nodes, or an aggregate, one metric
  overlaid). New admin pages: `/fleet/admin` (tokens, node rename/tags/
  dependencies/revoke/remove, link health), `/fleet/incidents` (list and
  timeline, with ack/silence), `/fleet/alerting` (routes/policies/rules
  editor plus a route tester), `/fleet/silences` (silences and maintenance
  windows, times shown in the master's own local zone), `/fleet/managed`
  (managed-config fragments and per-node drift), and `/fleet/audit` (every
  fleet mutation, who and when). Remote-node actions (ack/unack, container
  logs) work whenever that node is currently connected, and are disabled
  with a reason when it isn't. See [The web
  UI](docs/handbook/08-web-ui.md#fleet).
- **Signed self-update.** `trinetra update status|check|apply|rollback`
  fetches, independently verifies (CI signature + maintainer co-signature
  over a manifest of exact file hashes), stages, smoke-tests and swaps in a
  new release, then launches a guarded restart that confirms the new build
  is healthy within 90s or automatically rolls back and marks the version
  bad. `trinetra install --require-signed` runs the same signature check for
  the initial install. New config keys `update.channel` (default `stable`),
  `update.source` (default `github`), `update.github_token`, and
  `update.check_interval` (default `24h`); the daemon checks on that cadence
  and alerts when an update becomes available, commits, or rolls back.
  Releases are Linux-only: from this release on, macOS (darwin) binaries
  are dropped (v0.4.1, as serverwatch, was the last release to ship them).
  Maintainer tooling (`cmd/trinetra-release`) and the key ceremony/release
  process are documented in [Operations: Release keys and releasing](docs/handbook/10-operations.md#release-keys-and-releasing-maintainers-only).
  See [Operations: Updating](docs/handbook/10-operations.md#updating).

### Changed

- **Renamed to Trinetra.** serverwatch is now **Trinetra** ("Sees what you
  can't."): module `github.com/InfoDiveLabs/trinetra`, binaries `trinetra`,
  `trinetra-ctl`, `trinetra-web`, paths `/etc/trinetra`, `/var/lib/trinetra`,
  `/run/trinetra`, and the `trinetra.service` unit. The web UI, TUI, and
  notifications carry the new Trinetra visual identity. The GitHub repo moves
  to `InfoDiveLabs/trinetra` (the old `Suraj-Tiwari/server-monitor` URLs
  redirect).
  - **Upgrade:** download `trinetra` and the plugins you use
    (`trinetra-ctl`, `trinetra-web`) into one directory, then run the one
    command you already know, `sudo trinetra install`. On a host with an existing serverwatch install it detects it
    and migrates in place before the normal install runs: it stops and
    disables `serverwatch.service`, moves `/etc/serverwatch` →
    `/etc/trinetra` and `/var/lib/serverwatch` → `/var/lib/trinetra` (an
    atomic rename, or a byte-verified copy when the two are on different
    filesystems, so nothing is deleted before its replacement is proven in
    place), rewrites any config paths that pointed inside the old
    directories, then removes the old unit and plugin binaries (a drop-in
    override dir for the old unit, if any, is left in place with a note) and
    replaces `/usr/local/bin/serverwatch` with a compat symlink to
    `trinetra`; `/usr/bin/serverwatch` is deliberately left pointing at it
    rather than redirected or removed, so `sudo serverwatch ...` still
    resolves via `secure_path` on distros that omit `/usr/local/bin`. Both
    compat names are kept for one release, with a deprecation notice on use.
    It refuses rather
    than merges if both a serverwatch install and existing trinetra data are
    present, or a legacy directory is unexpectedly empty (likely an
    unmounted volume); `--state-already-at-new-path` adopts a state volume
    you moved yourself, `--force` proceeds past a `serverwatch.service`
    systemd could not confirm was stopped or a `serverwatch daemon` still
    running outside it (found through its pid file). An old plugin with no
    `trinetra-ctl`/`trinetra-web` counterpart next to `trinetra` is named in
    a `WARNING:` line of the summary. Until install has run, `trinetra
    daemon` and the config- and state-writing CLI commands refuse on a host
    that has only a serverwatch install, instead of starting empty. A
    `/var/lib/trinetra/migrated-from-serverwatch` marker records the
    migration; the whole thing is idempotent and resumable, and every stop
    point explains how to finish or roll back by hand. See [Upgrading from a
    serverwatch install](docs/handbook/03-installation.md#upgrading-from-a-serverwatch-install).
  - **Kept on purpose:** the web cookie names `sw_session`/`sw_enroll`/`sw_login`
    (renaming them would log every user out); the WebAuthn RP ID/origin
    handling (config-driven, bound into existing passkeys); config JSON keys;
    `plugins.json` key names; the `control.sock`/`token` file names inside the
    runtime dir; the `/usr/local/bin/serverwatch` → `trinetra` compat symlink
    and the `/usr/bin/serverwatch` link that keeps pointing at it (both
    removed in the next release); the
    `SERVERWATCH_CONTROL_SOCKET`/`TOKEN` environment fallback (also removed in
    the next release); and the literal `"serverwatch-control"` control-socket
    handshake magic string. Fleet certificates already issued under a
    serverwatch install keep their old subject names: the CA's Organization
    `"serverwatch fleet"` and the master certificate's CN `"serverwatch fleet
    master"` (cosmetic, nothing verifies them, left as is). Newly issued ones
    use `"trinetra fleet"` and `"trinetra fleet master"`.

### License

- **License change:** from this release on, Trinetra is licensed under the
  Functional Source License 1.1, ALv2 Future License (FSL-1.1-ALv2),
  © 2026 InfoDive Labs Pvt Ltd: free to use, self-host and modify for any purpose
  except a competing commercial product or service, and each release becomes
  Apache-2.0 two years after it is published. Releases up to v0.4.1 (published as
  serverwatch) stay MIT.

### Unchanged

- Solo installs (no `fleet.role`, the default) run no fleet code, open no
  listener and create no fleet directories.

## [0.4.1] - 2026-08-20

The stable cut of the `0.4.1-beta.1`…`beta.3` line, tested on the live host
since 2026-08-02. Everything below is the beta content promoted unchanged;
see the beta entries for full detail. Highlights:

- **Server identity (#99).** Configurable `server.name` shown across web, ctl,
  and alert titles; host inventory (CPU/RAM/disks/OS/uptime) on a new web Host
  page, `serverwatch-ctl host`, and `core.API.HostInfo`; local + opt-in public
  IP; CPU/mem alerts name the top process and container. (#100, #101, #102, #103)
- **Security hardening.** Fail-closed control socket (#96) and web user store
  (#105), bounded Telegram enrollment PIN brute force (#93), DOM XSS sink
  removed (#94), rate-limited ceremony begins (#95), opt-in outbound SSRF guard
  (#97), documented plugin-copy trust assumption (#98).
- **Reliability.** Web dashboard no longer freezes on a desynced socket client
  (#105); daemon restarts are no longer recorded as host downtime (#116);
  collection is fail-visible with per-collector health and alerts (#110); Swarm
  services keyed by service, not task (#118); storage maintenance no longer
  stalls history reads (#113).
- **Operability.** Build-time version stamps with mismatch detection in the
  panel and `serverwatch-ctl version` (#107); series-cardinality guardrail in
  `doctor` (#112); setup UX fixes (#106); container logs in the drawer;
  paginated downtime list.

## [0.4.1-beta.3] - 2026-08-08

Five tracker issues, all with core / web / ctl parity: versions in the panel,
setup UX fixes, and three reliability fixes for how the daemon collects and
keys data.

### Added

- **Versions in the panel (#107).** Each binary is now stamped with a build-time
  version (git-derived, with a `dev` fallback for plain `go build`). The web
  sidebar shows the core daemon's version (over the control socket) and the web
  plugin's own version, with a "version mismatch" marker when they differ after
  a partial upgrade. `serverwatch-ctl version` prints both from the terminal.
- **Monitoring-failure alerts (#110).** A slow-tier collector (docker, disk,
  services, smart) that fails or times out for three consecutive cycles now
  raises a `collector:<name>` alert and recovers on the next success.

### Fixed

- **Collection is fail-visible, not silent (#110).** A failed or timed-out
  collection command no longer publishes missing data or flips a healthy target
  to gone: the daemon carries the last-known values forward (marked stale) and
  records the failure. Per-collector health (consecutive failures, last success,
  last error) is in `status.json`, shown as a warning banner on the web
  dashboard, and printed by `serverwatch-ctl status`.
- **Docker Swarm services are keyed by service, not task (#118).** On a Swarm
  node, containers are keyed by their stable service name instead of the
  ephemeral `<service>.<slot>.<taskid>` task name (tasks summed). A rolling
  deploy no longer creates new per-task series or fires false down/recover
  churn, and per-service history stays continuous across redeploys. Plain-docker
  hosts are unchanged.
- **Series-cardinality guardrail (#112).** `serverwatch doctor` now warns when
  the time-series count is abnormally high (a healthy host is in the low
  hundreds), catching an accumulation before it degrades the daemon. Stale
  series already age out past retention.
- **Setup UX (#106).** The proxy-mode web wizard now offers an optional domain
  step (deriving rp_id/origin, or leaving them to forwarded headers and
  documenting that on the confirm screen), so an operator whose reverse proxy
  does not forward `X-Forwarded-*` headers can set them without dropping to
  `config set`. `serverwatch install` no longer nudges you to set a Telegram
  token when one is already configured.

## [0.4.1-beta.2] - 2026-08-08

This preview folds together everything since `0.4.1-beta.1`: a security-hardening
pass, the server-identity epic (#99), and the round of fixes from testing beta.1
on the live host. Every capability lands in core, web, and `serverwatch-ctl`
together.

### Fixed (from beta testing)

- **Multi-socket CPUs now report their socket count.** `parseCPUInfo` summed
  cores across sockets but never counted the sockets, so a dual-socket box read
  as one CPU. The host view now shows `2× <model> (2 sockets / 32 cores / 64
  threads)`.
- **The disk inventory shows only real disks.** Docker `overlay` layers,
  `tmpfs`, snap `squashfs`/loop mounts, and the other pseudo filesystems are
  filtered out; local block devices, LVM volumes, and network mounts
  (NFS/CIFS) are kept.
- **Container logs are viewable.** The dashboard drawer's "View logs" action is
  wired to a new `core.API.ContainerLogs` (a validated `docker logs --tail`
  snapshot over the control socket), also exposed as `serverwatch-ctl logs
  <container> [--tail N]`. The container name is validated against the live
  container list before shelling out.
- **Per-metric history is drawn in the drawer.** Rows backed by a stored series
  (disk mounts) now render a real 6h sparkline from `/api/series` instead of the
  "not available yet" placeholder; rows with no stored series omit the chart
  rather than faking one.
- **Host info on the dashboard.** A compact host strip (name, OS, CPU, RAM,
  uptime, local IP) sits at the top of the dashboard on desktop, linking through
  to the full Host page.
- **Identity setup in the web UI.** The admin `/config` page now has an Identity
  panel to set `server.name` and toggle the `collect.public_ip` opt-in.
- **The downtime list on the history page is paginated.** It shows the most
  recent 8 incidents with a "Show all" expander instead of an unbounded wall of
  rows.

### Server identity (#99)

- **Configurable `server.name`.** A new `server.name` config key names the
  server; it resolves through the configured name, then the OS hostname, then
  `serverwatch`. The web UI brand shows it in place of the old hardcoded
  `MONITOR.HOME.LAN`, `serverwatch-ctl` shows it in the Home header and config
  editor, and every alert title is prefixed `[name]` so a multi-server inbox is
  legible. (#101)
- **Host inventory.** A stdlib-only collector reports CPU model / cores /
  threads, total RAM, kernel, OS release, uptime, and per-disk model / type /
  size / filesystem. It is served over a dedicated `core.API.HostInfo()` method
  (control socket included), rendered on a new web **Host** page (viewer-gated),
  and available as `serverwatch-ctl host` (with `--json`). (#100)
- **Host IP addresses.** The inventory reports the local IP always and the
  public IP only when the opt-in `collect.public_ip` key is set (default false,
  since resolving it makes an outbound request). Both are shown on the web Host
  page and the ctl subcommand. (#102)
- **CPU and memory alerts name the culprit.** A `cpu`/`mem` breach message now
  carries a ` (top: <proc> N%, container <name> N%)` suffix built from the
  process and container data already on the snapshot, so an alert reads
  `cpu = 96.0 >= threshold 95.0 (top: ffmpeg 82%, container web 30%)` instead of
  a bare number. It degrades to no suffix when that data is absent. (#103)

### Security hardening & correctness

Working through the Fable 5 security review (fail-closed auth paths, an XSS
sink, brute-force and lock amplification bounds, opt-in SSRF blocking), fixing
downtime accounting so a daemon restart is no longer mistaken for a host outage,
and stopping a maintenance pass from stalling web history reads.

#### Added

- **Opt-in outbound SSRF guard for channel and healthchecks URLs.** The new
  `notify.block_private_targets` config key (default false) makes the daemon
  refuse to dial loopback, link-local (including the `169.254.169.254` cloud
  metadata endpoint), and private (RFC1918 / ULA) targets when set. The check
  runs against the resolved IP, so a hostname that points inward is blocked too.
  (#97)
- **Tunable Telegram enrollment brute-force bound.** `telegram.enroll_max_attempts`
  (default 5) and `telegram.enroll_cooldown` (default 60s) control when the
  enrollment PIN cools down and rotates. (#93)
- **`serverwatch downtime purge`** clears bogus downtime events, e.g. the short
  fabricated `power_down` events an old crash loop wrote. (#116)

#### Fixed

- **A daemon restart is no longer recorded as a host `power_down`.** The
  reconstruction now reads the host boot time from `/proc/stat` and records
  downtime only when the host actually rebooted during the gap; a monitor
  restart (crash loop, deploy, `systemctl restart`) records nothing, so a
  restart storm can no longer fabricate hours of downtime and tank the uptime
  percentage. Overlapping and adjacent outages are coalesced into one incident
  and their union, not a double-counted sum. (#116)
- **A storage maintenance pass no longer stalls web history reads.** `Prune` and
  `Downsample` take the store lock per file instead of holding it for the whole
  multi-second pass, so `Query` reads interleave between files. (#113)
- **Removed dead mockup UI from the container drawer:** the non-functional
  `Restart` action and the placeholder sparkline "charts" that never loaded real
  data are gone, replaced by honest not-yet-available states. (#114)

#### Security

- **The control socket fails closed** when its per-launch auth token cannot be
  generated or written: it now runs without the socket rather than serving it
  with no authentication. (#96)
- **The web UI fails closed on an unreadable user store.** An unreadable
  `users.json` was treated as an empty first-run store, which could open a
  tokenless-admin bootstrap window; enrollment now refuses when the store cannot
  be read. (#105)
- **The Telegram enrollment PIN is bounded against brute force:** after a run of
  wrong `/start` guesses it cools down and rotates to a fresh value, so the
  six-digit space cannot be walked. (#93)
- **The detail drawer is built with `textContent`, not `innerHTML` string
  concatenation,** removing a CSP-mitigated DOM XSS sink where `data-*` values
  were concatenated into live markup. (#94)
- **Unauthenticated ceremony begins are rate-limited** (`/enroll/begin` and
  `/login/begin`, 15 per 10s per client) so an anonymous caller cannot hammer
  the shared ceremony-store lock. (#95)
- **Documented the install-time plugin-copy trust assumption:** only run
  `serverwatch install` from a directory you control, since it adopts the plugin
  binaries beside it. (#98)

## [0.4.1-beta.1] - 2026-08-02

A reliability release for the core-plus-plugin line: the web plugin is made
truly channel-only, and a socket-client defect that could freeze the dashboard
is fixed.

### Fixed

- **The web dashboard no longer freezes into an all-zero board until a core
  restart.** The control-socket client held one long-lived connection with no
  reconnect: on a read timeout or a response-id mismatch it returned the error
  but kept the connection, which is then permanently frame-misaligned (a late
  response is read by the next call and mismatches its id, desyncing every call
  after). Because `serverwatch-web` holds one client for its whole lifetime, a
  single slow daemon response wedged every `Snapshot` and the dashboard
  rendered the zero-value view (0 cores, 0%, Offline) while alerts and Telegram
  kept working. The client now poisons the connection on any transport failure
  and transparently re-dials on the next call, with a bounded reconnect
  handshake. (#105)

### Changed

- **The web plugin no longer reads or writes daemon-owned state on disk.**
  Active alerts, alert history, and alert acks now go through the control
  socket (`core.API.ActiveAlerts` / `AlertHistory` / `AckAlert`) instead of
  decoding `alerts.json` / `alertlog.jsonl` directly, and the ack handler no
  longer writes `alerts.json` itself (it had been a second writer racing the
  daemon). This also removes the disk shortcut that masked the socket-desync
  bug above, so the dashboard now fails coherently rather than half-failing
  into all-zeros. The web keeps ownership of its own auth material (users,
  sessions, enrollment tokens); the core has nothing to do with auth.
- `core.AlertRecord` gains a `DeliveredTo` field so the alerts page's Delivered
  column keeps its per-channel names when read over the socket.

### Internal

- The docker validate harness builds under Go 1.24 (matching `go.mod`) rather
  than the stale 1.22 base image.

## [0.4.0] - 2026-08-02

The core-plus-plugin release. serverwatch is reshaped from a single monolithic
daemon into a lean, stdlib-only `serverwatch` core with plugin binaries layered
around it over a local control socket. The core stays small while the web UI
and management tooling move out of process.

### Added

- **Control socket and `core.API`.** The core exposes one internal `core.API`
  contract over a unix socket in the runtime directory, newline-delimited JSON,
  one request or response per line. Each daemon launch mints a fresh token that
  a client must present in a handshake before the socket answers, keeping the
  channel local and gated to processes that can read the token.
- **`serverwatch-web` out of process.** The passkey web UI now runs as its own
  binary with no build tag, talking to the core over the socket. The core
  verifies, spawns, restarts (capped backoff), and stops it as a child process
  when `web.enabled` is set. The default `serverwatch` binary is stdlib-only,
  enforced by a dependency-graph test.
- **`serverwatch-ctl`, the primary management client.** A separate interactive
  binary that dials the socket, with a styled live-status home dashboard
  (colour-coded CPU/MEM/SWAP meters, a live CPU sparkline, an alerts panel, a
  disks panel, a 24h availability strip, and a network/inventory line), guided
  screens for schedule, quiet hours, healthchecks, monitor thresholds, and
  channels, an all-settings screen over every remaining config key, a guided
  web-setup wizard functional in every serving mode, first-run Telegram
  onboarding, a `?` help overlay, and breadcrumbs.
- **Scriptable `serverwatch-ctl` subcommands.** `status`, `doctor`, and
  `alerts` gain `--json` output; `config get <key>` / `config set <key>
  <value>` reach every flat config key through the same validated setter the
  TUI uses (applied live); `channels test <name>` sends a live test
  notification.
- **Live event streaming over the control socket.** `core.API.Subscribe` runs
  end to end: an in-process event bus that the sampler loop and every dispatched
  alert publish onto, a dedicated socket connection streaming those events, and
  `serverwatch-web` subscribing to push live dashboard updates.
- **Front-door install and safe-exec.** `serverwatch install` records each
  plugin's checksum in a root-only manifest; the `serverwatch cli` and
  `serverwatch web` front-doors verify a plugin (owner, permissions, checksum)
  against that manifest before exec'ing it.
- **Mobile web UI.** The dashboard is fully responsive: a bottom tab bar with a
  "More" sheet, card-list tables, and layouts gated to narrow viewports.
- **Enrollment PIN over the socket (#90).** `serverwatch telegram set-token`
  prints the `/start <pin>` instruction directly to the terminal after saving
  the token; `serverwatch-ctl`'s onboarding surfaces the same PIN.
- **Optimized production release channel.** `make release-prod` builds stripped,
  trimmed binaries (`-s -w -trimpath`) for the stable line, alongside the
  unstripped `make release` used for beta/dev builds.

### Changed

- The web UI no longer builds with `-tags web` inside the daemon; it is a
  separate supervised process. Guided setup (web UI, Telegram onboarding) is
  owned by `serverwatch-ctl`; the core CLI keeps only thin, scriptable verbs.
- `serverwatch install` now restarts an already-running service on an in-place
  upgrade (enable + restart) instead of `enable --now`, which only started a
  stopped service.
- Documentation is ctl-first throughout, with download-first install
  instructions and dedicated plugin pages.

### Fixed

- `serverwatch-ctl` now treats `SERVERWATCH_CONTROL_TOKEN` as the token value
  (as the front-doors and web supervisor set it), not a file path, fixing an
  "unexpected server hello" handshake failure for `serverwatch cli`/`web`.
- Telegram command authorization is enforced against the enrolled owner chat
  (security hardening).
- Mobile web UI: the header no longer forces horizontal page scroll (dropped
  the fixed-width heartbeat, title flexes/truncates); the active-alerts card no
  longer widens the page on long unbreakable alert keys; the monitoring tab
  strip scrolls within itself instead of overflowing.

### Security

- Per-launch control-socket token with a constant-time compare, `0600` socket
  in a `0700` runtime directory, and checksum-manifest verification before any
  plugin is exec'd. A security review was run over the web UI and control paths,
  with findings triaged and tracked.

## [0.3.2] - 2026-07-27

- Interval validation, a live container sidebar, a reworked public status page
  (allowlist-filtered SSE, anonymous-safe), cache-busting asset versioning, and
  opt-in baseline alerts.

## [0.3.1] - 2026-07-26

- Web UI security hardening (TOCTOU, CSP, account-takeover fixes) and Telegram
  message-size and markdown fixes.

## [0.3.0] - 2026-07-26

- The passkey web UI: WebAuthn auth, RBAC, a live dashboard over SSE, history
  graphs, a web config editor, an alerts page, and a curated public status view,
  built behind `-tags web` so the default binary stayed dependency-free.

## [0.2.0] - 2026-07-26

- Multi-channel alerting (email/SMTP, generic webhook, Slack, Discord, ntfy,
  Gotify alongside Telegram) and tiered sampling with the `tsfile` time-series
  store.

## [0.1.0] - 2026-07-25

- Initial release: the stdlib-only `serverwatch` daemon with core metric
  collection, threshold and anomaly detection, and Telegram alerting.

[Unreleased]: https://github.com/InfoDiveLabs/trinetra/compare/v0.8.0-beta.3...HEAD
[0.8.0-beta.3]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.8.0-beta.3
[0.8.0-beta.2]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.8.0-beta.2
[0.7.0-beta.4]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.7.0-beta.4
[0.7.0-beta.3]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.7.0-beta.3
[0.7.0-beta.2]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.7.0-beta.2
[0.7.0-beta.1]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.7.0-beta.1
[0.6.0]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.6.0
[0.6.0-beta.3]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.6.0-beta.3
[0.6.0-beta.2]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.6.0-beta.2
[0.6.0-beta.1]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.6.0-beta.1
[0.5.0]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.5.0
[0.4.1]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.4.1
[0.4.0]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.4.0
[0.3.2]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.3.2
[0.3.1]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.3.1
[0.3.0]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.3.0
[0.2.0]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.2.0
[0.1.0]: https://github.com/InfoDiveLabs/trinetra/releases/tag/v0.1.0
