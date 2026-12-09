# Authoring a plugin

This guide builds a plugin the way `plugins/prometheus` is built. That plugin serves `GET /metrics` in Prometheus text format; it is small enough to read in one sitting and touches every part of the SDK you will normally need: config, status, host reads, a validator, tests.

You need Go and a Trinetra checkout. Plugins are Go programs built on `pkg/pluginsdk` and use only the standard library plus modules the repository already depends on.

## 1. Layout

```
plugins/prometheus/
  plugin.json                  manifest (embedded into the binary)
  README.md                    settings, series and a generated Permissions block
  main.go                      wiring: SDK, config, validator
  server.go                    the HTTP listener and /metrics handler
  exposition.go                Prometheus text writer
  files/grafana-dashboard.json downloadable file declared in the manifest
  *_test.go
```

The directory name is the manifest `id`. To start from nothing, copy [`plugins/_template`](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/_template) from the registry repository.

## 2. The manifest

Declare what the plugin is, what it needs and what it shows. See the [manifest reference](manifest-reference.md) for every field.

```json
"permissions": ["metrics.read", "net.listen", "fleet.read"],
"config_schema": { "...": "listen, bearer_token, include_fleet" },
"contributes": { "slots": [{"slot": "settings.form", "id": "settings", "title": "Prometheus exporter", "min_role": "admin"}] }
```

A plugin that changes the host adds a `scope` with the verbs it needs and gives each button a `verb`. The admin picks the targets when enabling it. Ask for the fewest verbs; `trinetra plugin lint` warns about a manifest with more than 8 permissions or 2 critical ones. See [Permissions](permissions.md).

Because `settings.form` is rendered by the host from `config_schema`, this plugin needs no UI code at all. The three settings become a form, the bearer token is a write-only `secret`, and `listen` carries a `pattern` so bad values are rejected before they reach you.

## 3. The program

A plugin is a `main` package. `pluginsdk.New` returns a `Plugin`; you register handlers, then `Run` connects to the daemon and blocks until the context ends.

```go
//go:embed plugin.json
var manifestJSON []byte

func newPlugin() (*pluginsdk.Plugin, *exporter) {
    p := pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON})
    exp := newExporter(p, func(state, msg string) { _ = p.ReportStatus(state, msg) })
    p.HandleValidateConfig(validateListen)
    p.OnConfig(func(c pluginsdk.Config) { exp.apply(settingsFrom(c)) })
    return p, exp
}

func main() {
    ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
    defer stop()
    p, exp := newPlugin()
    defer exp.close()
    if err := p.Run(ctx); err != nil {
        log.Fatal(err)
    }
}
```

Returning the plugin from a constructor instead of building it inside `main` is what makes it testable.

### The embedded manifest

The plugin embeds its own `plugin.json`, and the SDK takes the id, version and `host_api` from it, so they are declared once. There are no `Version` or `HostAPI` options. At Hello the host compares them with the installed manifest and refuses the plugin on a mismatch, naming the field. Every other call is refused until Hello has succeeded. A plugin built with an older SDK sends no identity and is refused with "rebuild with pluginsdk from this release or newer".

`<binary> manifest` prints the embedded manifest (its identity form: no `binaries`, no signatures) and exits. The registry builds your binary and compares that output with the submitted `plugin.json`, so a binary cannot carry a different identity than the one that was reviewed.

### What the SDK gives you

