# Digest

A daily or weekly plain-text report of how your host did, sent through your notification channels. Needs Trinetra 1.1 plugin API (`host_api ^1.1`).

Permissions:

- `alerts.read`: reads alert history for the period. Everything except disk growth comes from it.
- `metrics.read`: reads the disk usage series (`disk:<mount>`) to show how far each disk grew, and the `cpu` series to find when recording began.
- `fleet.read`: lists the nodes on a master so the report can show availability per node. Without a fleet it only sees this host.
- `notify.send`: sends the report. The host allows 6 messages per hour per plugin.

## Settings

| Setting | Default | Meaning |
|---|---|---|
| `schedule` | `weekly` | `daily` or `weekly`. The report covers the last 24 hours or 7 days up to the send time. |
| `at` | `09:00` | Time of day, HH:MM, 24-hour. |
| `weekday` | `Mon` | Day for weekly reports. |
| `timezone` | empty | IANA name such as `Europe/Berlin`. Empty uses this host's local zone. |

The next run is worked out per calendar date in that zone, so a daylight-saving change moves the instant but keeps the wall-clock time, and never skips or repeats a day. The time a scheduled report was last sent is kept in the plugin's data directory. After a restart a report that was due less than 6 hours ago and not yet sent goes out at once; one missed by 6 hours or more is skipped and the next one is waited for. A fresh install waits for its first scheduled time.

If a scheduled send fails (for example the hourly limit), it is retried every 10 minutes until the 6-hour window closes. The Digest page shows the last error.

## What the report contains

At most 4 KiB. If it would be longer, the lowest sections are dropped first, in this order from the end: containers, disk growth, longest incident, noisiest alerts. The last line says what was trimmed.

- Period, in the configured zone.
- Availability: the share of the period with no critical alert open. Overlapping critical alerts are counted once. If the host has recorded data for less than the period (the first point of the core `cpu` series is later than the period start), availability starts there and the report says "Availability since <time>". On a master, each node is listed; a node counts only its own `fleet:node:<id>:down` alert, and the master line counts every other critical alert it raised.
- Alert counts by severity: how many alerts fired in the period.
- The 5 noisiest alert keys, by number of fires.
- The longest incident: a fire paired with the next recover of the same key. An alert whose recover has no fire in the period started before it and is counted from the period start; one still firing at the end is counted to the end and marked as open.
- Disk growth: usage of each mount at the start and end of the period, from the `disk:<mount>` series (up to 8 mounts).
- Containers that went down: alert fires for `docker:<name>` keys. Restart counts are not available to plugins, and the plugin does not ask for `docker.read`, so this is down events, not restarts.

Alert history returns at most 1000 events; if that limit is hit the report says the oldest alerts of the period are missing.

## Send now

The Digest page shows the last report and a **Send now** button (admin, written to the audit log). It sends a report for the same period ending now. It does not count as the scheduled report. If the host refuses it, for example with `notify rate limit: 6 per hour`, the page shows the error.

## Permissions

<!-- trinetra:permissions -->
- `metrics.read` (low): Reads metric history for availability and disk growth figures in the report.
- `alerts.read` (low): Reads alert history for the alert and incident counts in the report.
- `notify.send` (medium): Sends the finished report through your notification channels.
- `fleet.read` (low): Lists fleet nodes so the report can cover every server.
<!-- /trinetra:permissions -->
