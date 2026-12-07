# Contributing

`develop` is the integration branch and `main` is the release branch; open pull requests against `develop`.

## Checks

Every pull request to `develop` or `main`, and every push to `develop`, runs `.github/workflows/ci.yml` on GitHub-hosted runners:

- `gofmt -l internal cmd test` (must print nothing), `go vet ./...`, `go build ./...`
- `make cross`: the nine release binaries (linux amd64, arm64, arm)
- `go test -race -count=1 ./...`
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