| Call | Purpose | Permission |
|---|---|---|
| `OnConfig(f)` | Runs with the initial config and after every change. | none |
| `Config` accessors | `String`, `Int`, `Float`, `Bool`, `Duration`, `Strings`. Schema defaults are already applied. | none |
| `HandleValidateConfig(f)` | Extra validation before the host saves settings. | none |
| `ReportStatus(state, msg)` | `ok`, `degraded` or `error`, shown on the plugin's card. | none |
| `Logf(level, ...)` | Rate-limited log line to the host. | none |
| `HandleSlot`, `HandleAction`, `HandleEvent` | Answer UI, action and event calls. | none |
| `Snapshot()` | Live host metrics. | `metrics.read` |
| `Series(metric, from, to, res)` | Stored history for a metric. | `metrics.read` |
| `NodeSeries(node, metric, from, to, res)` | Stored history of a metric on another fleet node, from the master's replica. Fails on a non-master or an unknown node. | `metrics.read`, `fleet.read` |
| `AlertHistory(from, to, limit)` | Past alerts (the records the web history page shows), newest first, at most 1000. | `alerts.read` |
| `ActiveAlerts()` | Alerts active on this node. | `alerts.read` |
| `Containers()` | Docker containers with CPU and memory use. | `docker.read` |
| `ContainerLogs(name, lines)` | The last lines of a container's log. | `docker.read`, `logs.read` |
| `FleetNodes()` | Fleet roster on a master. | `fleet.read` |
| `Ping(PingRequest)` | Ping an address or name through the daemon; one round-trip time per echo in microseconds, -1 for a lost one. Limits in [permissions](permissions.md#neticmp). | `net.icmp` |
| `LogFiles()` | The host log files that match your granted `log_files` patterns. | `logs.files` |
| `ReadLogFile(ReadLogFileRequest)` | Read a window of a granted log file. | `logs.files` |
| `FollowLogFile(ctx, path, fn)` | Call `fn` with each new chunk of a log file, across rotation. | `logs.files` |
| `CapSeries(cap, pattern, from, to, res)` | Read a provider's series through a [capability](capabilities.md). | the contract's read permissions |
| `Call(ctx, cap, method, req, &resp)` | Call a service of a bound provider. | none (the bound requirement) |
| `Serve(cap, method, handler)` | Answer a capability method you provide. The handler gets the caller's plugin id. | none |
| `Publish(ts, metrics)` | Add metrics to the store as `plugin.<id>.<name>`. | `metrics.publish` |
| `RaiseAlert`, `ResolveAlert` | Alerts through the core's routing. | `alerts.raise` |
| `Notify(title, body, severity)` | Send a one-off report through the notification channels. Severity is `info`, `warning` or `critical`; title at most 200 characters, body at most 16 KiB; 6 per hour. | `notify.send` |
| `HandleDeliver(kind, f)` | Deliver an alert to a channel kind declared in `contributes.channels`. Return an error to report a failed delivery. | `alerts.deliver` |

`Publish` takes plugin-local names matching `^[a-z0-9][a-z0-9_.-]{0,95}$`, at most 1000 per call, and the host keeps at most 200 distinct names per plugin. Names it refuses come back in the response's `Rejected` list; report them (status line, UI) rather than dropping data silently. A name stays counted once published, so prefer one series per thing you track.

`HandleDeliver` is called by the core with the channel's settings and the alert (`Key`, `Title`, `Body`, `Severity`, `Kind` of `fire`, `recover` or `test`, `Source`, `Node`, `Time`). It has 10 seconds and the body is at most 16 KiB. A returned error is shown on the channel and the core retries with backoff, like any other channel. A hung plugin is cut off at the deadline, and the other channels for the same alert are sent in parallel. In tests, `FakeHost.Deliver(kind, settings, alert)` makes the same call.

`Notify` sends the message as an alert of kind `report` with the key `plugin.<id>.report` and the source `plugin:<id>`. It goes through each channel's routing (minimum severity, include and exclude kinds, quiet hours) and is written to the alert history, but it is never an active alert. Past the limit it returns `notify rate limit: 6 per hour`. In tests, `FakeHost.Notified()` returns what the plugin sent.

### Host log files

`logs.files` plugins read host logs through the daemon. Declare the patterns in `log_files`, then list and read:

```go
files, err := p.LogFiles() // pluginsdk.LogFilesResponse: Files ([]pluginsdk.LogFileInfo: Path, Size, ModTime, ID) and Truncated
```

`ReadLogFile` takes a `pluginsdk.ReadLogFileRequest` with `Path`, `Offset` and `Max` (default 64 KiB, at most 256 KiB; a negative offset counts from the end) and returns a `pluginsdk.ReadLogFileResponse` with `Data`, the `Offset` it starts at, the file's `Size` and `ID`, and `EOF`. To tail a file, use the follower instead of writing the rotation logic yourself:

```go
err := p.FollowLogFile(ctx, "/var/log/nginx/access.log", func(chunk []byte) error {
    return feed(chunk) // chunks arrive in order; return an error to stop
})
```

`FollowLogFile` starts at the current end of the file (`FollowLogFileWith` with `LogFollowOptions{FromStart: true}` starts at 0) and polls once a second. The rotation rules it applies, which you rely on when you read by hand:

- Every call is by path, and each file has an opaque `id`. If the id behind the path changes, the file was rotated by rename: the follower drains the old file under its rotated name when that name matches one of your patterns (`access.log*` covers `access.log.1`), then starts the new file at 0. A rotated file it cannot find or finish reading is reported to `OnGap` and the follow goes on.
- If the size falls below your offset and the id is the same, the file was truncated (`copytruncate`) and the follower restarts at 0. A truncated file that regrows past the old offset between two polls is not noticed.
- A missing file is waited for, not an error.
- Host rate limits are waited out with an exponential backoff (up to 30 seconds) instead of ending the follow.

Paths and patterns are fixed in the manifest so the consent screen can show them; they cannot come from settings at runtime. A path no pattern covers, or one the host denies (see [permissions](permissions.md#logsfiles)), fails the same way. Do not open `/var/log` directly: it is not visible in the sandbox, and `trinetra plugin lint` warns about it (`logfiles-direct`).

### Ping

`p.Ping` takes a `pluginsdk.PingRequest` with `Host`, `Network` (`""`, `"ip4"` or `"ip6"`), `Count` and `TimeoutMS` and returns a `pluginsdk.PingResponse` with `Addr`, `Sent`, `Received` and `RTTMicros`.

A plugin that needs only ping asks for `net.icmp` alone. Raw ICMP sockets do not work in the sandbox (`icmp-direct` warns).

Widget constructors (`Stat`, `Table`, `Timeseries`, ...) are covered in [Slots and widgets](slots-and-widgets.md). Every type a handler needs (`SlotRequest`, `Widget`, `ActionResult`, `DashboardView`, `Permission`, ...) is exported by `pkg/pluginsdk`, so a plugin in its own repository imports only `pkg/pluginsdk` and `pkg/pluginsdk/pluginsdktest`.

### Config changes

`OnConfig` is how the Prometheus plugin applies settings. `exporter.apply` keeps the listener when only the token or fleet flag changes and rebinds when `listen` changes, then reports `ok` with `serving on <addr>` or `error` with the reason. Settings arrive over a change stream, so no restart is needed.

### Reading from the host

The `/metrics` handler calls `p.Snapshot()` per scrape and turns the view into gauges. The exposition writer is a few dozen lines: `# HELP` and `# TYPE` per family, escaped label values (`\\`, `\"`, `\n`), `NaN` and `+Inf` spelled the way Prometheus expects. With `include_fleet` on, it also calls `p.FleetNodes()` and adds `trinetra_node_up{node,id}`.

A host call without the permission fails; handle the error. The exporter answers `503` if the snapshot is unavailable and serves host metrics alone if the fleet call fails.

### Serving your own port

A plugin that listens must hold `net.listen`, and must authenticate its own clients because the daemon does not sit in front of it. The exporter compares the bearer token in constant time (it hashes both sides first so the comparison length does not leak the secret's length).

## 4. Test it

Write the test first. `pkg/pluginsdk/pluginsdktest` is an in-memory fake of the host: it serves `Plugin.*`, enforces the permission allowlist you pass it, records what the plugin sends, and can call your slots and actions.

```go
h := pluginsdktest.New(t, "prometheus", manifest.Permissions, map[string]any{"listen": "127.0.0.1:0", "bearer_token": "tok"})
h.SetSnapshot(view)
p, exp := newPlugin()
t.Cleanup(exp.close)
h.Start(p)
// scrape exp.addr(), then assert on h.Status(), h.Published(), h.Alerts(), h.Render(...)
```

Useful pieces of the fake host: `SetConfig` (pushes a change), `SetSnapshot`, `SetFleetNodes`, `SetPing`, `SetLogFile`, `RotateLogFile`, `ThrottleLogFile`, `SetCapSeries`, `SetCapReply`, `CallServe`, `Status`, `Logs`, `Published`, `Alerts`, `Resolved`, `Render`, `Invoke` and `Call` for raw core-to-plugin calls.

Test the pure parts directly. The exposition writer has a golden-output test, an escaping test and a NaN test, and none of them need a host. Also run `trinetra plugin lint .` and `trinetra-registry check -dir .` so a manifest typo or a wrong permission fails before install.

For a test against the real daemon path, build and install the plugin the way the user would. `internal/plugin/plugintest.BuildFrom` compiles a plugin directory, signs a throwaway manifest and returns a package that `internal/trinetra`'s end-to-end harness can install and enable; see `internal/trinetra/plugins_prometheus_e2e_test.go`.

```
go vet ./plugins/prometheus/ && go test ./plugins/prometheus/
```

## 5. Lint it

```
trinetra plugin lint plugins/prometheus
trinetra plugin lint --fix plugins/prometheus     # write the README permissions block
trinetra plugin lint --registry plugins/prometheus
```

`lint` reads `plugin.json` and the plugin's Go source (standard library parser only; it never runs your code) and prints one `error:` or `warning:` line per finding, then `ok` when nothing is an error. The same rules run in three places: the host applies the hard ones when a package is installed, you run all of them locally, and the registry runs them with warnings counted as errors (`--registry` does the same on your machine).

| Rule | Meaning |
|---|---|
| `id`, `semver`, `host_api` | The id pattern, strict semver and a caret `host_api` range. |
| `config-title` | Every `config_schema` property needs a title and a description. |
| `perm-undeclared` | The source uses a host call whose permission is not declared (an error). `net/http` and `net` dialling count as `net.outbound`, listening as `net.listen`, `nvidia-smi` or `/dev/nvidia*` as `hw.gpu`. |
| `perm-unused` | A permission is declared but no code uses it (a warning locally, an error in the registry). `permission_reasons` explains a permission to the operator; it does not waive this. |
| `perm-api`, `method-api`, `channels-api` | A permission, host call or feature newer than your declared `host_api`. |
| `series-prefix` | A published name starts with `plugin.<id>.`; the host adds that prefix. |
| `logfiles-direct`, `icmp-direct` | Source opens `/var/log/...` or raw ICMP directly, neither of which works in the sandbox (warnings). |
| `logfiles-root`, `resources-ceiling` | A `log_files` pattern outside `/var/log`, or a `resources` request above the default ceilings. Warnings locally, because they install only where the admin allows them; errors in the registry. |
| `readme-perms` | The README's generated permissions block is missing or stale. `lint --fix` writes it from `permission_reasons`. |
| `cap-*` | The [capability rules](capabilities.md#lint). |

The registry also requires `publisher`, a `description` of at most 160 characters, an SPDX `license`, a `homepage` that links to the source, and a `permission_reasons` entry for every permission (`publisher`, `description`, `license`, `source`, `perm-reason`).

## 6. Run it locally

```
make plugins PLUGINS=prometheus
trinetra plugin dev dist/plugins/prometheus
```

Dev mode runs an already built plugin against your daemon without a signature or sandbox and prints a `DEV MODE` warning; it needs `plugin.json` with hashes filled in and the binary at `bin/<os>-<arch>/trinetra-plugin-<id>` (or pass `--bin PATH`), which `make plugins PLUGINS=prometheus` produces in `dist/plugins/prometheus`. It asks you to allow each permission in `plugin.json` (answering no to any aborts) and needs an interactive terminal; the plugin gets only what you allowed. Rebuild and rerun after each edit. It is refused when the plugin is already installed or `plugins.allow_unverified` is off. Check state with `trinetra plugin status prometheus`, set values with `trinetra plugin set prometheus listen=0.0.0.0:9469`, and scrape it:

```
curl -s localhost:9469/metrics | head
```

The environment a plugin process receives is `TRINETRA_PLUGIN_ID`, `TRINETRA_PLUGIN_HOST_SOCKET`, `TRINETRA_PLUGIN_SOCKET`, `TRINETRA_PLUGIN_TOKEN_FILE` and `TRINETRA_PLUGIN_DATA_DIR`. The SDK reads them for you. `DATA_DIR` is the only place the sandbox lets you write.

## 7. Build and package

```
make plugins
```

checks each manifest under `plugins/` and builds it for the host platform into `dist/plugins/<id>/` as `bin/<os>-<arch>/trinetra-plugin-<id>`, next to `plugin.json` (with its hashes filled in) and `files/`. Set `PLUGINS="uptime"` to build one plugin, or `PLUGIN_MATRIX=1` to build the Linux matrix (amd64, arm64, arm) instead. Verified packages carry two signatures over `plugin.json`, made with Trinetra's release keys: CI's (`plugin.json.ci.sig`) and a maintainer's (`plugin.json.maint.sig`). The registry's CI and maintainers add them when a plugin is merged; see the registry README. A maintainer signs a CI-signed draft with `trinetra-release cosign <id>-v<version> --key FILE` (the same command that co-signs Trinetra releases); with no target it lists the pending drafts of both repositories and signs the ones picked, and `cosign --pending` only lists them. `trinetra-release plugin-cosign --dir BUILD --key FILE` is the low-level offline form for a build directory on disk.

Install a package with `trinetra plugin install <file>` and enable it with `trinetra plugin enable <id>`, which shows the permission prompt.

### Trying a verified install locally

`make plugins` never signs. To install your plugin as *verified* on your own machine (to see the verified badge and the shorter consent flow), sign it with the deterministic test keys and run a daemon built to trust them:

```
make plugins SIGN=testkeys PLUGINS=uptime      # signs plugin.json, packages into dist/plugins/packages/
go build -tags trinetra_testkeys -o /tmp/trinetra ./cmd/trinetra
/tmp/trinetra plugin install dist/plugins/packages/uptime-0.1.0-linux-arm64.tgz   # "installed uptime 0.1.0 (verified)"
```

`SIGN=testkeys` builds `trinetra-registry` with `-tags trinetra_testkeys`, which adds `sign-testkeys -dir <build>` (writes `plugin.json.ci.sig` and `plugin.json.maint.sig` from the public test seeds) and then packages each platform. The command does not exist in a default `trinetra-registry`, and a default `trinetra` does not trust these keys, so the same package installs there as unverified. Test signatures cannot stand in for production ones. Never ship these packages.

### Sharing outside the registry

A plugin in its own repository imports only `pkg/pluginsdk` (and `pkg/pluginsdk/pluginsdktest` in tests). To hand someone a package without going through the registry:

```
mkdir -p build/bin/linux-amd64
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o build/bin/linux-amd64/trinetra-plugin-<id> .
cp plugin.json build/
trinetra-registry hash -dir build -manifest plugin.json
trinetra-registry package -dir build -os linux -arch amd64 -out <id>-<version>-linux-amd64.tgz -unsigned
```

Hosts install it as unverified: the operator sees a risk warning and confirms each permission, and nothing installs if `plugins.allow_unverified` is off. Submit it to the registry to have it signed by CI and a maintainer and listed as verified.

## Checklist

- `plugin.json` embedded with `go:embed` and passed as `Options.Manifest`.
- Smallest permission set that works, each with a `permission_reasons` entry.
- `trinetra plugin lint` clean, and the README permissions block generated with `--fix`.
- Every host call and goroutine honors the context passed to `Run` or the handler, so shutdown is prompt.
- Secrets use `format: secret`; never log them.
- Defaults for every optional setting, so a fresh install runs.
- A status report on startup and whenever the plugin's health changes.
- Tests for the manifest, the config handling and one round trip through `pluginsdktest`.
