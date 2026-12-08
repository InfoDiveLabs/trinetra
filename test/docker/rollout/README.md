# Fleet staged-rollout Docker end-to-end test

`run.sh` proves the fleet staged rollout end to end with real binaries: a master
and four children, each a systemd-less host running the real `trinetra` daemon, a
real signed release served by a local release server, the real guarded
restart-and-health-check on every node, and the mock Telegram API.

```
make rollout-e2e         # or: bash test/docker/rollout/run.sh
```

Needs Docker with Compose v2+. About 15 minutes including a warm image build.
Containers, networks and volumes are removed on exit, pass or fail, and on
Ctrl-C. `KEEP_ON_FAIL=1` leaves them up after a failure.

It reuses the signed-update harness: the image comes from
`../update/Dockerfile`, with the release fixtures `../update/build-fixtures.sh`
bakes in (`0.5.0` the installed build, `0.5.1` good, `0.5.2` crashes on start,
`0.5.8` good) plus pre-signed beta pointers for each under `/releases/pointers/`
that the script copies over `channels/beta.json` to move the channel. The fake
`systemctl`, guard launcher and watchdog timer are described in
`../update/README.md`. Every binary is built with `-tags trinetra_testkeys`, so it
trusts the deterministic test keys, and the update loop (5s), health window (30s)
and rollout limits (soak 5s, node timeout 1m,
`TRINETRA_E2E_ROLLOUT_MIN_SOAK`, `TRINETRA_E2E_ROLLOUT_MIN_NODE_TIMEOUT`) are
shortened for this harness only.

## Topology (`compose.yml`)

| Service | Role |
|---|---|
| `relsrv` | fake GitHub API serving the signed releases; on the `upstream` network with the master only |
| `master` | fleet master, `update.source=github` pointed at `relsrv`, web UI enabled on 8088 |
| `child1` | tagged `canary`, `update.source=none` |
| `child2` | `update.source=none` |
| `child3` | `update.source=fleet` (reads the master's relayed pointer) |
| `child4` | emulates a build older than rollouts: `TRINETRA_E2E_NO_UPDATE_REPORT` makes it send no update report |
| `mocktg` | mock Telegram API |

The project, network and image names derive from `ROLLOUT_PROJECT` (default
`swrollout`), so a second run or another harness never shares them.

## Scenarios

1. **Bring-up**: all hosts install `0.5.0` with `--require-signed`; fleet init and
   join; the children cannot reach `relsrv`.
2. **Check**: `fleet rollout check` caches `0.5.1`; `status` shows each child's
   arch, channel and `accept`.
3. **Full rollout**: master, then canary, then batches, then complete. Every node
   except the old child4 ends on `0.5.1` in that order (from each node's commit
   time); exactly one "started" and one "complete" message reach mocktg; no
   node-down page; child4 is skipped as `unsupported`, not failed.
4. **Canary fails**: `0.5.2` crashes on start; the guard rolls child1 back; the
   rollout pauses; exactly one critical message is sent (the child's own
   rolled-back alert is folded into the rollout incident) after the child's local
   fallback timer has run out; child2 and child3 are never offered.
5. **Resume, retry and abort**: `resume` is refused while the canary is failed
   (the error names `child1` and the options, and `status` shows it); `retry
   child1` re-offers the release to it alone while the rollout stays paused, it
   crashes and rolls back again, child2 and child3 are never offered it and no
   second page is sent; `abort` closes the rollout.
6. **Auto mode**: the aborted `0.5.2` is not restarted; a newer pointer
   (`0.5.8`) starts an automatic rollout that completes; an operator pause on it
   can be resumed.
7. **Audit**: the master's audit log holds the create, start, offer, healthy,
   failed, pause, resume, abort and complete entries; a child's update audit names
   the `fleet:<rollout id>` actor.

Output is one `PASS <n> <name>` / `FAIL <n> <name>: <why>` line per scenario; a
failure dumps every host's daemon log, each child's guard log, update status and
offer record, the rollout status, the master audit log tail and mocktg's
messages.

## Capturing the web UI

Set `ROLLOUT_SHOT_CMD` to a command; it is run as `$ROLLOUT_SHOT_CMD <label>`
(with `ROLLOUT_WEB_URL` pointing at the master's published web port) during the
rollout (`in-progress`), once it is paused for the failure (`paused`, then `paused-blocked` after the refused resume and `paused-after-retry`) and when it
is complete (`complete`), so a browser script can screenshot `/fleet/updates`.
