# Signed self-update Docker end-to-end test

`run.sh` proves Trinetra's signed self-update path end to end: real
`trinetra`/`trinetra-release` binaries, real ed25519 signature verification,
a real (fake-GitHub-backed) network fetch, a real guarded restart-and-health-check,
and a real rollback -- against pre-built, pre-signed release fixtures rather
than the real GitHub API or the real (currently unset) production release
keys.

```
make update-e2e          # or: bash test/docker/update/run.sh
```

Needs Docker with Compose v2+. About 5 minutes including a warm image
build. The three cadences a real host waits on are shortened, in this
harness only: the self-update daemon loop ticks every 5s instead of every 5
minutes (`TRINETRA_E2E_UPDATE_LOOP_INTERVAL`), a pending update gets a 30s
health window instead of 90s (`TRINETRA_E2E_HEALTH_DEADLINE`), and the
emulated watchdog timer fires every 10s instead of every minute
(`TRINETRA_E2E_WATCHDOG_INTERVAL`, read only by `fake-timer.sh`). The first
two are read only by a `trinetra_testkeys` build (below); the guard's and
the loop's logic, and every scenario's assertions, are unchanged -- only how
long the harness sits waiting for them. Every wait is a bounded poll.
Containers, the network and volumes are removed
on exit, pass or fail.

## Why this needs its own build tag and its own fakes

Every binary in this harness is built with `-tags trinetra_testkeys`
(`internal/update/keys_testkeys.go`): `ProductionKeys()` then trusts the
deterministic `updatetest.TestKeySet()` (CI seed 1, maintainer seed 2, channel-pointer
seed 3) instead of this repo's real production keys, which start out empty
(`internal/update/keys.go`) until the real key ceremony
(docs/handbook/10-operations.md, "Release keys and releasing") has run. That
same build tag is also what gates the test-only environment hooks
(`internal/trinetra/update_e2e_hooks_testkeys.go`; a default build's own
`update_e2e_hooks.go` hard-codes them off, pinned by
`TestE2EHooksIgnoredInReleaseBuild`):

- `TRINETRA_E2E_GITHUB_BASE_URL` points `update.source=github` at `relsrv`
  (below) instead of the real GitHub API.
- `TRINETRA_E2E_RESTART_CMD` replaces the self-update guard's
  `systemctl restart trinetra`.
- `TRINETRA_E2E_GUARD_CMD` replaces `launchGuardUnit`'s
  `systemd-run --unit trinetra-update-guard ... <pinned guard> update guard`;
  the script gets the unit name and the pinned guard path as `$1`/`$2`.
- `TRINETRA_E2E_SWAP_PAUSE_FILE`, set only on one `apply` in scenario 9,
  freezes that apply right after its first binary rename so the harness can
  kill it mid-swap.
- `TRINETRA_E2E_UPDATE_LOOP_INTERVAL` and `TRINETRA_E2E_HEALTH_DEADLINE`
  (positive Go durations, set in the image) shorten the self-update loop's
  5-minute tick and the 90s health window; anything unparsable keeps the
  production value.

The host container has no real systemd at all. `/usr/local/bin/systemctl` is
a shell shim (`fake-systemctl.sh`) that `trinetra install` and `update apply`
drive for `daemon-reload`/`enable`/`restart`/`is-active`, and that emulates
the two units trinetra installs, like systemd does:

- `trinetra-update-watchdog.timer`: `enable --now` starts `fake-timer.sh`
  (once -- a flock marks it active), which runs the installed
  `trinetra-update-watchdog.service`'s `ExecStart` (the pinned guard with
  `update guard --if-pending`) right away, then `OnUnitActiveSec` (1 minute;
  `TRINETRA_E2E_WATCHDOG_INTERVAL`, 10s in this image, overrides it) after
  each run finishes, never overlapping.
