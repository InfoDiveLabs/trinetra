# Contributing

`develop` is the integration branch and `main` is the release branch; open pull requests against `develop`.

## Checks

Every pull request to `develop` or `main`, and every push to `develop`, runs `.github/workflows/ci.yml` on GitHub-hosted runners:

- `gofmt -l internal cmd test sdk` (must print nothing), `go vet ./...`, `go build ./...`
- `make cross`: the nine release binaries (linux amd64, arm64, arm)
- `go test -race -count=1 ./...`, with the registry's `main` checked out into `registry/` and `TRINETRA_REGISTRY_DIR` set, so `TestUptimePluginEndToEnd` and `TestPrometheusPluginEndToEnd` build those plugins against this checkout's SDK. Locally they skip unless `TRINETRA_REGISTRY_DIR` names a `trinetra-plugins` checkout; `scripts/test-all.sh` uses `./registry` when it exists (ignored by git).
- `scripts/test-all-signals.sh`: the Ctrl-C handling of the test runner (stub suites, no Docker)

This is the same set as `scripts/test-all.sh --quick` plus the cross-compile. The Docker suites need privileged containers and take about 18 minutes, so they are not run in CI; run them before merging anything that touches the daemon, fleet, migration or update paths:

```sh
make test-all                  # everything, Docker suites in parallel
make test-all ARGS=--quick     # no Docker
make test-all ARGS=--serial    # one Docker suite at a time (or --pair)
```

Output goes to `.test-results/<timestamp>/` (one log per stage plus `summary.txt`).

## Interrupting a run

Ctrl-C (or SIGTERM) on `scripts/test-all.sh` stops every running stage, lets each suite's own cleanup (`compose down -v`) finish, then exits 130. A second Ctrl-C kills the stages outright and may leave containers behind. `make test-scripts` (`scripts/test-all-signals.sh`) checks this with stub suites.

## Flake tracking

- Local: every stage of every `test-all.sh` run appends one tab-separated line (UTC time, git sha with `+dirty`, stage, PASS/FAIL, seconds, mode) to `~/.cache/trinetra/test-history.tsv` (`$XDG_CACHE_HOME` is honoured; override with `TESTALL_HISTORY`). Failure rate per stage:

  ```sh
  awk -F'\t' '{n[$3]++; if ($4=="FAIL") f[$3]++} END {for (s in n) print s, f[s]+0 "/" n[s]}' ~/.cache/trinetra/test-history.tsv
  ```

- CI: the `go-test-json` artifact of each run holds the full `go test -json` output (kept 30 days). Compare a failing run with earlier ones of the same commit to tell a flake from a regression.

## Changing the SDK

`sdk/` is its own Go module (`github.com/InfoDiveLabs/trinetra/sdk`), and registry plugins build against its tags. Its packages and versioning rules are in [`sdk/README.md`](sdk/README.md); plugin authoring is in the registry's [handbook](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/docs).

- **Tag before release.** A Trinetra release tag is refused (`scripts/check-sdk-tag.sh`) while non-test Go files or `sdk/go.mod` have changed since the newest `sdk/vX.Y.Z` tag, or while the root `go.mod` does not require that version. Tag the SDK, set the `require` line to the new version, then tag the release.
- **Deprecate, do not break.** To remove or change exported API, add the new form, tag, migrate the registry's plugins, and remove the old form in a later minor.
- **`plugins-compat`.** A pull request that touches `sdk/`, `internal/plugin*/`, `internal/registry/`, `internal/update/`, `cmd/trinetra-registry/`, `go.mod` or `go.sum`, plus a daily run, checks out the registry's `main` and runs `trinetra-plugin check --all --sdk-dir sdk` (each plugin's vet, tests and build against the SDK in the pull request), the registry's script tests, and `trinetra-registry catalog`. A red run names the registry plugin your change breaks; keep the old API until that plugin is migrated. `plugins-systemd / smoke` builds the registry's `uptime` and `prometheus` the same way and installs them under systemd.
- `sdk/` imports nothing from Trinetra outside `sdk/`, and `sdk/go.mod` has no `require` or `replace` lines (`scripts/check-sdk-module.sh`).
