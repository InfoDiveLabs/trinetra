# Permissions

A plugin can only do what its manifest requests and the operator approved. The core gives each plugin its own token whose method allowlist is exactly its granted permissions, and the sandbox is derived from the same list.

## Vocabulary (host_api 1)

| Permission | Consent line | Unlocks |
|---|---|---|
| `metrics.read` | can read this host's metrics and history | `Plugin.Snapshot`, `Plugin.Series` (`p.Snapshot()`, `p.Series()`) |
| `metrics.publish` | can add its own metrics to Trinetra's charts and history | `Plugin.PublishSeries` (`p.Publish`) |
| `alerts.read` | can see active and past alerts | `Plugin.ActiveAlerts` (`p.ActiveAlerts()`) |
| `alerts.raise` | can raise and resolve its own alerts through your notification channels | `Plugin.RaiseAlert`, `Plugin.ResolveAlert` |
| `docker.read` | can see your Docker containers and their resource use | `Plugin.Containers` (`p.Containers()`), container fields in `Snapshot` |
| `logs.read` | can read container logs, which may contain secrets | `Plugin.ContainerLogs` (`p.ContainerLogs()`, also needs `docker.read`) |
| `fleet.read` | can see the fleet's nodes and their status | `Plugin.FleetNodes` (`p.FleetNodes()`) |
| `net.outbound` | can make outbound network connections | Network access to other hosts |
| `net.listen` | can open a network port on this host | Binding a listener |
| `hw.gpu` | can read your graphics cards (GPU) for utilisation, memory and temperature | Read-write access to NVIDIA and DRM device nodes (`/dev/nvidia*`) |
| `alerts.deliver` | can receive the alerts sent to its channels, including their full text | Channel kinds in `contributes.channels`; the core calls `p.HandleDeliver` for each alert |
| `notify.send` | can send messages through your notification channels | `Plugin.Notify` (`p.Notify()`) |
| `logs.files` | can read these log files on this host, which may contain secrets | The host log files matching `log_files` (host_api 1.2) |
| `net.icmp` | can send ping (ICMP echo) requests to any address and look up host names | Ping through the host (host_api 1.2) |
| `resources.raise` | can use more memory, CPU or tasks than the default plugin limits | The `resources` limits, up to the admin's ceilings `plugins.max_memory`, `plugins.max_cpu` and `plugins.max_tasks` (host_api 1.2) |

`alerts.deliver` has no `Plugin.*` method: it lets the core call the plugin. The plugin receives the title and body of every alert routed to one of its channels, so grant it only to a plugin you trust with that text. It needs `net.outbound` as well to reach a chat service.

`notify.send` lets a plugin push a report (a digest, a summary) to every channel whose routing allows it. It is not an alert: it is not tracked as firing, cannot be acknowledged and never resolves. At most 6 per hour per plugin.

Calls that need no permission: `Plugin.Hello`, `Plugin.GetConfig`, `Plugin.WatchConfig`, `Plugin.ReportStatus`, `Plugin.Log`.

Refused names (a manifest asking for one fails validation with the reason):

| Name | Reason |
|---|---|
| `exec` | Not available to plugins; `commands.run` is the brokered form. |
| `docker.socket` | The Docker socket is root-equivalent; `docker.control` is the brokered form. |
| `files.read` | No general file reads; use `logs.files`, `logs.journal`, `certs.read`, `cron.read`, `auth.read` or `files.usage`. |
| `files.write` | Plugins cannot write host files. |
| `net.unix` | Plugins cannot open host unix sockets; use TCP on localhost with `net.outbound`. |
| `fleet.control` | A plugin acts only on the node it runs on. |
| `config.write` | Plugins cannot change Trinetra's configuration. |
| `plugins.manage` | Plugins cannot manage plugins. |

A call outside the grant fails with `method "<name>" not permitted for this token`. Request the smallest set you need: the `prometheus` plugin asks for `metrics.read`, `net.listen` and `fleet.read`, and nothing else.

Container series in the Prometheus export appear only on a host where the operator also granted `docker.read`; the exporter works without it.

## Host log files, ping and resources

These three permissions need host_api `^1.2`. None of them opens the sandbox: the daemon reads the files and sends the pings for the plugin, and the jail is the same in every tier.

### `logs.files`