- the transient `trinetra-update-guard` unit: `e2e-guard.sh` refuses a second
  start while one is active (a flock held for the guard's lifetime), like
  `systemd-run --unit` does.

Everything is `setsid`-detached so it survives the CLI process that started
it. The guard's own `update/guard.lock` is what keeps the launched guard and
the watchdog's guard from ever working on the same update at once.

## Topology (`compose.yml`, image from `Dockerfile`)

| Service | Role |
|---|---|
| `host` | runs the real `trinetra` CLI/daemon, no real systemd |
| `relsrv` | fake GitHub REST API (`relsrv/main.go`), serving `/releases` -- built at image time by `build-fixtures.sh` -- and requiring `Authorization: Bearer e2etoken` on every request |
| `mocktg` | mock Telegram API (`test/docker/mocktg`, shared with the other harnesses) |

Own compose project name (`swupdate`) and own network name (`swupdate_net`):
a name shared with another harness caused a real cross-harness test failure
before.

## Fixtures (`build-fixtures.sh`, run inside the image build)

| Release | Signed as | Used by |
|---|---|---|
| `v0.5.0` | good | scenario 1 (installed from `/releases/v0.5.0` as a local bundle) |
| `v0.5.1` | good | scenario 2 (the beta channel pointer names it) |
| `v0.5.2` | good signatures, but the core binary was built with `e2eCrashOnStart=1` (`internal/trinetra/update_e2e_hooks_testkeys.go`; a constant in release builds) and exits immediately instead of starting the daemon | scenarios 6 and 7 (rollback) |
| `v0.5.3-badci` | maintainer signature good, CI signature from an untrusted test key | scenario 3 |
| `v0.5.4-badmaint` | CI signature good, no `manifest.maint.sig` at all | scenario 4 |
| `v0.5.5-tampered` | good signatures over the original bytes, then one byte flipped in the binary afterwards | scenario 5 |
| `v0.5.6` | good | scenario 8 |
| `v0.5.7` | good | scenario 9 |
| `v0.5.8` | good | the rollout e2e (`../rollout/run.sh`) only |
| `channels/beta` | signed pointer naming `v0.5.1` | scenario 2 |
| `pointers/beta-<v>.json(.sig)` | signed beta pointers for `0.5.1`, `0.5.2`, `0.5.8`, each issued later than the last | the rollout e2e, which copies one over `channels/beta.json` |

Every "good" release's 9-file manifest (3 binaries x 3 linux architectures --
`cmd/trinetra-release manifest`'s exact requirement) is built by compiling
`trinetra`/`trinetra-ctl`/`trinetra-web` once for the image's native `GOARCH`
and copying that same binary to the other two architecture names: only the
native-arch file is ever actually installed or executed here.

## Scenarios

1. **Install `0.5.0` `--require-signed` from a signed bundle**: `trinetra install --require-signed`, run straight out of `/releases/v0.5.0`, verifies the bundle's manifest and both signatures, installs, raises the version floor, writes the pinned guard `/usr/local/lib/trinetra/guard/trinetra` and enables the update watchdog timer.
2. **Check and apply**: `trinetra update check` reports `0.5.1` available on the beta channel; `trinetra update apply` fetches, stages, smoke-tests, swaps in, and the guard confirms it healthy. Running and floor both become `0.5.1`, and mocktg eventually gets the `updated 0.5.0 → 0.5.1` notification.
3. **Bad CI signature**: `apply --version 0.5.3-badci` is refused before anything is staged; running stays `0.5.1`.
4. **Missing maintainer signature**: `apply --version 0.5.4-badmaint` is refused the same way.
5. **Tampered binary**: `apply --version 0.5.5-tampered` is refused on the SHA-256 mismatch during staging; the installed `/usr/local/bin/trinetra` is byte-for-byte unchanged.
6. **Crash-on-start rollback**: `apply --version 0.5.2` stages and swaps in cleanly (only `trinetra daemon` itself crashes, not `version --json`), but the guard's restarted daemon never comes up healthy, so it rolls back to `0.5.1` once the health window (30s here, 90s on a real host) runs out, marks `0.5.2` bad in `state.json`, and a critical "rolled back" alert reaches mocktg. A second `apply --version 0.5.2` without `--force` is refused.
7. **Guard killed while a crash-on-start build is pending** (the real-systemd rehearsal's failing scenario 10): `apply --version 0.5.2 --force`; once the new daemon has crashed, the guard is killed. Nothing started from the new build can recover, but the watchdog runs the pinned guard, which restarts, waits out the health window and rolls back to `0.5.1` with no manual step.
8. **Guard killed mid health-check**: `apply --version 0.5.6` stages and restarts the daemon onto it; the harness kills the guard before it can commit. With no restart or other help, the watchdog's next run resumes the health check and commits `0.5.6`.
9. **Apply killed mid-swap**: `apply --version 0.5.7` is paused right after its first binary rename (`TRINETRA_E2E_SWAP_PAUSE_FILE`) and SIGKILLed there. The pending update is recorded as `swapping`; once the dead apply's lock is gone, the watchdog restores the previous build (core binary byte-identical to `0.5.6` again), records a rollback naming the interrupted swap, and does not mark `0.5.7` bad -- a clean re-apply of `0.5.7` then commits.
10. **Downgrade refused**: `apply --version 0.5.0` is refused (floor is now well above `0.5.0`); running and floor are unchanged.
11. **No token leakage**: `trinetra config get` (both the full dump and the single `update.github_token` key) and `trinetra dump --metric cpu` never print the raw `e2etoken` value -- `update.github_token` is a secret key, always shown as `(set)`.
12. **Audit and steady state**: `/var/lib/trinetra/update/audit.jsonl` holds apply, commit and rollback entries (the guard's with actor `guard`), the watchdog timer is still active, and no guard is left running.

Output is one `PASS <n> <name>` / `FAIL <n> <name>: <why>` line per scenario;
the first failure exits non-zero after dumping the daemon, guard and
watchdog log tails, `trinetra update status --json`, the raw `state.json`, and mocktg's
recorded messages.
