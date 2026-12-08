# Authoring a plugin

This guide builds a plugin the way `plugins/prometheus` is built. That plugin serves `GET /metrics` in Prometheus text format; it is small enough to read in one sitting and touches every part of the SDK you will normally need: config, status, host reads, a validator, tests.

You need Go and a Trinetra checkout. Plugins are Go programs built on `pkg/pluginsdk` and use only the standard library plus modules the repository already depends on.

## 1. Layout

```
plugins/prometheus/
  plugin.json                  manifest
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

Because `settings.form` is rendered by the host from `config_schema`, this plugin needs no UI code at all. The three settings become a form, the bearer token is a write-only `secret`, and `listen` carries a `pattern` so bad values are rejected before they reach you.

## 3. The program

A plugin is a `main` package. `pluginsdk.New` returns a `Plugin`; you register handlers, then `Run` connects to the daemon and blocks until the context ends.

```go
func newPlugin() (*pluginsdk.Plugin, *exporter) {
    p := pluginsdk.New(pluginsdk.Options{Version: version})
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
| `Publish(ts, metrics)` | Add metrics to the store as `plugin.<id>.<name>`. | `metrics.publish` |
| `RaiseAlert`, `ResolveAlert` | Alerts through the core's routing. | `alerts.raise` |
| `Notify(title, body, severity)` | Send a one-off report through the notification channels. Severity is `info`, `warning` or `critical`; title at most 200 characters, body at most 16 KiB; 6 per hour. | `notify.send` |
| `HandleDeliver(kind, f)` | Deliver an alert to a channel kind declared in `contributes.channels`. Return an error to report a failed delivery. | `alerts.deliver` |

`Publish` takes plugin-local names matching `^[a-z0-9][a-z0-9_.-]{0,95}$`, at most 1000 per call, and the host keeps at most 200 distinct names per plugin. Names it refuses come back in the response's `Rejected` list; report them (status line, UI) rather than dropping data silently. A name stays counted once published, so prefer one series per thing you track.

`HandleDeliver` is called by the core with the channel's settings and the alert (`Key`, `Title`, `Body`, `Severity`, `Kind` of `fire`, `recover` or `test`, `Source`, `Node`, `Time`). It has 10 seconds and the body is at most 16 KiB. A returned error is shown on the channel and the core retries with backoff, like any other channel. A hung plugin is cut off at the deadline, and the other channels for the same alert are sent in parallel. In tests, `FakeHost.Deliver(kind, settings, alert)` makes the same call.

`Notify` sends the message as an alert of kind `report` with the key `plugin.<id>.report` and the source `plugin:<id>`. It goes through each channel's routing (minimum severity, include and exclude kinds, quiet hours) and is written to the alert history, but it is never an active alert. Past the limit it returns `notify rate limit: 6 per hour`. In tests, `FakeHost.Notified()` returns what the plugin sent.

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

Useful pieces of the fake host: `SetConfig` (pushes a change), `SetSnapshot`, `SetFleetNodes`, `Status`, `Logs`, `Published`, `Alerts`, `Resolved`, `Render`, `Invoke` and `Call` for raw core-to-plugin calls.

Test the pure parts directly. The exposition writer has a golden-output test, an escaping test and a NaN test, and none of them need a host. Also run `trinetra-registry check -dir .` so a manifest typo fails before install.

For a test against the real daemon path, build and install the plugin the way the user would. `internal/plugin/plugintest.BuildFrom` compiles a plugin directory, signs a throwaway manifest and returns a package that `internal/trinetra`'s end-to-end harness can install and enable; see `internal/trinetra/plugins_prometheus_e2e_test.go`.

```
go vet ./plugins/prometheus/ && go test ./plugins/prometheus/
```

## 5. Run it locally

```
make plugins PLUGINS=prometheus
trinetra plugin dev dist/plugins/prometheus
```

Dev mode runs an already built plugin against your daemon without a signature or sandbox and prints a `DEV MODE` warning; it needs `plugin.json` with hashes filled in and the binary at `bin/<os>-<arch>/trinetra-plugin-<id>` (or pass `--bin PATH`), which `make plugins PLUGINS=prometheus` produces in `dist/plugins/prometheus`. It asks you to allow each permission in `plugin.json` (answering no to any aborts) and needs an interactive terminal; the plugin gets only what you allowed. Rebuild and rerun after each edit. It is refused when the plugin is already installed or `plugins.allow_unverified` is off. Check state with `trinetra plugin status prometheus`, set values with `trinetra plugin set prometheus listen=0.0.0.0:9469`, and scrape it:

```
curl -s localhost:9469/metrics | head
```

The environment a plugin process receives is `TRINETRA_PLUGIN_ID`, `TRINETRA_PLUGIN_HOST_SOCKET`, `TRINETRA_PLUGIN_SOCKET`, `TRINETRA_PLUGIN_TOKEN_FILE` and `TRINETRA_PLUGIN_DATA_DIR`. The SDK reads them for you. `DATA_DIR` is the only place the sandbox lets you write.

## 6. Build and package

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

- Smallest permission set that works.
- Every host call and goroutine honors the context passed to `Run` or the handler, so shutdown is prompt.
- Secrets use `format: secret`; never log them.
- Defaults for every optional setting, so a fresh install runs.
- A status report on startup and whenever the plugin's health changes.
- Tests for the manifest, the config handling and one round trip through `pluginsdktest`.
