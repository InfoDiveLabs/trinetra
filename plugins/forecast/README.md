# Forecast

Capacity forecasting for Trinetra: how many days until each disk, memory and ZFS pool is full, with an alert when one is filling up.

Permissions:

- `metrics.read`: reads the host's disk list and the 7-day history of `disk:<mount>`, `mem` and `zfs:<pool>:cap_pct`.
- `metrics.publish`: publishes `days_to_full` series.
- `alerts.raise`: raises and resolves the filling alerts.

## How it works

Every 15 minutes, and whenever settings change, the plugin reads the last 7 days of each series and averages them into hourly points. It then:

1. Drops everything before the last level drop of 5 points or more, so a cleanup does not hide a new trend.
2. Needs at least 48 hourly points after that. With fewer, the resource shows "not enough data" and raises nothing.
3. Fits the Theil-Sen slope (the median of all pairwise slopes), which one spike or dip does not move. Gaps in history are fine.
4. Projects days to 100% from the latest value.

Flat or shrinking usage (growth of 0.01 points per day or less) and projections beyond 10 years show "steady" and raise nothing. If the newest point is more than 6 hours old, the resource shows "no recent data" and its alert state is left as it was.

## Series and alerts

- `disk.<mount>.days_to_full`, `mem.days_to_full`, `zfs.<pool>.days_to_full`: published only while the resource is filling. Mount names are lowercased with other characters turned into `_` (`/` is `root`, `/var/lib` is `var_lib`); clashes get `_2`, `_3`.
- `<resource>.filling`, for example `disk.root.filling`: warning when days to full is at or below `warn_days`, critical at 3 days or less. It resolves once the projection is more than 10% past the warning limit, or when the trend flattens or the history is cleaned up.
- At most 100 resources are forecast (memory, then ZFS pools, then disks in mount order); the plugin status says when some are left out.

## Settings

| Setting | Default | |
|---|---|---|
| `warn_days` | 14 | Warn when full in fewer than this many days. |
| `zfs_pools` | none | Pool names to forecast. The pool must have a `zfs:<pool>:cap_pct` series in the host. |

## Build

```
make plugins PLUGINS=forecast
```

## Permissions

<!-- trinetra:permissions -->
- `metrics.read` (low): Reads disk, memory and ZFS pool usage history to fit a trend.
- `metrics.publish` (low): Publishes the days-until-full series for each resource.
- `alerts.raise` (medium): Raises an alert when a resource is projected to fill within the configured days.
<!-- /trinetra:permissions -->