`logs.files` needs `log_files`, one to eight absolute patterns such as `/var/log/nginx/*.log`. Each pattern is at most 200 bytes. The directory part is literal; only the file name may use `*`, and it needs at least three other characters, so `/var/log/*` is refused. The consent screen lists the exact patterns, and a later version that adds a pattern needs consent again.

The plugin lists and reads those files through the host: `p.LogFiles()` returns the matching files (path, size, mtime and an opaque id, at most 256, sorted by path), and `p.ReadLogFile` returns up to `max` bytes from an offset (default 64 KiB, at most 256 KiB; a negative offset counts from the end). A plugin cannot open `/var/log` itself in any tier. On systemd hosts the unit hides every log root.

What the host enforces on every call, whatever the pattern says:

- **Roots.** The pattern's directory must sit inside one of the admin's `plugins.log_roots` (default `/var/log`). An admin keeps logs elsewhere by adding a root (`sudo trinetra config set plugins.log_roots /var/log,/srv/app/logs`); a plugin cannot add one. A pattern outside the roots refuses the install, and the check runs again at every start. Roots may not hold or sit inside Trinetra's own state, runtime or binary directories, nor `/etc`, `/usr`, `/proc` and similar.
- **Deny list.** Directly in a root, names starting with `auth.log`, `secure`, `btmp`, `wtmp` or `sudo.log` and the files `lastlog`, `faillog` and `tallylog` are never served, and neither is anything under `audit/`, `journal/`, `private/`, `sudo-io/` or `sssd/`. A pattern whose directory is inside one of those directories is refused at install.
- **Granted scope.** The host checks the patterns you consented to, not the manifest on disk.
- **Plain files only.** The host opens by path on every call without following symbolic links, and refuses anything that is not a regular file or that has more than one hard link.
- **Limits.** 64 MiB of log data and 600 calls a minute per plugin, with 2 calls in flight. A call over a limit fails with `ErrRateLimited` or `ErrBusy`.

Rotation needs nothing from the host because access is by path. The SDK's `FollowLogFile` handles it for you (see [Authoring](authoring.md#host-log-files)). When a rate limit is hit, the follower waits with an exponential backoff, from its poll interval up to 30 seconds, and resets after the next success; it never gives up on a limit.

The daemon can only read what its own user can read. A refused open reads "Trinetra runs as `<user>` and cannot read `<path>`; add that user to the file's group", and `trinetra doctor` prints the log roots. Consent is a ceiling, not a promise.

### `net.icmp`

`net.icmp` lets the plugin ask the daemon to ping an address or host name with `p.Ping`. The plugin never holds a raw socket or `CAP_NET_RAW`, in any tier, so a plugin with `net.icmp` and no `net.outbound` still has no other network access.

| Limit | Value |
|---|---|
| Echoes per call (`count`) | 1 to 5, default 1 |
| Wait per echo (`timeout_ms`) | 100 to 5000, default 1000; `count` times `timeout_ms` at most 10 s |
| Spacing between echoes | 200 ms |
| Payload | 32 bytes chosen by the daemon |
| Per plugin | 600 echoes a minute, 8 calls in flight, 60 name lookups a minute |

Name lookups have a 2 second limit. `network` is `""`, `"ip4"` or `"ip6"`. The unspecified address, multicast addresses and `255.255.255.255` are refused. The daemon uses an unprivileged ICMP datagram socket and falls back to a raw socket only when it runs as root.

A daemon that is not root may be refused by the kernel: `Ping` then fails with "this host does not allow unprivileged ping; set net.ipv4.ping_group_range to include gid <n>", and `trinetra doctor` prints a `plugin ping:` line with the same hint (`datagram`, `raw (root)` or `unavailable: ...`). Trinetra never changes the sysctl itself.

Be clear about what you grant: this is a network permission. A plugin can send a trickle of data out through the targets it picks and the names it asks the daemon to resolve. The fixed payload and the rate limits narrow that channel, they do not close it. The consent line says "any address" and "look up host names" for that reason.

### `resources.raise`

`resources.raise` needs `resources`, for example `{"memory": "1G", "cpu": "200%", "tasks": 256}`. Every field is optional and a missing one stays at the default. `memory` is an integer with `M` or `G`, `cpu` an integer percentage where 100% is one core, `tasks` an integer. The defaults are 256M, 50% and 64 tasks; each stated value must be at least the default and one must exceed it.

