# Assets

Per-server notes, costs and renewal dates for Trinetra, with renewal alerts and a cost total per currency.

Permissions:

- `fleet.read`: reads the fleet roster to show each item's state and version. On a node that is not a fleet master the roster is the node itself, so only an item named after this node gets a state.
- `alerts.raise`: raises and resolves the renewal alerts.

## Items

One per line in the `items` setting, at most 200:

```
<node-or-name> [cost=<number><currency>/<month|year>] [renews=YYYY-MM-DD] [provider="<text>"] [note="<text>"]
```

```
web-1        cost=12.50EUR/month renews=2027-03-01 provider="Hetzner Cloud" note="primary, eu-central"
backup-nas   cost=$40/year       renews=2027-01-15
"Office DNS" cost=120SEK/year    renews=2027-06-30
```

- The first word is a node name or id from the fleet, or any label for something that is not a node. It is matched to a node ignoring case. Quote it if it has spaces.
- `cost`: the amount and a currency, written either side of the amount (`12.50EUR`, `EUR12.50`, `$5`), then `/month` or `/year`. The currency is a three-letter code (any case, shown upper case) or one symbol. A year is shown as a twelfth per month.
- `renews`: a date. Quote values with spaces: `provider="Hetzner Cloud"`.
- Names must differ after lower-casing and replacing anything other than letters and digits with `-` (`web.1` and `web-1` clash), because the name is part of the alert key.

Currencies are never converted. The page totals each one separately, and `$` and `USD` are different currencies because `$` could mean several dollars. Write the code if you want them together.

## Alerts

`renewal.<name>.due` is raised as a warning when the renewal date is `warn_days` (default 14) or fewer days away, and stays raised while the date is in the past, so an unchanged old date keeps nagging until you update it. It resolves when you move the date out, remove the date or the item. Days are counted by calendar date in UTC and checked every hour.

## Page

The Assets page has a table of all items joined with the fleet (state and version are `-` when no node matches or the roster cannot be read, which the page says), the monthly and yearly cost per currency, and the renewals within 90 days or overdue, soonest first.

## Build

```
make plugins PLUGINS=assets
```

## Permissions

<!-- trinetra:permissions -->
- `fleet.read` (low): Lists fleet nodes so notes, costs and renewals can be matched to a server name.
- `alerts.raise` (medium): Raises a warning when a tracked renewal is due within the configured number of days.
<!-- /trinetra:permissions -->
