# Proxmox

Proxmox VE (and optionally Proxmox Backup Server) for Trinetra: node, VM, container and storage status on a **Proxmox** page and dashboard panel, graphs, and alerts for stopped guests, offline nodes, full storage and failed or missing backups. It only reads; the API tokens need read-only roles.

Permissions:

- `net.outbound`: calls the Proxmox VE and Backup Server HTTPS APIs you configure.
- `metrics.publish`: records CPU, memory and storage series.
- `alerts.raise`: raises and resolves the alerts below.

## Setup

1. In Proxmox VE create an API token (Datacenter, Permissions, API Tokens) and untick "Privilege Separation", or give the token its own permissions. Grant the user or token the `PVEAuditor` role on `/`.
2. In Trinetra open the plugin settings and fill in:

| Setting | Meaning |
|---|---|
| `url` | `https://host:8006`, any cluster node. Leave empty to monitor only a Backup Server. |
| `token_id`, `token_secret` | `user@realm!name` and its secret. |
| `verify_tls` | Default on. Proxmox uses a self-signed certificate by default: paste its CA in `ca_pem`, or turn this off. |
| `ca_pem` | Optional PEM certificate to trust, for example `/etc/pve/pve-root-ca.pem`. Used for both servers. |
| `interval` | Poll interval, default 30s, minimum 10s. |
| `watch` | Optional vmids. Empty means every guest can raise a stopped alert; with vmids only those do, and they are always graphed. |
| `storage_full_pct` | Default 90. Warning at this level, critical from 97%. |
| `pbs_url`, `pbs_token_id`, `pbs_token_secret` | Optional Proxmox Backup Server (`https://host:8007`). The token needs the `DatastoreAudit` role on `/datastore` and the `Audit` role on `/system/tasks` (Sys.Audit): without the second, PBS lists only the token's own tasks and failed backups are not reported. Backups in namespaces are read with the same role on `/datastore/{store}/{ns}` with propagate; `/datastore/{store}` with propagate covers all of them. If the namespace listing is refused (HTTP 403), only the root namespace is checked and the plugin status says which permission (Datastore.Audit) is missing. At most 64 namespaces are checked across all datastores. |
| `backup_max_age` | Default 26h. A guest whose newest backup is older raises a stale alert. |

Tokens are sent only in the `Authorization` header and are never logged. Use `https` URLs; the plugin does not follow redirects, so a token is never sent to another host.

## Series

At most 192 series, under the host's limit of 200 per plugin:

- `vm.<vmid>.cpu_pct`, `vm.<vmid>.mem_pct` (running guests) and `vm.<vmid>.up` for up to 40 guests. The first 40 are the busiest by CPU plus any in `watch`. The set stays stable afterwards: a guest keeps its slot until it is deleted, so the host's series limit is not used up by CPU churn. The plugin status and the page say how many guests are covered.
- `node.<name>.cpu_pct`, `node.<name>.mem_pct` for up to 16 nodes.
- `storage.<node>.<id>.used_pct` for up to 40 storages. Shared storage is listed once.

Names are lower-cased and anything outside `a-z 0-9 _ . -` becomes `_`.

## Alerts

| Key | When | Severity |
|---|---|---|
| `vm.<vmid>.down` | A guest the plugin has seen running is now stopped. Guests already stopped when the plugin starts are ignored, as are templates and guests on an offline node. Resolves when it runs again or is deleted. A guest you stop on purpose also alerts. | critical |
| `node.<name>.offline` | The node's status is not online. | critical |
| `storage.<id>.full`, `storage.<node>.<id>.full` | Usage at or above `storage_full_pct` (shared storage uses the first form). | warning, critical from 97% |
| `backup.<datastore>.failed` | A backup task in the last `backup_max_age` ended with an error and no newer snapshot of that guest exists in the datastore. | warning |
| `backup.<vmid>.stale`, `backup.<ns>.<vmid>.stale` | The newest snapshot of a guest, across all datastores, is older than `backup_max_age`. Guests in a namespace are tracked per namespace (`<ns>` has `/` replaced by `_`). Guests that no longer exist in PVE are ignored. | warning |
| `pbs.<datastore>.unavailable` | PBS reports an error for the datastore or it is not mounted (a removable datastore). Its snapshots are not read, the panel shows `unavailable: <reason>` instead of a percentage, and the alert resolves when it recovers. | warning |

While an API call fails (bad token, HTTP 5xx, timeout, untrusted certificate) the plugin status turns `degraded` with the reason, the page shows the last good data with a note, and existing alerts are kept: an outage never resolves them.

## Page and panel

The Proxmox page shows notes (errors and limits), node status with CPU, memory and uptime, a guests table (running and busiest first, up to 500 rows), guest and node CPU graphs, storage sorted by use, and with a Backup Server: datastore usage, the 15 newest backups with their verify state (guests in a namespace are shown as `<ns>/<type>/<id>`), and failed backup tasks. The dashboard panel shows guests running, nodes online, fullest storage, backup problems as four compact tiles; the graphs stay on the Proxmox page.

## Build

```
make plugins PLUGINS=proxmox
PLUGIN_MATRIX=1 make plugins PLUGINS=proxmox
```

## Permissions

<!-- trinetra:permissions -->
- `net.outbound` (medium): Calls the Proxmox VE and Proxmox Backup Server HTTPS APIs.
- `metrics.publish` (low): Publishes node, guest, storage and backup readings as metric series.
- `alerts.raise` (medium): Raises alerts for stopped guests, offline nodes, full storage and failed or missing backups.
<!-- /trinetra:permissions -->
