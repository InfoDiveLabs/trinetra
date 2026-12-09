# SLO

Availability and latency objectives for Trinetra, with error budgets and multi-window burn-rate alerts.

Permissions:

- `metrics.read`: reads the history of the metric each objective watches.
- `metrics.publish`: records the budget and burn-rate series below.
- `alerts.raise`: raises and resolves the burn-rate alerts.

## Objectives

One per line in the `objectives` setting, at most 50:

```
<name> series=<metric> good="<op> <value>" target=<percent> window=<duration>
```

```
web  series=cpu good="< 90"  target=99 window=7d
mem  series=mem good="< 85"  target=99.5 window=30d
```

- `name`: lowercase letters, digits, `-` and `_`, up to 32. It appears in series and alert names.
- `series`: a core metric such as `cpu` or `mem`, or this plugin's own `plugin.slo.*` series. The host does not let a plugin read another plugin's series directly; to track an uptime check use `series=checks:<name>` (see below).
- `good`: an operator (`<`, `<=`, `>`, `>=`, `==`, `!=`) and a number. A sample is good when the comparison holds.
- `target`: percent of good samples, above 0 and below 100.
- `window`: 1h to 90d, written as `30d`, `12h`, `2w`.

## Uptime checks

`series=checks:<name>` tracks the check `<name>` through the optional `checks@1` capability, which the `uptime` plugin provides. Leave out `good=`: a run is good when `up == 1`.

```
api  series=checks:api target=99.9 window=30d
```

- Until a provider is bound, the objective shows `waiting for checks@1` and the other objectives keep running.
- Long windows are read in pieces. If the host reports a reply as too large or truncated, the window is split down to one-hour pieces; if even that fails the objective shows `error` rather than a figure computed on partial data.
- When the host keeps less history than `window`, the figures use what exists and the objective reads `collecting history` and the plugin stays healthy.
- It needs host API 1.2.

## How samples are judged

Each stored point is one sample. When the host serves a rolled-up point (older history), the point is good only if every sample in it is good: `<` and `<=` test its maximum, `>` and `>=` its minimum, `==` needs minimum and maximum equal to the value, `!=` needs the value outside that range. Rollups can therefore only make an objective look slightly worse, never better.

Gaps (no point, or a non-finite value) count as neither good nor bad. Time without data neither spends nor refunds budget, and a window with no data has no burn rate and cannot raise or resolve an alert. If a monitored host is down because nothing is collecting, make the objective watch a series that records the failure (a core series that is 0 or 1, say) rather than relying on missing data.

## Alerts

Burn rate is the bad fraction divided by the allowed bad fraction (`1 - target`). The thresholds are the multi-window values from the Google SRE workbook, chapter "Alerting on SLOs", which assume a 30-day budget:

| Alert | Fires when | Spends | Severity |
|---|---|---|---|
| `slo.<name>.fast_burn` | burn rate above 14.4 over both 1h and 5m | 2% of a 30d budget per hour | critical |
| `slo.<name>.slow_burn` | burn rate above 6 over both 6h and 30m | 5% of a 30d budget per 6h | warning |

Requiring the short window too makes an alert resolve soon after the problem stops. The thresholds do not change with `window`, so they stay the 30-day values for a 7d objective; only the budget shown and the remaining percentage follow `window`. Alerts resolve when the condition clears, and when an objective is removed.

## Series

Two per objective, published once a minute when there is data:

- `<name>.budget_remaining_pct` (full name `plugin.slo.<name>.budget_remaining_pct`): 100 means none spent, 0 is exhausted, below 0 is overspent.
- `<name>.burn_1h`: burn rate over the last hour.

The page lists every objective with its good percentage, budget left, burn rates and state, and charts the remaining budget.

## Build

```
make plugins PLUGINS=slo
```

## Permissions

<!-- trinetra:permissions -->
- `metrics.read` (low): Reads the metric history that each objective's good/bad test is evaluated on.
- `metrics.publish` (low): Publishes error-budget and burn-rate series.
- `alerts.raise` (medium): Raises an alert when an error budget burns too fast.
<!-- /trinetra:permissions -->