The admin sets the ceilings: `plugins.max_memory` (default `1G`), `plugins.max_cpu` (default `200%`) and `plugins.max_tasks` (default `512`). A request above a ceiling refuses the install with a message such as "plugin wants memory 2G; this host allows at most 1G (plugins.max_memory)"; it is never clamped, because what runs must be what the consent screen showed. If an admin lowers a ceiling below an existing grant, the plugin stays stopped with a reason that starts "not started by host policy:"; the daemon tries it again when it restarts.

The limits become `MemoryMax`, `CPUQuota` and `TasksMax` under systemd and `memory.max`, `cpu.max` and `pids.max` in the plugin's cgroup in the namespace tiers. Where the host only has rlimits (the tier line says "(no cgroup limits)"), memory is an `RLIMIT_DATA` cap, the task limit applies per plugin in the root namespace tier, and CPU is not limited, with or without this permission.

## Risk tiers and the six rules

Every permission has a risk tier. The tier decides what consent asks for, not what the plugin can do.

| Tier | Meaning |
|---|---|
| low | Non-sensitive state. |
| medium | May expose secrets, hides information or costs I/O. |
| high | Changes host state. |
| critical | Can take the host down or runs a command chosen outside the sandbox. |

A permission exists only if all six rules hold:

1. **Known resource.** The daemon acts on something it collects or owns.
2. **Fixed verb.** The daemon runs a fixed command or a fixed read. No plugin string reaches a shell, a flag position, a path outside a granted root or a format template. Names are checked against the daemon's own inventory first.
3. **Scoped.** Every action permission has a scope. The consent screen prints it, the grant records it and the host enforces it. Widening it is a new consent.
4. **Bounded.** Each call has a rate limit, an in-flight limit, an output cap and a timeout.
5. **Cheap.** Parsing, scheduling and policy stay in the plugin. The daemon only brokers.
6. **Never root-equivalent.** No Docker socket, no shell, no exec into a container, no raw block device, no arbitrary file read or write, no arbitrary unix socket.

The permissions you can grant today and their tiers:

| Permission | Tier | Mode |
|---|---|---|
| `metrics.read` | low | read |
| `metrics.publish` | low | read |
| `alerts.read` | low | read |
| `docker.read` | low | read |
| `fleet.read` | low | read |
| `hw.gpu` | low | read |
| `net.icmp` | low | read |
| `alerts.raise` | medium | read |
| `logs.read` | medium | read |
| `net.outbound` | medium | read |
| `net.listen` | medium | read |
| `alerts.deliver` | medium | read |
| `notify.send` | medium | read |
| `logs.files` | medium | read |
| `resources.raise` | medium | read |

The host API also knows a larger set of names for reads and actions on the host (containers, services, processes, packages, storage, guests and others). They are not grantable yet: a manifest that lists one fails validation until the release that ships its broker. The framework below is what those permissions will use.

## Interactive and unattended

An action permission is interactive by default. The daemon honours a call only with a one-time ticket that the host mints for an admin's click. The plugin cannot make one.

Unattended use (auto-heal, schedules) is a flag in the plugin's `scope`, with its own consent line. A call with no ticket is accepted only when the grant has that flag. Unattended calls are capped at 6 per target per hour. Two permissions can never be unattended: `host.power` and `packages.upgrade`. `alerts.manage` and `status.manage` are unattended only.

The Mode of a permission is one of:

- `read`: no ticket.
- `interactive`: a ticket.
- `interactive or unattended`: a ticket, or the scope flag.
- `unattended`: no click; the plugin acts on its own.

## Tickets

A ticket binds the plugin, the permission, the verb, the target and the user. It is 128 random bits, valid for 10 seconds and spent by the first call that uses it. A call with a different verb or target is refused, so a "restart" click cannot be spent on "kill".

- The verb comes from the action's `verb` field in the manifest (see the [manifest reference](manifest-reference.md#actions)).
- The target is the container in the click's context, else the `target` parameter, else `host`.
- Unspent tickets are dropped when the plugin unregisters (disable, update, or the supervisor giving up on it). Otherwise they expire after 10 seconds.

The host mints a ticket only when all of these hold:

