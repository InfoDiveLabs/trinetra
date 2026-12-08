# Correlate

When an alert fires, Correlate shows which local metrics and containers changed around that time, so the first question ("what else moved?") is answered on one page.

Permissions:

- `alerts.read`: polls the active alerts every 30 seconds to notice new ones.
- `metrics.read`: reads this host's series history and the dashboard snapshot (to list which series exist).
- `docker.read`: lists containers to follow their state changes and to include their CPU and memory series.

No settings.

## How a report is made

About 5 minutes after a new alert is first seen (so the 5 minutes after it exist), the plugin reads each local series at 1 minute resolution. For each one it compares the window from 30 minutes before to 5 minutes after the fire time with the 24 hours before that window, using the median and the median absolute deviation (robust z-score), so earlier spikes do not hide new ones. The peak deviation in the window is the score. The top 8 series with |z| of 3 or more are listed, with a chart.

Examined series: `cpu`, `mem`, `swap`, `load1`, `load5`, `load15`, `temp`, then `disk:<mount>`, `net:<iface>:rx|tx` and `docker:<container>:cpu|mem` (container stats need `collect.container_stats`). At most 60 series per report; the rest are listed as left out. At most 2 reports are built per minute; others wait.

Container events are state changes the plugin saw between its polls (started again, stopped, appeared, removed). They are kept in memory only, so after a plugin restart earlier events are not available.

Alerts already active when the plugin starts do not get a report. The last 50 reports are kept in `reports.json` in the plugin state directory.

## Build

```
make plugins PLUGINS=correlate
```
