# Plugins

Trinetra can be extended with **plugins**: small programs that add checks, metrics, exporters or pages without changing the core. This chapter is for operators who install and run them. To write one, see the [plugin author docs](../plugins/README.md).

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
- **Sandboxed.** Each plugin runs as a systemd service under its own dynamic user: no new privileges, read-only system, no home directory, a private state directory as the only writable place, and no network unless it was granted. The details are in the [permissions reference](../plugins/permissions.md#sandbox).
- **Permissions you approve.** A plugin can only do what its manifest asks for and you consented to (for example `net.outbound`, `metrics.publish`). Each plugin gets its own token, and that token only opens the calls its granted permissions allow.
- **JSON only.** A plugin never sends HTML or JavaScript. It describes its UI as data (tables, charts, forms), and `trinetra-web` renders that with its own code. The browser never talks to a plugin, and the web UI's content security policy is unchanged.
- **Bounded.** Every call from the core to a plugin has a deadline and a size cap. A hung or broken plugin shows an error card in its own panel and nothing else.
- **Nothing runs until you say so.** Installing a plugin does not start it. Enabling it shows the permissions and records your consent.

Where systemd is not available the plugin runs as a plain child process without the filesystem and system call sandbox; treat that as development only (see the [permissions reference](../plugins/permissions.md#sandbox)).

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

Install downloads, verifies and stores the plugin and prints its trust level and permissions. It does **not** start it. The next step is consent:

```bash
sudo trinetra plugin enable uptime
```

This lists each permission with its plain-language description and asks `Grant these permissions? [y/N]`. For scripts, `--accept=perm1,perm2` must list exactly the plugin's permissions; unverified plugins additionally need `--i-understand-the-risk`. The grant is recorded with who gave it, from where (`cli`, `web` or a fleet master) and for which version.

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

## Updating

```bash
sudo trinetra plugin update uptime
sudo trinetra plugin update --all
```

Only plugins installed from the registry are updated this way, and only to a verified version. If the new version asks for **no new permissions**, it replaces the old one and restarts. If it asks for **new permissions**, or drops from verified to unverified, the new version is downloaded and held as pending: the old version keeps running on its old grant, and you are told to run `trinetra plugin enable <id>` to review and accept the new permissions (on the web, **Update** takes you to the consent page). Nothing is widened without a fresh consent. This holds for `plugin update`, `plugin install <id>@<version>` over an enabled plugin and the web **Update** button alike; a disabled or failed plugin is updated with no grant at all and asks for every permission when you enable it. There is no automatic plugin update.

## First-party plugins

These plugins are built by the Trinetra team and published in the same registry, signed the same way as any other.

**uptime** adds HTTP(S), TCP, TLS-certificate-expiry, DNS, domain-expiry (RDAP), SMTP and IMAP checks, each with a graph, and alerts when a check fails several runs in a row, or a certificate or domain registration is about to expire. Domain checks send the domain name to rdap.org and run at most every 12 hours. On a fleet master it also shows a **By location** table (each check as `up`, `down` or `unknown` on every node running the plugin) and raises `down_everywhere` when at least two locations report a check and all are down. Permissions: `net.outbound`, `metrics.publish`, `metrics.read`, `fleet.read`, `alerts.raise`; an update from 0.1.x adds the last two, so it waits for your approval (see [Updating](#updating)). Add `slo=99.9` (and optionally `slo_window=7d`) to a check to give it an availability objective: it gets an error-budget series, an Objectives table and `slo_fast_burn` and `slo_slow_burn` alerts. Checks are one per line in the `checks` setting. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/uptime) for the syntax and series.

**prometheus** serves your host's metrics at `GET /metrics` in Prometheus text format on its own listener (default `127.0.0.1:9469`, optional bearer token), and ships a Grafana dashboard. On a fleet master it can add per-node series. Permissions: `metrics.read`, `net.listen`, `fleet.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/prometheus) for settings and the metric list.

**forecast** projects when each disk, memory and ZFS pool will be full, from a robust trend over the last 7 days, and raises a warning (critical within 3 days) when one is filling up. It adds a Capacity page and a dashboard panel. Permissions: `metrics.read`, `metrics.publish`, `alerts.raise`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/forecast) for how the trend is fitted and the series it publishes.

**correlate** answers "what else changed when this alert fired?". About 5 minutes after a new alert it compares this host's series (CPU, memory, load, disks, network, container CPU and memory) in the 30 minutes before and 5 minutes after the alert with the previous 24 hours, and lists the top 8 movers with charts, plus container state changes. It keeps the last 50 reports. An optional `notify` setting sends a short summary of each report through your notification channels (combined, and kept under the 6 per hour limit). Permissions: `alerts.read`, `metrics.read`, `docker.read`, `notify.send`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/correlate).

**heartbeat** lets cron jobs, scripts and backups check in over HTTP (`curl https://host:9470/ping/<token>`, with `/start`, `/fail` and `/<exit-code>` variants) and alerts when a check-in is late or reports a failure, with the last output. Checks are `<name> every=1h grace=10m` or `<name> cron="30 2 * * *" tz=Europe/Berlin` lines; the page shows ping URLs and copy-paste snippets for curl, restic, borgmatic and Proxmox backups. It runs its own listener (default `0.0.0.0:9470`) and needs a `token_secret`. Permissions: `net.listen`, `metrics.publish`, `alerts.raise`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/heartbeat).

**mcp** lets an AI assistant (Claude Code, Claude Desktop, Cursor) read your host over the Model Context Protocol: status, active alerts, alert history, metric history, fleet nodes and containers. It is read-only, listens on `127.0.0.1:9471` by default and needs a bearer token before it starts. Permissions: `net.listen`, `metrics.read`, `alerts.read`, `fleet.read`, `docker.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/mcp) for client configuration.

**slo** tracks availability and latency objectives over a window you choose, shows the error budget left, and raises `slo.<name>.fast_burn` (critical) and `slo.<name>.slow_burn` (warning) using the multi-window burn-rate thresholds from the Google SRE workbook. Gaps in a series count as neither good nor bad. Permissions: `metrics.read`, `metrics.publish`, `alerts.raise`. Objectives are one per line in the `objectives` setting. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/slo) for the syntax and series.

**assets** keeps notes, costs and renewal dates for your servers and other things you pay for. It shows them next to each node's state and version, totals the monthly cost per currency without converting, and raises `renewal.<name>.due` when a renewal is close. Permissions: `fleet.read`, `alerts.raise`. Items are one per line in the `items` setting. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/assets) for the syntax.

**digest** sends a plain-text report of the last day or week through your notification channels: availability (no critical alert open, per node on a master), alert counts by severity, the five noisiest alerts, the longest incident, disk growth and containers that went down. Pick daily or weekly, the time and the time zone; a report missed by less than 6 hours is sent after a restart. A page shows the last report with a **Send now** button (the host allows 6 messages per hour per plugin). Needs plugin API 1.1. Permissions: `metrics.read`, `alerts.read`, `notify.send`, `fleet.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/digest).

**logwatch** raises an alert when a container's log lines match a regular expression, optionally a set number of times within a window, and resolves it after a quiet period. Permissions: `docker.read`, `logs.read`, `alerts.raise`, `metrics.publish`. Rules are one per line in the `rules` setting, for example `web-errors container=web-* match="ERROR|panic:" severity=critical`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/logwatch) for the syntax and how repeated log lines are skipped.

**proxmox** monitors Proxmox VE (and optionally Proxmox Backup Server) with read-only API tokens: a Proxmox page with node status, guests, storage and recent backups, a dashboard panel, CPU and memory graphs, and alerts for stopped guests, offline nodes, full storage, and failed or stale backups. Works with Proxmox's self-signed certificates (paste the CA or turn off verification). Permissions: `net.outbound`, `metrics.publish`, `alerts.raise`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/proxmox) for the token roles, settings and alert list.

**channels** adds alert channels for Microsoft Teams (Workflows webhook), Matrix, PagerDuty, Opsgenie and Pushover. Add one with a channel of type `plugin:channels/<kind>` (kinds `teams`, `matrix`, `pagerduty`, `opsgenie`, `pushover`); recoveries resolve the PagerDuty incident or close the Opsgenie alert that the fire opened. Permissions: `alerts.deliver`, `net.outbound`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/channels) for where to get each token and webhook.

**gpu** reads your graphics cards: NVIDIA through `nvidia-smi`, AMD through `/sys/class/drm` (utilisation, memory, temperature, power) and Intel by clock frequency only, since Intel utilisation needs perf. It adds a dashboard panel, a GPUs section on the host overview and graphs, and raises an alert when a card reaches `temp_warn` (default 85 C). Permissions: `hw.gpu` (opens only the NVIDIA and DRM device nodes), `metrics.publish`, `alerts.raise`. Needs host API 1.1. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/gpu) for how each vendor is read and the series names.

