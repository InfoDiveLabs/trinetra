# Heartbeat

Cron jobs, scripts and backups check in to Trinetra over HTTP. Trinetra alerts when a check-in is late or reports a failure, and keeps the last output.

Permissions:

- `net.listen`: receives the check-ins on its own listener.
- `metrics.publish`: records `check.<name>.up` and `check.<name>.duration_s`.
- `alerts.raise`: raises and resolves the late and failed alerts.

## Settings

| Setting | Default | Meaning |
|---|---|---|
| `listen` | `0.0.0.0:9470` | Address that receives check-ins. |
| `token_secret` | none, required | At least 16 characters. Check tokens are derived from it, so changing it changes every URL. |
| `checks` | none | One per line, at most 100 (see below). |
| `public_url` | empty | Base URL used in the page's snippets, for example `https://hb.example.com`. |

Without `token_secret` the plugin does not listen and reports an error.

## Checks

```
<name> every=<duration> [grace=<duration>]
<name> cron="<min hour day month weekday>" [tz=<IANA zone>] [grace=<duration>]
```

- Names are lowercase letters, digits, `-` and `_`, up to 64 characters.
- `every` is at least 10s. `cron` takes 5 fields (numbers, `*`, ranges `a-b`, lists `a,b`, steps `*/n` and `a-b/n`, month and weekday names) or `@hourly`, `@daily`, `@midnight`, `@weekly`, `@monthly`, `@yearly`. When day of month and weekday are both restricted, either one matches.
- `tz` defaults to UTC. A wall-clock time skipped by a DST jump runs once, shifted by the length of the jump. A time that happens twice runs on the first.
- `grace` defaults to 1m. A check is late when no success arrived by the due time plus grace. Due time is the last success plus `every`, or the next cron time after the last success. A new check counts from the moment it was added.
- A job that reports slightly before its cron time (for example 01:59 for a 02:00 schedule) leaves that day's 02:00 due, so give such jobs enough grace.

Each check's token is `hex(hmac-sha256(token_secret, name))[:24]`. The Heartbeat page (admin only) lists the ping URLs.

## Endpoints

`GET`, `HEAD` or `POST` on `http://<host>:<port>/ping/<token>`:

| Path | Meaning |
|---|---|
| `/ping/<token>` | success |
| `/ping/<token>/start` | the job started (the next success records `duration_s`) |
| `/ping/<token>/fail` | failure |
| `/ping/<token>/<exit-code>` | exit code 0 to 255; 0 is success, anything else a failure |

The body is read up to 100 KiB (larger gets 413) and the first 10 KiB is kept as the last output. Unknown tokens get 404 and change nothing. The listener speaks plain HTTP; put a TLS reverse proxy in front of it if check-ins cross an untrusted network.

## Series and alerts

- `check.<name>.up`: 1 or 0 (late or failed). Not published while a new check has not had its first success.
- `check.<name>.duration_s`: seconds from a start ping to the success that followed it.
- `check.<name>.late` (warning): no success within period plus grace. Resolved by the next success.
- `check.<name>.failed` (critical): a failure check-in; the body carries the last output (first 2000 characters). Resolved by the next success.

Two series per check keep 100 checks inside the host's 200-series limit.

## State

Last ping, last success, last output and the raised-alert flags are saved to `state.json` in the plugin's data directory, so a restart neither forgets check-ins nor re-raises alerts. A damaged file is ignored. If the host passes no data directory the plugin runs without saving and says so in the log.

## Examples

```
curl -fsS -m 10 --retry 3 http://HOST:9470/ping/<token>

restic backup /data && curl -fsS -m 10 --retry 3 http://HOST:9470/ping/<token>
```

borgmatic:

```
healthchecks:
    ping_url: http://HOST:9470/ping/<token>
```

The Heartbeat page also shows a Proxmox vzdump hook script.

## Build

```
make plugins PLUGINS=heartbeat
```

## Permissions

<!-- trinetra:permissions -->
- `net.listen` (medium): Opens the HTTP port that cron jobs and scripts call to check in.
- `metrics.publish` (low): Publishes check status and age as metric series.
- `alerts.raise` (medium): Raises an alert when a check-in is late or reports a failure.
<!-- /trinetra:permissions -->
