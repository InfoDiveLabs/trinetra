# Uptime

HTTP(S), TCP, TLS certificate expiry, DNS, domain expiry, SMTP and IMAP checks for Trinetra, with latency graphs and alerts.

Permissions:

- `net.outbound`: to connect to the hosts you check, and to rdap.org for domain checks.
- `metrics.publish`: to record the latency and days-left series.
- `metrics.read`: to read each check's `up` series back, for the by-location table.
- `fleet.read`: to list the fleet's nodes and read their history, for the by-location table. Updating from 0.1.x to a version with this permission asks you to approve it again.
- `alerts.raise`: to raise and resolve the down and expiry alerts.

## Checks

One per line in the `checks` setting:

```
<kind> <target> [name=<n>] [interval=<d>] [timeout=<d>] [keyword=<text>] [expect=<code>] [record=<A|AAAA|CNAME|TXT>] [value=<expected>] [starttls=<require|auto|off>]
```

| Kind | Target | Passes when |
|---|---|---|
| `http` | `http(s)://...` | status is 2xx (or `expect`), `keyword` is in the first 1 MiB of the body |
| `tcp` | `host:port` | the connection opens |
| `tls` | `host:port` (port defaults to 443) | the certificate chain verifies for the host and has not expired |
| `dns` | host name | the record exists and, with `value=`, matches it |
| `domain` | domain name such as `example.com` | an RDAP lookup finds the registration and it has not expired |
| `smtp` | `host[:port]` (port defaults to 25) | the banner is `220`, `EHLO` is accepted and, per `starttls=`, the TLS upgrade works |
| `imap` | `host[:port]` (port defaults to 143) | the greeting is `* OK`, `CAPABILITY` works and, per `starttls=`, the TLS upgrade works |

### Domain, SMTP and IMAP

- `domain` asks `https://rdap.org/domain/<name>`, which redirects to the registry, and reads the `expiration` event. An unknown domain or TLD, a response without an expiration date, or an RDAP error makes the check fail with that reason. The lookup runs at most every 12 hours: a shorter `interval=` is raised to 12h, and the result is cached across settings changes. Because registries and rdap.org can be slow, a domain check without `timeout=` waits up to 30s (or `default_timeout` if that is longer); a timeout shows as "RDAP lookup timed out". Names are sent to rdap.org and the registry, so leave this kind out if that is not acceptable.
- `smtp` and `imap` on ports 465 and 993 use TLS from the first byte. On other ports `starttls=` decides: `auto` (default) upgrades when the server offers STARTTLS, `require` fails when it does not, `off` stays in plain text. When TLS is used the certificate must verify for the host and its days left are reported. The check never authenticates or sends mail; it ends with `QUIT` or `LOGOUT`. Banner text shown in the Uptime table is cut to 80 characters.

Quote values containing spaces: `keyword="all systems go"`. `interval` is at least 10s, `timeout` at most 60s.

## Series and alerts

- Two series per check, so the host's 200-series plugin limit fits 100 checks: `check.<name>.up` (1 or 0 every run) and `check.<name>.latency_ms` (http, tcp, dns; only on success) , `cert.<name>.days_left` (tls) or `domain.<name>.days_left` (domain). smtp and imap publish latency; their certificate days appear in the Uptime table and the expiry alert. Certificate days for https http checks are in the Uptime table and the expiry alert, not a series.
- Past the host's series limit (for example after many renames) a check keeps running and alerting but is not recorded; the plugin status and the Uptime page list those checks. Checks beyond the 100th are not run and are reported the same way.
- `check.<name>.down` is raised critical after `down_after_runs` consecutive failures and resolved on the first success.
- `cert.<name>.expiring` is raised warning when the certificate has fewer than `cert_warn_days` days left and resolved on renewal.
- `domain.<name>.expiring` is raised warning when the registration expires in `domain_warn_days` days or fewer (default 30) and resolved after renewal. A domain that has already expired also fails the check, so `check.<name>.down` follows after `down_after_runs` runs (12 hours apart).

## By location (fleet master)

On a fleet master the Uptime page gets a **By location** table: one row per check, one column per node that runs this plugin, each cell `up`, `down` or `unknown` (no point in the last 10 minutes, or 3 times the check interval if longer). Run the plugin with the same checks on the master and on the nodes you want to compare. The table is read from the replicated history of `plugin.uptime.check.<name>.up` on each node.

- `check.<name>.down_everywhere` is raised critical on the master when at least two locations report the check and every one of them is down. It resolves as soon as one location is up, when the check is removed, or when the master stops seeing a fleet. The per-node `check.<name>.down` alerts stay on each node.
- On a node that is not a master, without `fleet.read`, or with no other node reporting, the table is hidden, the alert is not raised and the plugin status is unchanged.
- Cost is bounded: at most 50 nodes (the master first, then by name), at most 400 series reads per minute with 4 at a time, and the work rotates through the (check, node) pairs, so a large fleet is refreshed over several minutes. A cell not refreshed for 15 minutes shows `unknown`. Wide fleets are shown as several tables of 11 nodes.

## Build

```
make plugins PLUGINS=uptime   # host platform, into dist/plugins/uptime
PLUGIN_MATRIX=1 make plugins PLUGINS=uptime   # linux amd64/arm64/arm
```