**noise** finds the alerts that cry wolf. From the last 7 days of alert history it lists each alert with its fire count, whether it flaps (4 fire and recover cycles within an hour), its median time to recover and the share that recover within 2 minutes, and suggests a higher threshold (with the value, for built-in cpu, memory, swap, temperature and disk alerts), a for-duration, or a quiet window when most fires land in the same 3 hours of the day. It only suggests; it changes nothing. Needs host API 1.1. Permissions: `alerts.read`. See its [README](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/noise).

## Pushing plugins to a fleet

On a [fleet](13-fleet.md) master you can install and enable a plugin on several nodes at once. The master must already have the plugin installed.

```bash
sudo trinetra plugin push uptime --nodes web1,web2
sudo trinetra plugin push uptime --tag prod
sudo trinetra plugin push uptime --tag prod --remove
```

`--nodes` takes node names or ids and `--tag` every node carrying a tag. The command shows the permissions and asks you to confirm once, for all targets; unverified plugins get the risk warning and a per-permission prompt (`--accept=perm,perm --i-understand-the-risk` skips the prompts in scripts). The result is a table of node, phase (`offered`, `downloading`, `installed`, `enabled`, `failed`, `removed`), version and error. The same is on the plugin's Integrations page under **Push to nodes**.

Your consent on the master is what is recorded on each node (as `fleet:<master id>`), so the children do not prompt. They do not trust the master blindly, though. Each child:

- downloads the package from the master and checks its size and sha256 against the offer;
- for a verified plugin, checks both signatures itself against its own compiled-in release keys, so a master cannot push something the child would refuse from the registry;
- for an unverified plugin, accepts it only if its own `plugins.allow_unverified` is true;
- refuses a revoked version, and any plugin that is neither verified nor unverified (such as one in development).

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

```bash
trinetra config get plugins.allow_unverified
sudo trinetra config set plugins.allow_unverified false
```

Each plugin's own settings are separate: use `trinetra plugin set` or its Integrations page.

## Troubleshooting

**Start with `trinetra plugin status <id>`.** It prints the state and reason, whether the process is running and how often it restarted, the plugin's own health message, the permissions granted, the consent history and its last ten log lines. The Integrations page shows the same, plus the recent log.

**A plugin keeps crashing.** The daemon restarts a crashed plugin. After 5 crashes within 10 minutes it stops trying, marks the plugin `failed` with the reason (`crash loop: 5 crashes in 10 minutes; last error: ...`) and raises an alert through your notification channels, titled `Plugin <name> stopped after repeated crashes; re-enable it to retry`. Fix the cause (usually its settings), then `sudo trinetra plugin enable <id>` to try again.

**An error card in a panel.** The plugin returned an error, was too slow or sent something invalid. Only that card is affected. See [slots and widgets](../plugins/slots-and-widgets.md) for the cases, and check the plugin's logs and health message.

**Logs.** `trinetra plugin status <id>` and the Integrations page show what the plugin logged through the host. The process itself runs as the systemd unit `trinetra-plugin@<id>.service`, so `journalctl -u trinetra-plugin@<id>` shows its raw output.

**Install fails because the catalog is stale.** Refresh the catalog (see above). If the refresh fails, check that the host can reach `github.com`; `plugin catalog` prints the `last refresh failed` reason.

**Install fails with a signature error.** A registry package whose signatures do not verify against this build's keys is refused. An older Trinetra build may not yet trust a key a plugin was signed with; update Trinetra.

**"unverified plugins are disabled".** `plugins.allow_unverified` is `false` on this host (or on the node you pushed to).

**No Integrations page.** It is for admins; a viewer account does not see it.

---

[Previous: Security](14-security.md) | [Handbook index](README.md)
