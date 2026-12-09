# Noise

Noise reads the last 7 days of alert history and shows which alerts fire most, which flap, how fast they recover, and what would quiet them. It only suggests; it changes nothing.

Permissions:

- `alerts.read`: reads the alert history (fire and recover records) every 15 minutes.

Needs host API 1.1. No settings.

## What the page shows

One row per alert key, most fires first:

- **Fires**: fire records in the last 7 days. A second fire while the alert is already open is not counted.
- **Flapping**: yes when 4 fire and recover cycles fit inside any one hour (first fire to fourth recover).
- **Median time to recover**: over fires that recovered.
- **Recovered within 2 min**: share of recovered fires that recovered within 2 minutes.
- **State**: "still firing" when the last fire has no recover yet. Open fires are left out of the two recovery columns.
- **Suggestions**: sentences, see below.

Recover records with no fire in the window are ignored. Records of kind `report` (sent with notify.send) are not alerts and are excluded.

## Suggestions

- **Raise the threshold**: shown when an alert fired at least 4 times and either flaps, fired 10 or more times, or half or more of its fires recovered within 2 minutes. When the fire text has the form `cpu = 96.3 ≥ threshold 95.0` (the text built-in cpu, mem, swap, temp and disk alerts use), the suggested value is the 95th percentile of the values at fire time, rounded up, and the sentence names the setting (`thresholds.cpu_pct`, `thresholds.mem_pct`, `thresholds.swap_pct`, `thresholds.temp_c`, `thresholds.disk_pct`). Otherwise the sentence is generic.
- **Add a for-duration**: shown when at least 4 fires recovered and 60% or more did so within 2 minutes. Built-in alerts have no for-duration setting. For fleet rules the sentence tells you to add a `for 5m` clause (the rule grammar requires at least `1m`); for the uptime plugin it names `down_after_runs`.
- **Silence during HH:00–HH:00**: shown when an alert fired at least 5 times and 70% or more of the fires fall inside a window of at most 3 hours of local clock time. The window may wrap past midnight. Hours use the time zone of the machine the plugin runs on.

## Limits

The host returns at most 1000 events per call. The plugin pages backwards through the 7 days, up to 20 pages (20000 events). If that cap is hit, the page says so and shows how far back it reached, and the plugin status turns degraded. If the history cannot be read, the previous results stay on the page and the status is degraded.

## Build

```
make plugins PLUGINS=noise
```

## Permissions

<!-- trinetra:permissions -->
- `alerts.read` (low): Reads the last 7 days of alert history to find noisy and flapping alerts.
<!-- /trinetra:permissions -->