- the user is an admin;
- the action is mutating and the host-rendered confirmation was accepted;
- the grant covers the verb, and the target is one the admin picked for the plugin;
- for a critical permission: one fresh passkey assertion for this action, with a PIN or biometric, and the server name typed (`server.name`, else the hostname).

Each critical action uses its own assertion. The web consumes it once, so one tap cannot authorise two actions.

## Targets

For a permission that acts on named things (containers, compose projects, units, processes, guests, folders), the admin picks the targets when enabling the plugin. Nothing is selected by default. A target is a name, or a prefix with a trailing `*`. Where the permission allows them, two selectors stand in for names: `all` (every object of that kind, and it must stand alone) and `label` (only objects carrying the plugin-control label).

- Targets are the admin's choice, not part of what the manifest asks for. They are validated, recorded and audited, and they are not part of the consent digest.
- A target name may not exist yet. It is checked for grammar when you grant it and against the live inventory on every call.
- Refused as typed: `*`, `a*b`, a leading `-`, `../x`, spaces, and names over the length limit. Each refusal names the rule.
- `trinetra plugin scope <id> --containers a,b` changes the targets later. `--containers none` clears them. The other kinds have their own flags (`--projects`, `--units`, `--processes`, `--guests`, `--folders`).
- A fleet push keeps the child's own targets. A pushed update that adds a permission that takes targets arrives with none, so the plugin cannot act until the admin picks some on that host.

## Limits

| Limit | Value |
|---|---|
| Actions per plugin | 30 a minute |
| In flight per plugin | 2 |
| In flight per target | 1; a second call reports "already running on `<target>`" |
| Unattended calls per target | 6 an hour |
| Live tickets per plugin | 64 |
| Refused calls written to the audit log | 60 a minute per plugin, then one summary line |

## Protected targets

Some targets are refused whatever the grant says:

- units matching `ssh*`, `sshd*`, `systemd-*`, `dbus*`, `getty@*`, `serial-getty@*`, `user@*`, `NetworkManager*`, `networking*`, `wpa_supplicant*` and `trinetra*`;
- the processes `systemd`, `init`, `sshd`, `dbus-daemon`, `dbus-broker` and `trinetra*`;
- the container Trinetra runs in. If Trinetra runs in a container it cannot identify, container control is off;
- anything on the admin's deny list, `plugins.control_deny`. It holds target names (containers, units, guests and programs); a trailing `*` makes a prefix. See [Configuration keys](../handbook/15-plugins.md#configuration-keys).

## Jobs and probes

A **job** runs an action that outlives one request, such as a scrub or an image update. The call returns a job id and the plugin polls it, or gets a `job.done` event.

- 1 job per target and 4 per plugin.
- The last 16 KiB of output is kept. Finished jobs are kept for an hour, up to 32.

A **probe** is a read-only command or file compiled into the daemon. It takes no input from the plugin beyond an instance name the probe lists, and returns raw output. The plugin parses it. A new read is a reviewed table row, not a new parser in the daemon.

| Probe limit | Value |
|---|---|
| Output | 64 KiB by default; at most 1 MiB |
| Timeout | at most 20 seconds |
| Calls per plugin | 60 a minute, 2 in flight |

## Audit

Every action call writes a `plugin.action` line to the plugin audit log before it runs: who clicked (or `unattended`), the route (`web`, `fleet` or `plugin`), the permission, the verb, the target and the result. A refused call is written too, with the reason. If the line cannot be written, the action does not run.

A click relayed from a fleet master is honoured on the child and audited there with `via: fleet`.

## Consent

