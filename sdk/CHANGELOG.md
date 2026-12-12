# SDK changelog

## v0.4.0

- host_api 1.5
- Slots `node.action`, `alert.action`, `error.action`, `container.column`, `service.column`, `process.column`, `node.column`, `alert.column`, `error.column`, `alert.section` and `dashboard.stat`, with `Slot.RowAction`, `Slot.RowColumn`, `Slot.Object` and `manifest.ColumnReadPerm`.
- `SlotDecl` fields `order`, `section`, `icon`, `action`, `states` and `align`, with `SlotDecl.ActionID` and `SlotDecl.SortOrder`. Each new slot and field needs host_api ^1.5.
- `manifest.Placements` lists the core-screen placements of a host_api 1.5 manifest.
- `manifest.EffectivePlacements` is the list consent covers: `Placements` from host_api 1.5, and below that the section and nav placements the manifest's slots already give it. `Slot.NeedsHostAPI15(section)` is true for `alert.section` and for `nav.page` under `monitor` or `settings`, which `Manifest.Validate` refuses below ^1.5.
- Protocol fields: `TableWidget.Cols`, `Cells` and `Layout` (a typed table, with `protocol.Column` and `protocol.Cell`), `Widget.Variant` (`compact`, `bare`) and `Widget.Group`, `RenderResult.State` (`unconfigured`), `TextWidget.Format` `code`, and `StatWidget.Href`.
- The rows wire: `protocol.CallRenderRows` and `RenderRowsTimeout`, `RowRef`, `RowsRequest` and `RowsResult`, with the limits `MaxHookRows` (500 rows a call), `MaxRowKey` (200 bytes) and `MaxRowCellText` (120 bytes), and `ValidRowKey` and `CheckRowsResult`.
- `SlotContext.Params`: a `nav.page` gets at most one page parameter (key `a-z0-9_`, value 1 to 128 printable bytes) from a `trinetra:page/<id>?<key>=<val>` link, an `alert.section` gets exactly `alert` (the alert's key), and every other slot gets none. `protocol.CheckSlotParams`, `ValidPageParam` and `HasBidiOrC1` apply the rule, and `pluginsdk.RefPageParam(slotID, key, val)` builds the link.
- `systemd.read` (tier low) and `proc.read` (tier medium) are grantable as read-only gates for service and process columns. They need host_api ^1.5 and open no host method.
- `(*pluginsdk.Plugin).HandleRows(slotID, f)` answers `RenderRows` for a column slot under `protocol.RenderRowsTimeout` (1 s); a slot with no handler answers no cells. `HandleSlotState` is `HandleSlot` that also returns a state such as `unconfigured`.
- Constructors `TypedTable`, `Col`, `TextCell`, `BadgeCell`, `MeterCell`, `EmptyCell`, `LinkCell`, `Code`, `Compact`, `Bare` and `Grouped`, and the references `RefSettings`, `RefPage` and `RefCore` (query values URL-encoded).
- `protocol.ParseRef`, `protocol.CoreRefKey` and `protocol.CoreRefNames` define the `trinetra:` references the host resolves (settings, `page/<id>`, `core/<page>` with at most one query key; an error id may not hold `/`). A raw space in a query value is accepted; the host re-encodes it.
- `pluginsdktest`: `FakeHost.RenderRows` applies the 1 s deadline (`ErrDeadline`) and `protocol.CheckRowsResult`. The fake checks link, `Cell.Href` and `StatWidget.Href` targets with `protocol.ParseRef` (and, once `SetManifest` is called, that a `page/<id>` is a declared nav.page).
- `protocol.CheckSeriesName(pluginID, name, v)` is the series rule the host applies to each published metric (pattern, no own-id prefix, finite value). `FakeHost` now applies it too, so a name the real host rejects is rejected in plugin tests.
- `plugincheck`: using a 1.5 SDK identifier below host_api ^1.5 is `sdk-api`. A declared column slot, or `alert.section`, counts as a use of its read permission. docs-check requires the six new `SlotDecl` fields.

## v0.3.0

- host_api 1.4
- `errors.read` is grantable (host_api 1.4, tier medium, read): "can read Trinetra's error reports from all components and fleet nodes, which may include host names and file paths; secrets are redacted on a best-effort basis".
- Host methods: `Plugin.ReportError` (`protocol.MethodReportError`, `protocol.ErrorReport`) sends an error or panic to the host's error journal and needs no permission. `Plugin.Errors` (`protocol.MethodErrors`, `protocol.ErrorsQuery`, `protocol.ErrorsResponse`, `protocol.ErrorGroup`, `protocol.ErrorEnv`) returns at most `protocol.MaxErrorGroups` (100) error groups without stacks, plus the host's Trinetra version, OS, architecture and isolation tier. `Plugin.Error` (`protocol.MethodError`, `protocol.ErrorRequest`, `protocol.ErrorDetail`, `protocol.ErrorOccurrence`) returns one group with its stack (at most `protocol.MaxErrorStack`, 16 KiB) and up to `protocol.MaxErrorOccurrences` (5) recent occurrences. Both need `errors.read`. Times are Unix seconds. On a fleet master, an occurrence from a child carries the child's own `err_id` as the field `origin_err_id` in `ErrorOccurrence.Fields`.
- Error limits: `protocol.MaxErrorMessage` (2048 bytes), `protocol.MaxErrorFields` (16), `protocol.ErrorReportsPerMinute` (60) and `protocol.ErrorReadsPerMinute` (120).
- `(*pluginsdk.Plugin).ReportError(err, fields)` sends a report in the background with a 2 s deadline. It never blocks or panics (a typed-nil `err` is reported by its type), a nil `err` does nothing, and the fields map is copied. At most 8 reports are in flight and 60 go out a minute; the number dropped travels as the field `reports_dropped` on the next report. A daemon older than host_api 1.4 refuses the report, and the SDK drops it.
- A handler panic is reported the same way as `panic: <value>`, with its stack cut to `protocol.MaxErrorStack`, the first frame outside the runtime and `pluginsdk`, and the field `call` (`RenderSlot`, `InvokeAction` and so on). The error the host gets back is unchanged.
- `(*pluginsdk.Plugin).JournalErrors(q)` and `JournalError(errID)` call `Plugin.Errors` and `Plugin.Error`. They need `errors.read`. They are not named `Errors` and `Error`, so `err.Error()` is never mistaken for a host call.
- The `link` widget (`protocol.WidgetLink`, `protocol.LinkWidget`, `protocol.Link`, re-exported as `pluginsdk.WidgetLink` and `pluginsdk.LinkWidget`) shows optional text and 1 to `protocol.MaxLinksPerWidget` (4) links that open in a new tab. A label is 1 to `protocol.MaxLinkLabel` (80) bytes and a URL at most `protocol.MaxLinkURL` (8192) bytes, starting with `https://`. The host also refuses IP hosts, user names or passwords in the URL, spaces, control characters and backslashes, bidi and C1 controls in labels and text, and URLs that carry something its secret redactor would remove. `pluginsdk.Link(title, text, links...)` builds one.
- `plugincheck`: a source calling `JournalErrors` or `JournalError` without `errors.read` is `perm-undeclared`; `ReportError`, `JournalErrors` and `JournalError` need host_api ^1.4 (`method-api`). `err.Error()` and other methods named `Error` or `Errors` are not host calls.
- `pluginsdktest`:
  - `FakeHost.ErrorReports`, `FakeHost.SetJournalErrors` and `FakeHost.RefuseMethod`, which answers `unknown method` as an older daemon does.
  - The fake refuses `Plugin.Errors` and `Plugin.Error` without `errors.read` with `ErrPermissionDenied`, as the host does. It filters by `Component` as the host does, matching the name and the names under it (`plugin` matches `plugin:<id>`), caps `Limit` at `protocol.MaxErrorGroups`, refuses an id that is not 12 hex characters with `invalid error id`, and answers an unknown id with `no error with id <x>`.
  - The fake's `Render` refuses a link widget with a bad count, label or URL shape.
- `manifest.ValidateValues` reports a `pattern` failure as `does not match the expected format: <description>`, or with the pattern when the property has no description, instead of `does not match the required pattern`.
- A host call made with a context (`Call`, `Ping`) keeps to the context's deadline during the connection handshake too.

## v0.2.1

- host_api 1.3
- `manifest.DescribeVerbs` names only the verbs the permission has, once each; given none of them, it names every verb.
- `manifest.ScopeDetails` drops verbs and flags the permission does not have, names its name rule refuses (and any past the rule's limit), and `unattended` where the permission cannot act unattended.
- `ContainerView.Labels` never holds a `com.docker.compose.project.*` key other than `com.docker.compose.project` itself (`config_files`, `working_dir` and `environment_file` name host paths).
- `ContainerView.Labels` always holds `trinetra.control` when the container has it; the other labels fill the remaining 31 places.
- `pluginsdktest` refuses an ungranted container or Compose project with the host's text: `<name> is not a container this plugin may control` or `<name> is not a Compose project this plugin may update`.

## v0.2.0

- host_api 1.3
- `protocol.ContainerView` gains `ID`, `Image`, `ImageID`, `Health`, `Restarts`, `StartedAt`, `ComposeProject` and `Labels`. `Labels` holds only keys starting `com.docker.compose.`, `trinetra.` or `org.opencontainers.image.`, at most 32 (the first in sorted order); keys over 128 bytes and keys or values with control characters are dropped; values are cut at 256 bytes on a rune boundary.
- Probe `docker.df` (`docker system df --format json`: per-type totals, size and reclaimable space, cached 60 s) needs `docker.read`.
- The `docker.read` consent line names images and health.
- `TableWidget.RowActions` and `TableWidget.RowTargets` give each table row up to `MaxRowActions` (4) action buttons and the target they act on, for at most `MaxActionRows` (200) rows. Each target is 1 to 200 bytes of printable ASCII; the host shows it next to every ticketed button.
- A form whose action is ticketed may not have a field named `target`: the host refuses the view.
- `docker.control` is grantable (host_api 1.3): `Plugin.ContainerAction` (`pluginsdk.Plugin.ContainerAction`, `protocol.ContainerActionRequest` and `ContainerActionResponse`) starts, stops, restarts, pauses, unpauses or kills (SIGKILL) a container by name. `stop` and `restart` return a job id; `timeout_s` is 0 to `protocol.MaxStopTimeoutS` (300), 0 meaning `DefaultStopTimeoutS` (10), and is refused on the other verbs. A success sends `protocol.EventContainerAction` (`container.action`) to `docker.read` holders.
- `manifest.DescribeVerbs` fills a description's `{verbs}` with the granted verbs ("start, stop and restart"); `Describe` names every verb of the permission.
- `pluginsdktest`: `SetContainerAction` and `ContainerActions`. Broker calls are re-checked per method (request shape: verb vocabulary, `timeout_s` bounds and container name; grant, verb, targets with labels from `SetContainers`, and a ticket minted for the same permission, verb and target or an unattended grant); `permission`, `verb` and `target` fields on other calls are no longer read.
- `docker.prune` is grantable (host_api 1.3): `Plugin.DockerPrune` (`pluginsdk.Plugin.DockerPrune(what, ticket)`, `protocol.DockerPruneRequest` and `DockerPruneResponse`) starts a job that prunes `dangling` images, the `build-cache`, or `unused` images (every image no container uses, created more than 24 hours ago). Volumes, containers, networks and `system prune` are never touched. One prune runs per host at a time; the job's `Result` is a `protocol.PruneResult` with `ReclaimedBytes` (0 when Docker's output gives no total) and its output keeps Docker's text. Consent shows the line `unused: including every image no container uses` when the scope has `unused`.
- `pluginsdktest`: `SetDockerPrune`. A prune is re-checked like the real broker: `what` is one of the three verbs and in the granted scope, and the ticket was minted for the same verb on the target `host`.
- `docker.update` is grantable (host_api 1.3): `Plugin.ComposeUpdate` (`pluginsdk.Plugin.ComposeUpdate(project, ticket)`, `protocol.ComposeUpdateRequest` and `ComposeUpdateResponse`) starts a job that runs `docker compose pull` and then `docker compose up -d --no-build` for a granted Compose project. The plugin sends only the project name; the compose files (at most 4, `.yml` or `.yaml`) and working directory come from the project's own container labels. The update is refused unless the working directory, the compose files, any `.env` beside them and every directory above them are owned by root or Trinetra and not writable by group or others (a sticky directory such as `/tmp` may be, above the project), and unless no compose file uses `include`, `extends`, `env_file`, `label_file`, `build` or `file` (secrets and configs), which would make Compose read files the check has not seen. YAML tags, an indented root, and a `security_opt` `seccomp` other than `unconfined` (or an `apparmor`, `label` or `credentialspec` value naming a file) are refused too, as is a project started with an env file other than `<working_dir>/.env`. A missing Compose plugin is refused before the ticket is spent. The check runs again before each step. An update holds the host, so it never runs beside a prune. A project with Trinetra's own container is refused, as is any update when Trinetra runs in a container it cannot identify. A success sends `protocol.EventContainerAction` with verb `update` and the project as target.
- `pluginsdktest`: `SetComposeUpdate`. An update is re-checked like the real broker: the project name has Compose's shape, is among the granted projects, and the ticket was minted for `update` on the same project.
- `plugincheck`: rule `provider-unattended` notes a plugin that provides a capability and holds a ticketed permission unattended. It is a warning in author mode and a note in registry output (`Finding.Note`, `Result.Notes`); it fails no mode.

## v0.1.1

- host_api 1.3
- `check --changed --list` prints the changed plugin ids, one per line, and runs no plugin code.
- `check --build-only` builds and hashes a plugin without running its tests, vet or the embedded-manifest run (`plugincheck.Options.BuildOnly`).
- `new` inside a registry regenerates `.github/CODEOWNERS` when `--maintainer` is given.
- `check` inside a registry rejects the placeholder maintainer `your-github-login`.
- The bump rule reads the base `.go-version` only when it compares digests, so a new plugin or a base without the file passes.
- `plugincheck.SDKRequire` refuses `go.mod` text it cannot read exactly.
- `check` reports `module-require` for any `go.mod` that `SDKRequire` refuses, such as a quoted module path, so `build-info` never refuses a plugin that passed `check`.
- `check` prints registry entry names with non-printable characters replaced by `?`.

## v0.1.0

- host_api 1.3
- First Trinetra release that serves it.
- `scripts/check-sdk-tag.sh` refuses a Trinetra release while `sdk/` has non-test Go or `go.mod` changes since the newest `sdk/v*` tag.
