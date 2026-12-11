# Plugins

Trinetra can be extended with **plugins**: small programs that add checks, metrics, exporters or pages without changing the core. This chapter is for operators who install and run them. To write one, see the [plugin author handbook](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/README.md) in the registry.

Two things in this handbook are called plugins, and they are different:

| | Companion binaries | Installable plugins |
|---|---|---|
| Examples | `trinetra-ctl`, `trinetra-web` | `uptime`, `prometheus` |
| Ship with | Every Trinetra release | A separate signed registry |
| Installed by | `trinetra install`, next to the daemon | `trinetra plugin install`, or the Integrations page |
| Run as | Root-launched, hash-pinned binaries | Sandboxed per-plugin services |
| Covered in | [Plugins (companion binaries)](plugins/README.md) | This chapter |

## What a plugin is, and why it is safe to run

A plugin is its own program. The daemon starts it, and the plugin talks back over a local socket. The core never loads plugin code into itself, so the daemon stays standard-library only and a host with no plugins behaves exactly as before.

- **Signed.** A registry plugin's manifest (`plugin.json`, which pins the hash of every binary) carries two signatures, one from CI and one from a maintainer, checked against the release keys compiled into your Trinetra build. See [Verified and unverified](#verified-and-unverified).
- **Isolated.** Each plugin runs in the strongest isolation the host offers, probed at every start: a systemd service under its own dynamic user, or Trinetra's own namespace jail with a per-plugin user. Either way: no new privileges, a read-only system, no home directory, a private state directory as the only writable place, and no network unless it was granted. A host that can do neither does not run plugins unless you opt in (see [Isolation](#isolation)). The details are in the [permissions reference](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/permissions.md#sandbox).
- **Permissions you approve.** A plugin can only do what its manifest asks for and you consented to (for example `net.outbound`, `metrics.publish`). Each plugin gets its own token, and that token only opens the calls its granted permissions allow. Permissions with a scope, such as the log files a plugin may read or the memory it may use, show that scope on the consent screen and are enforced as shown.
- **JSON only.** A plugin never sends HTML or JavaScript. It describes its UI as data (tables, charts, forms), and `trinetra-web` renders that with its own code. The browser never talks to a plugin, and the web UI's content security policy is unchanged.
- **Bounded.** Every call from the core to a plugin has a deadline and a size cap. A hung or broken plugin shows an error card in its own panel and nothing else.
- **Nothing runs until you say so.** Installing a plugin does not start it. Enabling it shows the permissions and records your consent.

## Isolation

The daemon picks the strongest of four tiers when it starts and says which one in `trinetra plugin list` (ISOLATION), `trinetra plugin status <id>`, the plugin's Integrations page and `trinetra doctor`.

| Tier | When | Isolation |
|---|---|---|
| `systemd` | Root daemon, systemd works | A hardened service per plugin, with its own dynamic user |
| `namespaces-root` | Root daemon, no usable systemd (containers, Alpine) | Trinetra's own jail: separate mount, PID, IPC and UTS namespaces, a minimal filesystem, a system call filter and a per-plugin user |
| `namespaces-user` | Non-root daemon, the kernel allows user namespaces | The same jail entered through a user namespace |
| `none` | Nothing above works | Plugins are installed but **not started**: "not started: this host cannot isolate plugins" |

The tier is checked by a real trial launch, not assumed, and it never drops silently: if a start finds a weaker tier than the last one, the daemon logs it, raises an info alert `plugins.isolation.weakened` and records it in the audit log. A tier whose cgroup limits are unavailable is labelled `(no cgroup limits)`; plugin limits then fall back to rlimits.

**Bind gaps in the tier line.** A plugin without `net.listen` cannot bind or select a fixed port; it can still receive on a kernel-chosen ephemeral port when the daemon's bind filter is in force (tiers `systemd` and `namespaces-root`); the tier line then says nothing extra. Otherwise it says so: `(no bind restriction)` means nothing stops such a plugin from listening on ports, and `(no UDP bind restriction)` means only TCP binds are denied (Landlock) and the plugin may receive UDP traffic on a port it chooses. The consent screen for `net.outbound` repeats this. `trinetra doctor` adds `bind filter unavailable: <error>` when the dry run failed, and for the non-root tier "no UDP bind restriction: the bind filter needs a root daemon; run trinetra as root or under systemd".

**Non-root daemon on Ubuntu 23.10 or later.** AppArmor blocks unprivileged user namespaces for binaries without a profile. `sudo trinetra install` installs one; if you run Trinetra without installing it, run `sudo trinetra apparmor-install` once (add `--force` to replace a profile attached to another path).

**Opting in to run unisolated.** On a host that falls to `none`, `doctor` lists why. Fix it, or accept the risk:

```bash
sudo trinetra config set plugins.allow_unisolated true
```

This is weak mode: a root daemon drops each plugin to the shared `trinetra-plugin` user with rlimits and `no_new_privs`, a non-root daemon runs it as itself with `no_new_privs` (on Linux) and makes itself non-dumpable, and there is no filesystem, network or system call sandbox. An unisolated plugin runs as the daemon's user and is not a security boundary: it can use anything that user can reach, including the Docker socket or Docker sudo rules, the control token, the state directory and the plugin grants (so it can grant itself more). `no_new_privs` and the non-dumpable daemon only block sudo and ptrace. Every start is written to the audit log, and the Integrations page and `doctor` show a standing warning (`plugin unisolated: WARNING ...`). It is off by default.

`trinetra doctor` prints the isolation tier and what it found. On a host where plugins do not start it adds the reasons, for example:

```text
plugin isolation: none
  systemd: unavailable (install systemd)
  namespaces-root: ...
  plugins will not start; set plugins.allow_unisolated=true to run them without isolation
```

It also prints `plugin ping:` (how the daemon sends ping for plugins that hold `net.icmp`) and `plugin log roots:` (the directories `logs.files` may read, and that plugins cannot open them directly).

## Browsing the catalog

The catalog is the registry's signed index, cached on the host and refreshed in the background about once a day.

```bash
trinetra plugin catalog            # what the registry offers
trinetra plugin catalog --refresh  # fetch the index now
```