- Install does not enable. Enabling shows each permission with its consent line.
- Registry plugins (verified: `plugin.json` signed with Trinetra's release keys by both CI and a maintainer): the permissions are listed and confirmed once, grouped by tier.
- Community plugins (unverified): a risk warning first, then the operator acknowledges the risk. Administrators can turn unverified plugins off with the `plugins.allow_unverified` setting.
- Unverified plugins are capped at `high`. If one holds a high permission, the admin also types the plugin id (`--confirm-id <id>` on the CLI). A critical permission is registry-only unless the admin raises `plugins.unverified_max_risk`. Lowering the cap later refuses new consents only; a plugin already granted keeps its grant, and `trinetra doctor` lists any unverified plugin granted above the cap.
- `trinetra plugin info <id>` shows each permission with its tier, its scope and its targets.
- A fleet push of a plugin with a high or critical permission is refused by a child unless its own `plugins.accept_pushed_control` is `true`.
- An update that requests new permissions needs re-consent. Until then the plugin keeps running on its old grant.
- The consent screens (web, `plugin install`, `plugin enable`, `plugin push`) list each permission with its scope underneath: the exact `log_files` patterns for `logs.files`, and the requested memory, CPU and tasks next to the defaults for `resources.raise`. The grant records that scope and the host enforces it, never the manifest on disk. A scope that widens counts as a new permission: an update that adds a log pattern or asks for more of a resource needs consent again, even though the permission name is unchanged. A plugin that uses a capability from another plugin also shows what it uses (see [Capabilities](capabilities.md#consent)).
- On a fleet push each node applies its own `plugins.log_roots` and `plugins.max_*` ceilings. A node that refuses shows `failed` with the reason.
- Install, enable, consent, config changes and disable are written to the plugin audit log.

CLI: `trinetra plugin enable <id>` prompts; the web Integrations page shows the same list.

## Sandbox

Plugins run in the strongest isolation the host offers. The daemon probes it at every start (a real trial launch, not an assumption) and reports the result as the tier. Four tiers, strongest first:

| Tier | When | What a plugin gets |
|---|---|---|
| `systemd` | The daemon runs as root and a transient hardened unit starts | A systemd service with a dynamic user per plugin (below) |
| `namespaces-root` | Root, no usable systemd (containers, Alpine) | Trinetra's own launcher: new mount, PID, IPC, UTS and cgroup namespaces and a minimal root filesystem |
| `namespaces-user` | A non-root daemon on a kernel that allows unprivileged user namespaces | The same jail entered through a user namespace |
| `none` | Nothing above works | Plugins are installed but **not started**, unless the admin opts in |

A root daemon never uses the user namespace tier. `trinetra plugin list` shows an ISOLATION column, `trinetra plugin status <id>` an `isolation:` line, the Integrations pages "Isolation: ..." and `trinetra doctor` a `plugin isolation:` line. A tier whose cgroup limits are unavailable is labelled, for example `namespaces-root (no cgroup limits)`: limits then fall back to rlimits. If a start finds a weaker tier than the previous one, the daemon logs it, raises the info alert `plugins.isolation.weakened` and writes an audit entry; plugins still start if the tier meets the floor.

### Tier 1: systemd

Each plugin runs as its own process, as a systemd service with a dynamic user:

- No new privileges, read-only system, no home directory, private `/tmp`, empty capability set, system call filter `@system-service`.
- A private state directory (`TRINETRA_PLUGIN_DATA_DIR`) is the only writable location.
- The unit is bound to `trinetra.service`: stopping, restarting or crashing the daemon stops every plugin, and the daemon starts each one again with a fresh token. Each plugin has its own dynamic user (`trinetra-plugin-<id>`).
- Defaults: 256M memory, 50% of one CPU, 64 tasks (raised only by `resources.raise`).
- Without `net.outbound` or `net.listen` the plugin gets Unix sockets only and all IP traffic is denied. With either, IPv4 and IPv6 are allowed.
- Without `net.listen`, a plugin cannot bind or select a fixed port; it can still receive on a kernel-chosen ephemeral port. The daemon attaches filters it loads with `bpf(2)` (kernel 5.3 or later for the full set) to the unit's cgroup before the plugin starts (bind to a non-zero port, and `setsockopt(IP_LOCAL_PORT_RANGE)`, which would otherwise let a plugin pin the port a bind to 0 or a listen gets); a start fails if they cannot be attached. Binds to port 0 still work, so a plugin can send and receive on a port the kernel picks; that residual cannot be closed without a network namespace. Where the filter cannot be loaded, `SocketBindDeny=any` is the fallback, and the tier line says `no bind restriction` when systemd cannot enforce it.
- Every plugin in this tier can open only TCP and UDP inet sockets: no SCTP, MPTCP, UDP-Lite or ping sockets (the same rule tier 2 applies with seccomp).
- Every `plugins.log_roots` directory is hidden (`InaccessiblePaths`), so a direct open of `/var/log` fails. The host serves `logs.files` instead.
- With `hw.gpu` the unit sets `PrivateDevices=no` and `DevicePolicy=closed`, and allows only the NVIDIA and DRM device nodes (read-write) on top of the standard pseudo devices. Without it the plugin sees a private `/dev`.

### Tiers 2 and 3: namespace jail

The launcher re-executes `trinetra plugin-exec` and builds a minimal root on a tmpfs, then `pivot_root`s into it:

- Read-only: `/usr` and the library directories, certificate and resolver files, and the plugin's own binary. Read-write: only its data and run directories and a size-capped `/tmp` (64 MB). A fresh `/proc`, and a minimal `/dev`, with the NVIDIA and DRM nodes only for `hw.gpu`. No `/home`, `/root`, `/var`, Trinetra state or other plugins' directories. Log roots are never mounted.
- A separate network namespace unless the plugin holds `net.outbound` or `net.listen`, so a plugin without them has no network at all (it can still ping through the host with `net.icmp`). With either permission it shares the host network, the same as tier 1.
- A seccomp deny list (Landlock as well where the kernel has it): no `ptrace`, no `setsockopt(IP_LOCAL_PORT_RANGE)`, `bpf`, `mount`, `setns`, `unshare`, `io_uring`, module loading and similar, and only `AF_UNIX`, `AF_INET` and `AF_INET6` sockets.
- Without `net.listen`, tier 2 attaches the same bind filter to the plugin's cgroup before the process is born into it, so UDP binds to a fixed port are denied as well as TCP. A start that cannot attach it fails ("bind restriction could not be applied"). Tier 3 cannot load it (loading needs `CAP_BPF` and `CAP_NET_ADMIN`): Landlock denies TCP binds there, UDP binds stay open and the tier line says `no UDP bind restriction`.
- Resources go in a cgroup v2 group `trinetra-plugins/<id>` with swap disabled, removed on exit. To create it the daemon enables the `memory`, `cpu` and `pids` controllers in the `cgroup.subtree_control` of the cgroup root it sees. When that is the host's root cgroup (a privileged container that shares the host's cgroup namespace, for example), this enables those controllers host-wide. cgroup v2 refuses controllers for a cgroup that holds processes, so when the daemon runs directly in that root it first moves itself into a `trinetra-daemon` leaf next to `trinetra-plugins`. Without a writable cgroup the limits fall back to rlimits and the tier line says so.
- Tier 2 gives each plugin its own user and group id, allocated from 64900 to 65499 and kept in the plugin's record, so plugins cannot read each other's tokens or data. Tier 3 has no per-plugin host user; plugins are kept apart by the mount and PID namespaces instead.

### AppArmor and tier 3

Ubuntu 23.10 and later block unprivileged user namespaces unless the binary has an AppArmor profile. `sudo trinetra install` installs the profile when AppArmor restricts user namespaces. If you run the binary without `trinetra install` (a host without systemd, or CI), install the profile directly:

```
sudo trinetra apparmor-install            # profile for the running binary
sudo trinetra apparmor-install --force    # replace a profile attached to another path
```

It does nothing on hosts where AppArmor does not restrict user namespaces, needs root, refuses a binary that is not root-owned in a root-owned path that only root can write, and refuses to replace a profile attached to another path without `--force`. Without the profile such a host falls to tier `none`, and the reason says "run `sudo trinetra apparmor-install`".

### When no tier is available

With no tier, plugins stay installed but are not started. Their state shows `failed` with "not started: this host cannot isolate plugins" and the reasons the probe collected (for example "namespaces-user: ... (enable unprivileged user namespaces / AppArmor profile: run `sudo trinetra install`)"). `trinetra doctor` lists the same reasons. Fix the host, or opt in:

```
sudo trinetra config set plugins.allow_unisolated true
```

The opt-in is weak mode. A root daemon runs each plugin as the shared `trinetra-plugin` user with `no_new_privs`, an empty capability set and rlimits; a non-root daemon runs the plugin as itself. There is no filesystem, network or system call sandbox, and plugins share one user. Every start is written to the audit log (`plugin.unisolated`), a start that cannot be audited does not happen, and the Integrations pages and `doctor` show a standing warning. Plugins retry at the next daemon start after you change the setting or fix the host. `trinetra plugin dev` is unaffected.

A plugin that serves its own endpoint, like `/metrics`, does so on its own listener under `net.listen` and must do its own authentication. The browser never reaches a plugin through `trinetra-web`; only JSON slot and action calls pass through.
