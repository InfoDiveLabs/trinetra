# Uptime

HTTP(S), TCP, TLS certificate expiry and DNS checks for Trinetra, with latency graphs and alerts.

Permissions: `net.outbound`, `metrics.publish`, `alerts.raise`.

## Checks

One per line in the `checks` setting:

```
<kind> <target> [name=<n>] [interval=<d>] [timeout=<d>] [keyword=<text>] [expect=<code>] [record=<A|AAAA|CNAME|TXT>] [value=<expected>]
```

| Kind | Target | Passes when |
|---|---|---|
| `http` | `http(s)://...` | status is 2xx (or `expect`), `keyword` is in the first 1 MiB of the body |
| `tcp` | `host:port` | the connection opens |
| `tls` | `host:port` (port defaults to 443) | the certificate chain verifies for the host and has not expired |
| `dns` | host name | the record exists and, with `value=`, matches it |

Quote values containing spaces: `keyword="all systems go"`. `interval` is at least 10s, `timeout` at most 60s.

## Series and alerts

- One series per check, so the host's 200-series plugin limit fits 200 checks: `check.<name>.latency_ms` (http, tcp, dns; a gap means the check failed) or `cert.<name>.days_left` (tls). Up/down state is on the Uptime page and in the alerts.
- Past the host's series limit (for example after many renames) a check keeps running and alerting but is not recorded; the plugin status and the Uptime page list those checks. Checks beyond the 200th are not run and are reported the same way.
- `check.<name>.down` is raised critical after `down_after_runs` consecutive failures and resolved on the first success.
- `cert.<name>.expiring` is raised warning when the certificate has fewer than `cert_warn_days` days left and resolved on renewal.

## Build

```
make plugins PLUGINS=uptime   # host platform, into dist/plugins/uptime
PLUGIN_MATRIX=1 make plugins PLUGINS=uptime   # linux amd64/arm64/arm
```
