# Correlate

When an alert fires, Correlate shows which local metrics and containers changed around that time, so the first question ("what else moved?") is answered on one page.

Permissions:

- `alerts.read`: polls the active alerts every 30 seconds to notice new ones.
- `metrics.read`: reads this host's series history and the dashboard snapshot (to list which series exist).
- `docker.read`: lists containers to follow their state changes and to include their CPU and memory series.
- `notify.send`: only used when the `notify` setting is on, to send the summary below.

## Settings

| Setting | Default | Meaning |
|---|---|---|
| `notify` | off | When a report is ready, send a short summary through your notification channels. |

## Notifications

With `notify` on, each finished report is sent as "What changed: <alert title>" with the alert's severity. The body lists the top movers (up to 5), the container events (up to 5) and a pointer to the Correlate page for charts.

The host allows 6 plugin messages per hour, so the plugin keeps below that itself: at most one message per minute, with reports that land together combined into one message ("What changed: 3 alerts (...)", highest severity), and at most 6 per hour, after which reports wait and go out combined once the hour allows. If the host still refuses (for example `notify rate limit: 6 per hour`), the report is kept on the page, the plugin status shows `notify: ...` as degraded until the next message goes through, and that message is not retried.

## How a report is made

About 5 minutes after a new alert is first seen (so the 5 minutes after it exist), the plugin reads each local series at 1 minute resolution. For each one it compares the window from 30 minutes before to 5 minutes after the fire time with the 24 hours before that window, using the median and the median absolute deviation (robust z-score), so earlier spikes do not hide new ones. The peak deviation in the window is the score. The top 8 series with |z| of 3 or more are listed, with a chart.

Examined series: `cpu`, `mem`, `swap`, `load1`, `load5`, `load15`, `temp`, then `disk:<mount>`, `net:<iface>:rx|tx` and `docker:<container>:cpu|mem` (container stats need `collect.container_stats`). At most 60 series per report; the rest are listed as left out. At most 2 reports are built per minute; others wait.

Container events are state changes the plugin saw between its polls (started again, stopped, appeared, removed). They are kept in memory only, so after a plugin restart earlier events are not available.

Alerts already active when the plugin starts do not get a report. The last 50 reports are kept in `reports.json` in the plugin state directory.

## Build

```
make plugins PLUGINS=correlate
```

## Permissions

<!-- trinetra:permissions -->
- `alerts.read` (low): Reads active alerts to find when one fired and which alert to explain.
- `metrics.read` (low): Reads metric history around an alert to find which series moved.
- `docker.read` (low): Reads container state and events around an alert to show what changed.
- `notify.send` (medium): Sends the top-movers report through your notification channels when notifications are enabled.
<!-- /trinetra:permissions -->
