# SDK changelog

## v0.2.0

- `TableWidget.RowActions` and `TableWidget.RowTargets` give each table row up to `MaxRowActions` (4) action buttons and the target they act on, for at most `MaxActionRows` (200) rows. Each target is 1 to 200 bytes of printable ASCII; the host shows it next to every ticketed button.
- A form whose action is ticketed may not have a field named `target`: the host refuses the view.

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