The output is a table of `ID`, `LATEST`, `INSTALLED`, `PERMISSIONS` and `DESCRIPTION`. An installed plugin with a newer version shows `(update)`, and a revoked one shows `REVOKED: <reason>` in place of its description. A stale or never-fetched catalog is reported on stderr (see [Catalog freshness](#catalog-freshness-and-revocations)).

In the web UI, open **Integrations** (admins only). **Installed** lists what is on the host with its trust badge, state and health; **Catalog** lists everything else the registry offers, with the permissions each version asks for, and a **Refresh** button. The registry itself, with a README per plugin, is at [InfoDiveLabs/trinetra-plugins](https://github.com/InfoDiveLabs/trinetra-plugins).

Catalog entries are always verified plugins. A registry package whose signatures do not verify is refused, not offered as unverified.

## Verified and unverified

| Trust | What it means | Where it comes from |
|---|---|---|
| **verified** | `plugin.json` has both the CI and the maintainer signature, and both verify against your build's release keys. A registry maintainer reviewed the code. | The registry catalog |
| **unverified** | Anything else: a package without valid signatures. Nobody on the Trinetra side reviewed or signed it. | `plugin install <file>` or `<https URL>` |

Verified plugins show their permissions once and ask for a plain confirmation. Unverified plugins first show this warning:

```text
WARNING: <name> <version> is an UNVERIFIED community plugin.
It was not reviewed or signed by the Trinetra registry. It will run on this host
with the permissions you grant below. Only continue if you trust its publisher
(<publisher>).
```

You must type `yes` to acknowledge the risk and then approve each permission one by one. The sandbox still applies, but an unverified plugin can do anything its approved permissions allow (read container logs, make network connections, open a port), so install only code whose publisher you trust.

To forbid unverified plugins on a host entirely:

```bash
sudo trinetra config set plugins.allow_unverified false
```

With that set, installing or enabling an unverified package is refused. Verified registry plugins are unaffected.

## Install, enable, configure

```bash
sudo trinetra plugin install uptime          # latest verified version from the catalog
sudo trinetra plugin install uptime@0.1.0    # a specific version
sudo trinetra plugin install ./uptime.tar.gz # a local file (unverified unless signed)
sudo trinetra plugin install https://example.com/x.tar.gz --sha256 <hex>
```

Install downloads, verifies and stores the plugin and prints its trust level and permissions. It does **not** start it. If the plugin needs another plugin's capability and none is installed, install first shows the plan and asks (see [Plugins that use other plugins](#plugins-that-use-other-plugins)). The next step is consent:

```bash
sudo trinetra plugin enable uptime
```

This lists each permission with its plain-language description, and under it the scope you are granting: the exact log file patterns for `logs.files`, and the requested memory, CPU and tasks next to the defaults for `resources.raise`. It then asks `Grant these permissions? [y/N]`. For scripts, `--accept=perm1,perm2` must list exactly the plugin's permissions; unverified plugins additionally need `--i-understand-the-risk`. The grant is recorded with who gave it, from where (`cli`, `web` or a fleet master) and for which version.

Under the permissions, enable and install also list **Appears in**: the places on the core screens the plugin adds itself to (for example a column on Containers or a section on an alert). You approve them with the permissions. An update that adds a place waits for your approval, like one that adds a permission (see [Updating](#updating)). A plugin installed before 0.8.0-beta.3 keeps the places it already had: an update to a version that adds none asks for nothing and keeps its sections. For a script, a plugin that has sections now needs `--consent <digest>` with `--accept`; run `trinetra plugin enable <id>` once without it and it prints the digest to pass.

In the web UI, **Install** on a catalog entry (or the **Install from URL** box, which takes a catalog id such as `uptime` or `uptime@0.1.0`, or an `https://` URL; local files are CLI only) opens the plugin's page, and **Enable** leads to a consent page with the same list.

Settings are described by the plugin and shown as a form on its Integrations page. From the CLI:

```bash
sudo trinetra plugin set uptime default_interval=30s
sudo trinetra plugin set prometheus bearer_token=-   # '-' reads the secret from stdin
```

Secrets are never echoed back.

```bash
trinetra plugin list                 # ID, VERSION, TRUST, STATE, UPDATE
trinetra plugin status uptime        # state, health, granted permissions, consents, recent logs
sudo trinetra plugin disable uptime  # stop it, keep it installed and configured
sudo trinetra plugin remove uptime   # delete it
```

Plugin states are `installed` (not enabled), `enabled`, `failed` (see [Troubleshooting](#troubleshooting)), `revoked` and `incompatible` (the plugin needs a newer Trinetra than this host runs).

Install, enable, consent, settings changes, disable, remove and update are written to the plugin audit log.

## Permissions that change the host

A plugin can ask to act on the host: restart a container, signal a process, run a maintenance task. Each such permission is high or critical, interactive by default and limited to the targets you pick. Enabling shows the tier, the verbs and the targets, and for an unverified plugin the risk screen asks you to type the plugin id. The full model is in the [permissions reference](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/permissions.md).

```bash
trinetra plugin info <id>
sudo trinetra plugin enable <id> --containers web,db --confirm-id <id>
sudo trinetra plugin scope <id> --containers web
sudo trinetra plugin scope <id> --containers none
```

`plugin info` lists each permission with its tier and, once the plugin is enabled, the verbs and targets you granted (`granted docker.control: verbs restart, stop; targets web-*, db`). `plugin scope` changes the targets of an enabled plugin; `none` clears them. `--confirm-id` is the typed plugin id for an unverified plugin with a high permission.

`trinetra doctor` prints a `plugin control:` line with the unverified cap, whether pushed control is accepted, the deny list and whether the daemon runs as root. A second line names any unverified plugin granted above the cap. For containers it also prints `Trinetra's own container:`, one `plugin docker` line per Docker path plugins use (read, control, prune, compose), `docker compose plugin:`, and a `plugin unisolated:` warning when plugins run unisolated as the daemon's user (see [Container control](#container-control)).

**Shared providers.** A plugin that provides a capability (see [Plugins that use other plugins](#plugins-that-use-other-plugins)) and holds unattended use of a ticketed permission can be made to act by any plugin that uses that capability, with no admin click. Its consent shows one more detail line, `shared: other plugins that use this plugin's capabilities can make it act`. Nothing is refused: grant it only if you trust every plugin you bind to it.

## Container control

Three permissions act on Docker. The plugin never sees the Docker socket: it asks Trinetra, and Trinetra runs one fixed `docker` command after checking the grant, the click ticket and the protected set.

- **`docker.control`** (high): `start`, `stop`, `restart`, `pause`, `unpause` and `kill` (SIGKILL only) on the containers you pick: `all`, `label` (containers with the label `trinetra.control=true`), or up to 64 names or `prefix*` patterns. Nothing removes, creates, renames or execs into a container. `stop` and `restart` run as jobs, so they finish even if the page that asked is closed.
- **`docker.prune`** (high): `dangling` (untagged images), `build-cache`, and `unused`. `unused` removes every image no container uses that was **created** more than 24 hours ago, tagged ones included, and so the old copy you would roll back to. The 24 hours count from when the image was built, not from when you pulled it. Consent shows the line `unused: including every image no container uses`. Volumes, containers and networks are never pruned.
- **`docker.update`** (high): `docker compose pull` then `docker compose up -d --no-build` on the Compose projects you pick (`--projects`).

What Trinetra holds to:

- **Names, never ids.** A target is always the container's or the project's own name. Trinetra looks the name up, acts on the id it found at that moment, and refuses a name that is not Docker's own spelling. A 12-character id is not a name.
- **Trinetra is never a target.** Its own container, any container sharing its network namespace (`--network container:...`, `network_mode: service:...`) and any Compose project containing one are refused. If Trinetra runs in a container it cannot identify, all container control and Compose updates are off; `docker.prune` stays available, since it cannot remove a running container's image. While Trinetra runs in a container it has identified, a container that was created but never started cannot be controlled through a plugin, and a Compose project containing one cannot be updated: Docker reports none of its hostname, hosts or resolv.conf files, so Trinetra cannot rule out that it shares Trinetra's network. (In a container Trinetra cannot identify, all control is off anyway.) Plugin pages and drawers show no action button for a target Trinetra would refuse as protected; the check at the click still decides.
- **No environment.** No probe and no plugin call returns a container's environment variables. Plugins with `docker.read` get the image, health, restarts, start time, Compose project and labels under `com.docker.compose.`, `trinetra.` and `org.opencontainers.image.`.
- **Compose files are checked before anything runs.** The compose files come from the project's own container labels, and every file Compose would read must pass the ownership rule (owned by root, not writable by group or others, and the same for every directory above it): the compose files, `.env`, every `include`, `extends`, `env_file` and `label_file`, and every secret and config `file:`. A file owned by the daemon's user is refused even when the daemon does not run as root, because plugins can run as that user. Build contexts and Dockerfiles are not checked: `up` runs with `--no-build`, so Compose reads none. A project is refused only when a path cannot be resolved ahead of time: `${...}` in a path, a remote include, includes or extends nested deeper than 4, any YAML tag (`!reset`, `!override`, ...), or `$` or a file reference in `security_opt`. The refusal names the path or key.
- **Labels are trusted.** Trinetra reads the compose files and working directory from `com.docker.compose.project.*` labels. Whoever can set those labels can already run containers as root.
- **`up -d` is plain `up -d`.** It starts services of the project that were stopped, and leaves orphan containers in place (no `--remove-orphans`). Nothing is built (`--no-build`).
- **One at a time.** Updates run one at a time per host, and never while a prune runs, so a prune cannot delete an image an update just pulled.

### The `containers` plugin

The first-party `containers` plugin (see [First-party plugins](#first-party-plugins)) is the user of `docker.control`. Prune and Compose update have no first-party plugin yet.

```bash
sudo trinetra plugin install containers
sudo trinetra plugin enable containers --containers web,db
sudo trinetra plugin scope containers --containers label   # containers labelled trinetra.control=true
```

### Docker through sudo

When Trinetra reaches Docker through `sudo` (`trinetra doctor` shows `docker: available=true method=sudo`), each Docker path plugins use needs its own sudoers rule, and runs `sudo -n`, so a missing rule fails at once. `trinetra doctor` asks `sudo -n -l` for the exact commands each path runs, without running them (the one command it does run is `docker compose version`). A rule that needs a password is reported as `needs a NOPASSWD rule for docker ...`. When the daemon is running, `sudo trinetra doctor` prints the daemon's own report, so the checks are made as the daemon's user; when it is not, a root doctor asks for the unit's user with `sudo -n -l -U <user>` and checks that user's access to the Docker socket (from the unit's `DOCKER_HOST` when it is `unix://`; `unknown` for TCP or rootless Docker). It prints for example:

```text
plugin docker read: needs a sudoers rule for docker inspect, system df
plugin docker control: needs a sudoers rule for docker inspect, start, stop, restart, pause, unpause, kill
plugin docker prune: available
plugin docker compose: needs a sudoers rule for docker inspect, compose
docker compose plugin: unknown: the sudoers rule does not allow docker compose
```

**Give Docker sudoers rules or Docker socket access to the daemon's user only when no plugin runs unisolated.** An unisolated plugin runs as the daemon's user and is not a security boundary: it can use anything that user can reach, including the Docker socket or Docker sudo rules, the control token, the state directory and the plugin grants (so it can grant itself more). `no_new_privs` and the non-dumpable daemon only block sudo and ptrace. Docker access for that user is root for its plugins too, past every check Trinetra makes. `trinetra doctor` prints `plugin unisolated: WARNING ...` whenever plugins run unisolated, naming Docker when the daemon's user reaches it by sudo or through the socket, and `unknown` when it cannot tell (a root doctor with the daemon stopped).

These rules let the daemon's user run those Docker commands as root with any arguments. `docker compose *` **is** root-equivalent: a compose file can mount `/` and run anything. `docker inspect *` prints every container's environment variables. Grant them only to a daemon user you would trust with root; Trinetra's checks limit what plugins can ask the daemon to run, not what the daemon's user can run itself.

Add only the lines for the permissions you grant, in `/etc/sudoers.d/trinetra` (`visudo -f`; use the path `command -v docker` prints, and the daemon's user):

```text
# monitoring (already needed for the container list)
trinetra ALL=(root) NOPASSWD: /usr/bin/docker ps *, /usr/bin/docker stats *, /usr/bin/docker logs *, /usr/bin/docker info *
# docker.read for plugins (container details and the docker.df summary)
trinetra ALL=(root) NOPASSWD: /usr/bin/docker inspect *, /usr/bin/docker system df *
# docker.control
trinetra ALL=(root) NOPASSWD: /usr/bin/docker inspect *, /usr/bin/docker start *, /usr/bin/docker stop *, /usr/bin/docker restart *, /usr/bin/docker pause *, /usr/bin/docker unpause *, /usr/bin/docker kill *
# docker.prune
trinetra ALL=(root) NOPASSWD: /usr/bin/docker image prune *, /usr/bin/docker builder prune *
# docker.update (also needs ps and inspect)
trinetra ALL=(root) NOPASSWD: /usr/bin/docker compose *
```

## Updating

```bash
sudo trinetra plugin update uptime
sudo trinetra plugin update --all
```

Only plugins installed from the registry are updated this way, and only to a verified version. If the new version asks for **no new permissions**, it replaces the old one and restarts. If it asks for **new permissions**, or drops from verified to unverified, the new version is downloaded and held as pending: the old version keeps running on its old grant, and you are told to run `trinetra plugin enable <id>` to review and accept the new permissions (on the web, **Update** takes you to the consent page). A new place the plugin appears in counts too (see **Appears in** under [Install, enable, configure](#install-enable-configure)). A wider scope counts too: a version that adds a log file pattern, or asks for more memory, CPU or tasks than you granted, waits for consent even though the permission name is the same. Nothing is widened without a fresh consent. This holds for `plugin update`, `plugin install <id>@<version>` over an enabled plugin and the web **Update** button alike; a disabled or failed plugin is updated with no grant at all and asks for every permission when you enable it. There is no automatic plugin update.

## First-party plugins

These plugins are written by the Trinetra team and live in the registry next to community plugins, built, reviewed and signed the same way as any other.

**uptime** adds HTTP(S), TCP, TLS-certificate-expiry, DNS, domain-expiry (RDAP), SMTP and IMAP checks, each with a graph, and alerts when a check fails several runs in a row, or a certificate or domain registration is about to expire. Domain checks send the domain name to rdap.org and run at most every 12 hours. On a fleet master it also shows a **By location** table (each check as `up`, `down` or `unknown` on every node running the plugin) and raises `down_everywhere` when at least two locations report a check and all are down. Permissions: `net.outbound`, `metrics.publish`, `metrics.read`, `fleet.read`, `alerts.raise`; an update from 0.1.x adds the last two, so it waits for your approval (see [Updating](#updating)). Add `slo=99.9` (and optionally `slo_window=7d`) to a check to give it an availability objective: it gets an error-budget series, an Objectives table and `slo_fast_burn` and `slo_slow_burn` alerts. Checks are one per line in the `checks` setting. From 0.4.0 it also provides the `checks@1` capability, so other plugins (such as slo) can read its check results; it needs host API 1.2. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/uptime) for the syntax and series. Its checks page sits under Monitor, and a **Checks down** tile can be added to the dashboard. Version 0.5.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**prometheus** serves your host's metrics at `GET /metrics` in Prometheus text format on its own listener (default `127.0.0.1:9469`, optional bearer token), and ships a Grafana dashboard. On a fleet master it can add per-node series. Permissions: `metrics.read`, `net.listen`, `fleet.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/prometheus) for settings and the metric list.

**forecast** projects when each disk, memory and ZFS pool will be full, from a robust trend over the last 7 days, and raises a warning (critical within 3 days) when one is filling up. It adds a Capacity page and a dashboard panel. Permissions: `metrics.read`, `metrics.publish`, `alerts.raise`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/forecast) for how the trend is fitted and the series it publishes. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**correlate** answers "what else changed when this alert fired?". About 5 minutes after a new alert it compares this host's series (CPU, memory, load, disks, network, container CPU and memory) in the 30 minutes before and 5 minutes after the alert with the previous 24 hours, and lists the top 8 movers with charts, plus container state changes. It keeps the last 50 reports. An optional `notify` setting sends a short summary of each report through your notification channels (combined, and kept under the 6 per hour limit). Permissions: `alerts.read`, `metrics.read`, `docker.read`, `notify.send`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/correlate). Its report is a **What changed** section on the alert's detail page; it has no page of its own. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**heartbeat** lets cron jobs, scripts and backups check in over HTTP (`curl https://host:9470/ping/<token>`, with `/start`, `/fail` and `/<exit-code>` variants) and alerts when a check-in is late or reports a failure, with the last output. Checks are `<name> every=1h grace=10m` or `<name> cron="30 2 * * *" tz=Europe/Berlin` lines; the page shows ping URLs and copy-paste snippets for curl, restic, borgmatic and Proxmox backups. It runs its own listener (default `0.0.0.0:9470`) and needs a `token_secret`. Permissions: `net.listen`, `metrics.publish`, `alerts.raise`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/heartbeat). The page sits under Monitor. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**mcp** lets an AI assistant (Claude Code, Claude Desktop, Cursor) read your host over the Model Context Protocol: status, active alerts, alert history, metric history, fleet nodes and containers. It is read-only, listens on `127.0.0.1:9471` by default and needs a bearer token before it starts. Permissions: `net.listen`, `metrics.read`, `alerts.read`, `fleet.read`, `docker.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/mcp) for client configuration.

**slo** tracks availability and latency objectives over a window you choose, shows the error budget left, and raises `slo.<name>.fast_burn` (critical) and `slo.<name>.slow_burn` (warning) using the multi-window burn-rate thresholds from the Google SRE workbook. Gaps in a series count as neither good nor bad. From 0.3.0 an objective can track an uptime check with `series=checks:<name>` through the optional `checks@1` capability (provided by uptime); until a provider is bound it shows `waiting for checks@1` and the other objectives keep running. That version needs host API 1.2. Permissions: `metrics.read`, `metrics.publish`, `alerts.raise`. Objectives are one per line in the `objectives` setting. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/slo) for the syntax and series. The page sits under Monitor. Version 0.4.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**assets** keeps notes, costs and renewal dates for your servers and other things you pay for. It shows them next to each node's state and version, totals the monthly cost per currency without converting, and raises `renewal.<name>.due` when a renewal is close. Permissions: `fleet.read`, `alerts.raise`. Items are one per line in the `items` setting. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/assets) for the syntax. On a fleet master it adds a **Cost** column to the Fleet table, and its page sits under Settings. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**digest** sends a plain-text report of the last day or week through your notification channels: availability (no critical alert open, per node on a master), alert counts by severity, the five noisiest alerts, the longest incident, disk growth and containers that went down. Pick daily or weekly, the time and the time zone; a report missed by less than 6 hours is sent after a restart. A page shows the last report with a **Send now** button, for admins (the host allows 6 messages per hour per plugin). Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3; earlier versions needed plugin API 1.1. Permissions: `metrics.read`, `alerts.read`, `notify.send`, `fleet.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/digest).

**logwatch** raises an alert when a container's log lines match a regular expression, optionally a set number of times within a window, and resolves it after a quiet period. Permissions: `docker.read`, `logs.read`, `alerts.raise`, `metrics.publish`. Rules are one per line in the `rules` setting, for example `web-errors container=web-* match="ERROR|panic:" severity=critical`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/logwatch) for the syntax and how repeated log lines are skipped. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**proxmox** monitors Proxmox VE (and optionally Proxmox Backup Server) with read-only API tokens: a Proxmox page with node status, guests, storage and recent backups, a dashboard panel, CPU and memory graphs, and alerts for stopped guests, offline nodes, full storage, and failed or stale backups. Works with Proxmox's self-signed certificates (paste the CA or turn off verification). Permissions: `net.outbound`, `metrics.publish`, `alerts.raise`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/proxmox) for the token roles, settings and alert list. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3.

**channels** adds alert channels for Microsoft Teams (Workflows webhook), Matrix, PagerDuty, Opsgenie and Pushover. Add one with a channel of type `plugin:channels/<kind>` (kinds `teams`, `matrix`, `pagerduty`, `opsgenie`, `pushover`); recoveries resolve the PagerDuty incident or close the Opsgenie alert that the fire opened. Permissions: `alerts.deliver`, `net.outbound`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/channels) for where to get each token and webhook.

**gpu** reads your graphics cards: NVIDIA through `nvidia-smi`, AMD through `/sys/class/drm` (utilisation, memory, temperature, power) and Intel by clock frequency only, since Intel utilisation needs perf. It adds a dashboard panel, a GPUs section on the host overview and graphs, and raises an alert when a card reaches `temp_warn` (default 85 C). Permissions: `hw.gpu` (opens only the NVIDIA and DRM device nodes), `metrics.publish`, `alerts.raise`. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3; earlier versions needed host API 1.1. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/gpu) for how each vendor is read and the series names.

**containers** (Container control) adds Start, Stop and Restart buttons to the Containers screen rows and the container drawer for the containers you picked, and a **Recent actions** section in the drawer with the last 10 actions on that container. It has no page of its own. A button shows only when the verb is granted, the container is among your targets and its state fits. Every button confirms in a dialog first, Start included; the stop timeout is a setting (default 10 s). It cannot remove, create or exec into a container. With no targets picked it shows no buttons. Permissions: `docker.read`, `docker.control` (verbs `start`, `stop`, `restart`). Version 0.2.0 needs host API 1.5 and Trinetra 0.8.0-beta.3; 0.1.x, with a Containers page, needs host API 1.3 and Trinetra 0.8.0-beta.1. See [Container control](#container-control) and its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/containers).

**noise** finds the alerts that cry wolf. From the last 7 days of alert history it lists each alert with its fire count, whether it flaps (4 fire and recover cycles within an hour), its median time to recover and the share that recover within 2 minutes, and suggests a higher threshold (with the value, for built-in cpu, memory, swap, temperature and disk alerts), a for-duration, or a quiet window when most fires land in the same 3 hours of the day. It only suggests; it changes nothing. It adds a **Noise** column to the Alerts table (a `flapping` badge, or the fire count) and a **Noise** section on the alert's detail page; its page sits under Monitor. Version 0.3.0 needs host API 1.5 and Trinetra 0.8.0-beta.3; earlier versions needed host API 1.1. Permissions: `alerts.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/noise).

**issues** drafts a pre-filled GitHub issue for the row you click, for admins only. It adds **Draft bug report** to each row of the Errors page and **Draft issue** to each alert, and has no page of its own. The result is links that open GitHub's new-issue form with the title and body filled in; Trinetra sends nothing, and the plugin makes no network connection. A Trinetra bug draft is redacted; a draft for your own repository needs the `own_repo` setting. Permissions: `errors.read`, `alerts.read`. Version 0.2.0 needs host API 1.5 and Trinetra 0.8.0-beta.3. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/issues).

## Plugins that use other plugins

A plugin can build on another through a named **capability**, such as `checks@1`. It asks for the capability, not for a specific plugin, so any plugin that provides it can answer. Everything goes through the Trinetra host; plugins never talk to each other directly. Plugin authors: see [Capabilities](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/capabilities.md).

A plugin's Integrations page has a **Uses** panel (what it needs, which provider is bound, and whether that provider is verified) and a **Provides** panel (what it offers and who uses it). `trinetra plugin status <id>` prints the same as `requires:` and `provides:` lines.

**Installing.** Installing a plugin that needs a capability nobody provides installs the registry's default provider with it, in one plan:

```text
$ sudo trinetra plugin install <consumer>
also installs: Uptime 0.4.0 (provides checks@1) — asks for: net.outbound, metrics.publish, ...
Install these first? [y/N]
```

Plugin install now asks before installing required providers; scripts pass `--yes`. Each provider is enabled and consented like any plugin (`trinetra plugin enable <id>`), providers first. The web UI shows the plan on one page ("also installs: ...") and installs and enables every step after you confirm. Only verified registry plugins are installed this way. A community (unverified) provider is never installed or bound for you, and an optional requirement is never installed for you. With no verified provider the install fails with "checks@1 has no verified provider; install one first" and lists the ones the catalog knows.

**Choosing a provider.** When exactly one verified provider is enabled, it is bound automatically. With several, or when the only one is a community plugin, the requirement shows `choose` until you pick:

```bash
sudo trinetra plugin bind <consumer> <capability> <provider>
sudo trinetra plugin bind slo checks@1 uptime
```

The web page has a selector in the **Uses** panel. A binding is audited and never changes silently. A verified plugin bound to an unverified provider works, and both pages say "uses an unverified plugin for ...".

**When a provider is not there.** The consumer keeps running and reports `waiting for checks@1`; nothing crashes. Stopping or disabling a provider is allowed, and warns with the list of plugins that depend on it. Removing one is refused while an enabled plugin has a mandatory requirement bound to it and no other verified provider could take over: "uninstall them first or use --force". `sudo trinetra plugin remove <id> --force` (or the **Remove and disable the plugins that use it** button) disables those plugins first and records it in the audit log. An update that stops providing a capability others use waits for your confirmation, with the affected plugins listed.

**Fleet.** The master's push confirmation lists the providers a node also needs, once, and `trinetra plugin push ... --yes` answers it in scripts. Each node resolves them against what it already has and never overrides a provider it uses. A node that cannot install one fails that push with the reason; the others carry on.

**Catalog.** The registry also signs a capabilities catalog (the official contracts and each capability's default provider) as a separate file, fetched and cached with the plugin index. A host refuses a catalog older than one it has seen, expired, or built against an older index. Hosts that predate capabilities never fetch it.

## Running a plugin in development

`trinetra plugin dev` runs a plugin you are writing against this host's daemon, without installing it:

```bash
sudo trinetra plugin dev ./plugins/<id>            # binary at bin/<os>-<arch>/trinetra-plugin-<id>
sudo trinetra plugin dev ./plugins/<id> --bin PATH
```

Plugin authors normally reach it through `trinetra-plugin run`, which builds the plugin first. Dev mode asks you to allow each permission in the directory's `plugin.json`, with the same lines as the consent screen; answering no to any aborts, and the plugin gets only what you allowed. It needs an interactive terminal, runs the plugin unsigned and **not sandboxed**, with no `no_new_privs`, as the user who started it, and prints `DEV MODE: <id> is unsigned and NOT sandboxed. Do not use on production hosts.` The session ends when you stop the command. It is refused when a plugin with the same id is installed or `plugins.allow_unverified` is `false`; while it runs, the plugin shows trust `dev` in `trinetra plugin list`, and attaching it is written to the plugin audit log.

Checking a plugin before it is published is not a daemon command: run `trinetra-plugin check` from the developer CLI (`go install github.com/InfoDiveLabs/trinetra/sdk/cmd/trinetra-plugin@latest`). See the [plugin author handbook](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/README.md).

## Pushing plugins to a fleet

On a [fleet](13-fleet.md) master you can install and enable a plugin on several nodes at once. The master must already have the plugin installed.

```bash
sudo trinetra plugin push uptime --nodes web1,web2
sudo trinetra plugin push uptime --tag prod
sudo trinetra plugin push uptime --tag prod --remove
```

`--nodes` takes node names or ids and `--tag` every node carrying a tag. The command shows the permissions, with the same scope lines as `enable`, and asks you to confirm once, for all targets; if a plugin needs providers the nodes may lack, it lists those too and asks "Install these providers on each node too?" (`--yes` answers it in scripts); unverified plugins get the risk warning and a per-permission prompt (`--accept=perm,perm --i-understand-the-risk` skips the prompts in scripts). The result is a table of node, phase (`offered`, `downloading`, `installed`, `enabled`, `failed`, `removed`), version and error. The same is on the plugin's Integrations page under **Push to nodes**.

Each node applies its own `plugins.log_roots` and `plugins.max_*` ceilings when it installs; a node that refuses shows `failed` with the reason. Your consent on the master is what is recorded on each node (as `fleet:<master id>`), so the children do not prompt. They do not trust the master blindly, though. Each child:

- downloads the package from the master and checks its size and sha256 against the offer;
- for a verified plugin, checks both signatures itself against its own compiled-in release keys, so a master cannot push something the child would refuse from the registry;
- for an unverified plugin, accepts it only if its own `plugins.allow_unverified` is true;
- refuses a revoked version, and any plugin that is neither verified nor unverified (such as one in development).

A plugin that holds a high or critical permission (one that changes the host) is refused by a child unless that child has `plugins.accept_pushed_control` set to `true`. The refusal shows as `failed` with the reason. See [Fleet](13-fleet.md#plugin-pushes-and-control).

An offer waits up to 24 hours for a node that is offline and is delivered when it reconnects. Revocations from the registry are forwarded to every connected node.

## Catalog freshness and revocations

The registry signs its catalog with an expiry of 21 days and re-signs it every week with a new serial, so a healthy registry never looks expired. Your host fetches it about every 24 hours.

- A host refuses an index with a lower serial than one it has already seen, or one valid for more than 30 days.
- If the index expires (the weekly re-sign stopped, or the host cannot reach GitHub for weeks), the catalog is **stale**. Installed plugins keep running. New installs and updates from the registry are refused until a fresh index is fetched: run `trinetra plugin catalog --refresh` or use **Refresh** on Integrations.
- If a plugin version is **revoked** (found to be malicious or broken), the revocation travels in the signed index. On the next refresh the host stops that plugin, removes its grant and marks it `revoked`, with the reason shown on its page and in `plugin status`.
- A build without release keys (a development build) has no catalog and says so; `https://` and file installs still work.

## Configuration keys

| Key | Default | Meaning |
|---|---|---|
| `plugins.allow_unverified` | `true` | Whether unverified plugins may be installed and enabled on this host, including pushes from a fleet master. Set `false` to allow only registry-verified plugins. |
| `plugins.registry_url` | the `index` release of `InfoDiveLabs/trinetra-plugins` | `https://` URL of the directory holding `index.json` and `index.json.sig`. Point it at a mirror if you run one; the index must still be signed with the release keys. |
| `plugins.allow_unisolated` | `false` | Run plugins with no isolation on a host that cannot isolate them (no usable systemd, no namespace support). Off by default: such a host does not start plugins. See [Isolation](#isolation). |
| `plugins.log_roots` | `/var/log` | Comma-separated directories plugins with `logs.files` may read from. A plugin whose patterns lie outside them is refused at install. Add a root for logs kept elsewhere: `sudo trinetra config set plugins.log_roots /var/log,/srv/app/logs`. Trinetra's own directories and system directories such as `/etc` and `/usr` are refused. |
| `plugins.max_memory` | `1G` | The most memory a plugin may request with `resources.raise`. A plugin asking for more is refused at install, never clamped. |
| `plugins.max_cpu` | `200%` | The most CPU a plugin may request (100% is one core). |
| `plugins.max_tasks` | `512` | The most tasks (processes and threads) a plugin may request. Plugins run with 256M, 50% and 64 tasks unless they hold `resources.raise`. |
| `plugins.control_deny` | empty | Comma-separated target names no plugin may act on: containers, units, guests and programs. A trailing `*` makes a prefix, for example `db,web-*`. It applies even to a plugin the admin granted that target. |
| `plugins.accept_pushed_control` | `false` | Whether this node takes a fleet-pushed plugin that holds a high or critical permission. Off by default: such a plugin must be enabled on the host. |
| `plugins.unverified_max_risk` | `high` | The highest risk tier an unverified plugin may be granted: `low`, `medium`, `high` or `critical`. At `high` the admin types the plugin id first. Critical permissions are registry-only unless you raise this. Lowering it stops new consents; plugins already granted keep their grant and `trinetra doctor` lists any unverified plugin granted above the cap. |

```bash
trinetra config get plugins.allow_unverified
sudo trinetra config set plugins.allow_unverified false
```

The `plugins.*` keys change only on the host: edit the config file and send `SIGHUP`, or run `sudo trinetra config set`. The web UI, the control socket and the fleet cannot change them. This keeps a stolen web session or a master from loosening the policy.

Each plugin's own settings are separate: use `trinetra plugin set` or its Integrations page.

## Errors and crashes

A plugin's failures go to Trinetra's [error journal](09-storage-and-data-model.md#the-error-journal-what-went-wrong-inside-trinetra) under the component `plugin:<id>`, next to the daemon's own. Read them with `sudo trinetra errors --component plugin:<id>` (or `--component plugin` for every plugin) and on the Errors page.

- **Panics.** A plugin built with SDK v0.3.0 or later catches a panic in any of its handlers, answers the host with an error as before, and reports `panic: <value>` with the stack and the handler's name (field `call`) to the journal. The plugin keeps running and only that panel shows an error card.
- **Error reports.** A plugin can report an error itself with `ReportError`. It needs no permission and is accepted from any plugin that has connected, whatever host API it declares. A daemon older than 0.8.0-beta.2 refuses the report and the SDK drops it quietly.
- **Log lines.** A plugin's `warn` and `error` log lines are journaled too, at `WARN` and `ERROR`; its `info` lines stay in `trinetra plugin status` and the system log only.
- **Exits.** When a plugin's process exits without being asked to, the daemon journals `plugin exited: <cause>` at `ERROR` with the restart count, the plugin's version and the last 4 KiB of its output (`stderr_tail`, cleaned of terminal escapes and redacted). On the systemd tier the output comes from `journalctl -u trinetra-plugin@<id>`. Repeated crashes fold into one group, and the crash-loop stop is its own `ERROR` record.

Reports and log lines from one plugin share a budget of 60 records and 256 KiB a minute; what is over is counted in one `plugin <id>: N records dropped (rate or size budget)` record. Each record carries the `plugin_version` field, set by the host. The host drops the fields `plugin_version`, `node_id` and `origin_err_id`, any field ending in `_tail` and any with `argv` in its name from what a plugin sends. Details are in [Security: The error journal and plugins](14-security.md#the-error-journal-and-plugins).

**Plugins that read the journal.** The `errors.read` permission (tier medium, host API 1.4) lets a plugin read the journal, for example to draft a bug report. Its consent line reads "can read Trinetra's error reports from all components and fleet nodes, which may include host names and file paths; secrets are redacted on a best-effort basis". It sees every component's errors, other plugins' included, redacted and without command lines or command output. Grant it only to a plugin you would show your error messages to.

**Link widgets.** With host API 1.4 a plugin's panel can show up to 4 links as buttons, each opening an `https://` page in a new tab and showing the destination host. A link the web UI considers unsafe (not `https`, an IP address, a user name in the URL, bidi controls in the label, or a URL that seems to carry a secret) turns the panel into an error card instead.

Host API 1.4 comes with Trinetra 0.8.0-beta.2 and SDK v0.3.0. A plugin that needs it shows as `incompatible` on an older Trinetra.

## Plugins on the core screens

With host API 1.5 a plugin can add row actions and columns to the Monitoring tables (containers get actions and columns; services and processes get columns only), the Fleet nodes, Alerts and Errors, sections to the container drawer, the host page and alert details (`alert.section`), and nav pages under Monitor or Settings. `alert.section` and those nav pages need host API 1.5 and `alert.section` always needs `alerts.read`. The consent screen lists them under **Appears in**.

- **Buttons.** A plugin button opens a confirmation dialog. It says what Trinetra will run (verb, target, node; the permission id is not shown), shows the plugin's own text (at most 160 characters) apart, and has no checkbox. A critical action also asks for the typed host name and a passkey. Stop, restart and other disruptive actions use the danger button style in the drawer and the dialog, a Start the node would refuse (a container that never ran) is disabled with the reason beside it in the table row as well as in the drawer, and the result reads "Stopped <container> on <node>.". Every action runs by POST with the CSRF token; opening the link only shows the dialog. A button is disabled, with the reason, when Trinetra would refuse the target as protected. For a container that was created but never started, the reason is that Docker reports no network files for it, so Trinetra cannot rule out that it shares its own network; start it once with Docker.
- **Tables.** On Monitoring, State and Container stay in view on the left when a table with plugin columns scrolls sideways. A long name wraps at word boundaries, and a plugin cell longer than two lines is cut, with its full text on hover. After an action the table and an open drawer refresh in place.
- **Fleet.** A child node's row actions and columns on `/n/<node>/` are asked of the plugin installed on the master as well, so install it there too; a child that predates beta.3 shows its tables without plugin hooks.
- **Sidebar.** At most 4 plugin pages sit under each core heading (Monitor, for example); the rest form a Plugins group directly under Monitor. A page your role cannot open is not listed. A bookmark to the page of a turned-off plugin says the plugin is off and, for an admin, links to its Integrations page.
- **Plugin settings page.** `/integrations/<id>` opens with the plugin's settings, alert rules, targets and push. Permissions, Appears in, consents, logs, isolation and Remove are under **About this plugin**. The Integrations list puts failing and degraded plugins first, then ones with an update to review.
- **Dashboard tiles.** A plugin tile whose value does not start with a digit is drawn small, like "Online", with no tone. You can pick at most 4 tiles; more shows "Pick at most 4 tiles."
- **Limits.** Meters outside 0 to 1 are set to the nearest end (a NaN meter is dropped). A row-column cell over 120 bytes is cut and ends in "…". Text with a bidi or C1 control character: a widget title, key, name or label makes only that widget show a refusal card; an action's label or confirm text is replaced with Trinetra's own wording; a row-column cell is left empty; a dashboard tile with such text is absent.
- **Page links.** A link such as `trinetra:page/<id>?<key>=<val>` may carry one parameter. Trinetra gives it to that plugin's own page only.
- **Older plugins.** A plugin that declares host API 1.4 or older and has sections is treated as appearing in those sections for consent. Its consent digest changed in 0.8.0-beta.3, so a fleet push of such a plugin between versions before and after it is refused until both sides are upgraded.

Host API 1.5 comes with Trinetra 0.8.0-beta.3 and SDK v0.4.0. A plugin that needs it shows as `incompatible` on an older Trinetra.

## Troubleshooting

**Start with `trinetra plugin status <id>`.** It prints the state and reason, whether the process is running and how often it restarted, the plugin's own health message, the permissions granted, the consent history and its last ten log lines. The Integrations page shows the same, plus the recent log.

**A plugin keeps crashing.** The daemon restarts a crashed plugin. After 5 crashes within 10 minutes it stops trying, marks the plugin `failed` with the reason (`crash loop: 5 crashes in 10 minutes; last error: ...`) and raises an alert through your notification channels, titled `Plugin <name> stopped after repeated crashes; re-enable it to retry`. Fix the cause (usually its settings), then `sudo trinetra plugin enable <id>` to try again. The re-enable keeps the targets you picked before; pass `--containers` (or another target flag) only to change them. Each crash is in the error journal with the end of the plugin's output: `sudo trinetra errors --component plugin:<id>`, then `trinetra errors show <err_id>` (see [Errors and crashes](#errors-and-crashes)).

**An error card in a panel.** The plugin returned an error, was too slow or sent something invalid. Only that card is affected. See [slots and widgets](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/slots-and-widgets.md#error-cards) for the cases, and check the plugin's logs and health message.

**Logs.** `trinetra plugin status <id>` and the Integrations page show what the plugin logged through the host. The process itself runs as the systemd unit `trinetra-plugin@<id>.service`, so `journalctl -u trinetra-plugin@<id>` shows its raw output.

**Install fails because the catalog is stale.** Refresh the catalog (see above). If the refresh fails, check that the host can reach `github.com`; `plugin catalog` prints the `last refresh failed` reason.

**Install fails with a signature error.** A registry package whose signatures do not verify against this build's keys is refused. An older Trinetra build may not yet trust a key a plugin was signed with; update Trinetra.

**"unverified plugins are disabled".** `plugins.allow_unverified` is `false` on this host (or on the node you pushed to).

**"not started: this host cannot isolate plugins".** The host has no usable systemd and no namespace support for the daemon's user, and `plugins.allow_unisolated` is off. The plugin's state is `failed` and its reason lists what the probe found. Run `sudo trinetra doctor` for the same reasons and a fix, such as `sudo trinetra apparmor-install` for a non-root daemon on Ubuntu 23.10 or later, running the daemon as root, or enabling unprivileged user namespaces. To run plugins anyway, see [Isolation](#isolation). Plugins retry when the daemon next starts.

**"not started by host policy: ...".** The plugin asks for more than this host allows: log files outside `plugins.log_roots`, or memory, CPU or tasks above `plugins.max_memory`, `plugins.max_cpu` or `plugins.max_tasks`. Raise the setting, or leave the plugin disabled.

**A log-reading plugin says "Trinetra runs as <user> and cannot read <path>".** The daemon can only read what its own user can read. Add that user to the file's group (often `adm`) and restart `trinetra`. A root daemon does not hit this.

**A ping plugin says "this host does not allow unprivileged ping".** The daemon is not root and its group is outside `net.ipv4.ping_group_range`. Set that sysctl to include the group the message names (Trinetra never changes it); `trinetra doctor` prints `plugin ping:` with the mode in use.

**A plugin says "waiting for checks@1".** It needs a capability no running provider supplies. Install or enable one, or choose one with `trinetra plugin bind` (see [Plugins that use other plugins](#plugins-that-use-other-plugins)).

**A plugin refuses to start after an upgrade with "rebuild with pluginsdk".** It was built with an older plugin SDK and sends no identity. Update it (`trinetra plugin update <id>`).

**A container button does nothing, or says it was refused.** Run `sudo trinetra doctor` and read, in order:
- `Trinetra's own container:` `in a container it cannot identify` or `could not tell whether it runs in a container` means all container control is off; the indented line under it says why. A common cause is running Trinetra with another container's network (`--network container:...`) and the host's cgroup namespace (`--cgroupns host`); give it its own network or drop `--cgroupns host`.
- `plugin docker control:` (or `prune:`, `compose:`) `needs a sudoers rule for ...`: add the rule shown in [Docker through sudo](#docker-through-sudo).
- `docker compose plugin: not installed`: install the Docker Compose plugin for `docker.update`.

Then check `trinetra plugin info containers`: the container must be among the targets (`plugin scope`), not in `plugins.control_deny`, and the verb granted. While Trinetra runs in a container it has identified, a container that was created but never started cannot be controlled through a plugin, and a Compose project containing one cannot be updated: Docker reports none of its hostname, hosts or resolv.conf files, so Trinetra cannot rule out that it shares Trinetra's network. (In a container Trinetra cannot identify, all control is off anyway.) Two actions on one container cannot run at once (`already running on <name>`), and a plugin runs at most 2 actions at a time. Refusals by the grant, the ticket, the protected set and the limits are written as `plugin.action` lines to the plugin audit log (see [Operations: Troubleshooting](10-operations.md#troubleshooting)); a refusal earlier than that, such as a name Docker does not know, is returned to the plugin and may not be.

**No Integrations page.** It is for admins; a viewer account does not see it.

---

[Previous: Security](14-security.md) | [Handbook index](README.md)
