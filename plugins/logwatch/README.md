# Logwatch

Alerts when a container's log matches a pattern, optionally a number of times within a window.

Permissions:

- `docker.read`: list the containers on this node.
- `logs.read`: read their recent log lines.
- `alerts.raise`: raise and resolve alerts.
- `metrics.publish`: record one match counter per rule.

## Rules

One per line in the `rules` setting, at most 50:

```
<name> container=<glob> match="<regex>" [count=N within=<duration>] [severity=warning|critical]
```

| Part | Meaning |
|---|---|
| `name` | lowercase letters, digits, `-` or `_`, up to 32 characters; unique |
| `container=` | glob over container names (`web-*`, `db`, `app-[0-9]`) |
| `match=` | RE2 regular expression, tried on each new line; quote it if it has spaces, write `\"` for a literal quote |
| `count=` and `within=` | fire only after N matching lines inside the window (1 to 1000 lines, 1s to 24h); give both or neither |
| `severity=` | `warning` (default) or `critical` |

Examples:

```
web-errors container=web-* match="ERROR|panic:" severity=critical
db-oom container=postgres match="out of memory"
auth-bruteforce container=auth match="login failed" count=20 within=5m
```

Problems in the setting are reported with the line and column, for example `line 3 col 21: invalid regex: missing closing )`.

## How it works

- Every `poll_interval` (30s) it reads the last 500 lines of each running container that a rule matches, at most 40 containers. Docker's output has no timestamps and mixes stdout and stderr, so new lines are found by overlapping the previous snapshot with the current one. If the snapshots share no lines (the container was recreated, or more than 500 lines arrived between polls) every line counts as new.
- The first read of a container is a baseline: lines already in the log do not alert. Lines that arrive while the plugin is stopped are not seen.
- A burst of more than 500 lines between polls loses the oldest lines. A log whose last 500 lines are all identical looks unchanged.
- Each line is cut to 2 KiB before matching.
- `alerts.raise` is used once per rule and container: `rule.<name>.<container>`, with the last 5 matching lines in the body. It resolves when the rule has had no match in that container for `quiet` (default 10m), when the rule is edited or removed, or when the container is gone.
- Series: `rule.<name>.matches`, the matching lines seen in the last poll, one per rule.

## Build

```
make plugins PLUGINS=logwatch   # host platform, into dist/plugins/logwatch
PLUGIN_MATRIX=1 make plugins PLUGINS=logwatch   # linux amd64/arm64/arm
```

## Permissions

<!-- trinetra:permissions -->
- `docker.read` (low): Lists running containers to decide which logs match a rule's container pattern.
- `logs.read` (medium): Reads container log lines to match them against the configured patterns.
- `alerts.raise` (medium): Raises an alert when a rule's pattern matches.
- `metrics.publish` (low): Publishes match counts per rule as metric series.
<!-- /trinetra:permissions -->
