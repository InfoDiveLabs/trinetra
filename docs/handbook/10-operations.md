# Operations

Once `trinetra` is installed and answering you over Telegram, it mostly
looks after itself. `Restart=always` brings it back after a crash, and
`WantedBy=multi-user.target` starts it at every boot. This chapter covers the
handful of things you will still do by hand over the life of the install:
watching the running service, upgrading the binary in place, removing it,
pulling old data forward from a legacy install, and working out what is wrong
when something looks off.

Everything here is designed to be safe to run on a live daemon. Nothing in this
chapter needs you to stop monitoring first.

## Day-to-day management

There is nothing special about how `trinetra` runs. It is an ordinary
systemd unit called `trinetra`, so every tool you already use for systemd
services works exactly as you would expect.

Check that it is up, see when it last restarted, and read its exit code:

```bash
systemctl status trinetra
```

Restart it (you will only need this after a `storage.*` config change, see
[Configuration](04-configuration.md), or a binary upgrade, since every other
setting hot-reloads over SIGHUP):

```bash
sudo systemctl restart trinetra
```

Read the logs. All of the daemon's output, both stdout and stderr, goes to the
journal, because the unit sets `StandardOutput=journal` and
`StandardError=journal`. There is no separate log file to hunt for:

```bash
journalctl -u trinetra          # full history
journalctl -u trinetra -f       # follow live
journalctl -u trinetra | grep "/start"   # find the one-time enrollment PIN
```

Note that you can run `trinetra` from anywhere on the box, not just from
wherever you left the downloaded binary. The install step copies the binary to
`/usr/local/bin/trinetra` and also drops a symlink at `/usr/bin/trinetra`.
That second path exists so `sudo trinetra ...` resolves on every distro (more
on why in the troubleshooting section below). So these both work regardless of
your current directory:

```bash
trinetra status                 # current snapshot, no root needed to read
sudo trinetra config get        # effective config
```

## Updating

The recommended way to upgrade is `trinetra update`: it fetches a release,
verifies it against two independent signatures, and only ever swaps it in
once a health check has confirmed the newly restarted daemon actually works
-- automatically rolling back otherwise. You do not stop the service, edit
the unit, or touch your config and history; all of that is preserved. See
[Configuration: Self-update settings](04-configuration.md#self-update-settings)
for the `update.*` keys that control where it looks and how often.

```bash
sudo trinetra update check              # is a newer release available?
sudo trinetra update apply              # fetch, verify, install, and guard it
trinetra update status                  # what's running, pending, and what happened last
sudo trinetra update rollback           # go back to the previously installed build
```

### What `apply` actually does

1. **Fetches** the target release: the configured channel's newest release
   (`update.source=github`, the default) or, with `--bundle DIR`, a release
   bundle already on disk -- a directory holding `manifest.json`,
   `manifest.ci.sig`, `manifest.maint.sig` and the binaries, exactly what a
   release's assets look like downloaded into one folder.
2. **Verifies both signatures** in the manifest against the release keys
   compiled into this binary (`trinetra update status --json`'s
   `keys_loaded`/`fingerprints` say whether any are loaded, and which): one
   from the CI pipeline that built the release, one from a maintainer who
   reviewed and co-signed it. Either signature missing, wrong, or not
   matching a trusted key refuses the update outright, before anything is
   staged.
3. **Checks policy**: the release's channel must be one yours accepts (a
   `stable` host takes only `stable` releases; a `beta` host takes `beta`
   and `stable` ones, so it moves on to each final release too), its version
   must not be lower than this host's floor (the highest version it has ever
   successfully run -- the floor never goes down, even across a rollback),
   and it must not be a version this host already tried and marked bad.
4. **Stages and re-verifies** every binary file's size and SHA-256 against
   the signed manifest as it downloads, then **smoke-tests** the staged core
   binary (`trinetra version --json`) before touching anything installed.
   If `/var/lib` is mounted `noexec` (or SELinux refuses to run files
   there), the smoke test runs a temporary copy from `/usr/local/lib/trinetra`
   instead, so that directory must stay executable.
5. **Swaps it in** atomically -- the same rename-based, live-file-safe,
   fsynced swap `install` uses. Before the first binary is replaced it keeps
   a copy of the current build in `update/previous/`, copies the binary
   doing the apply to the **pinned guard** path
   `/usr/local/lib/trinetra/guard/trinetra`, and records the pending update
   on disk, so a crash at any point of the swap is recoverable. It then
   launches a background **health guard** (a transient
   `trinetra-update-guard` unit running the pinned guard, never the new
   build): it restarts the daemon onto the new build and polls, for up to 90
   seconds, whether the unit is active, reports the expected version, and
   has produced a fresh sample.
   - **Healthy**: the guard raises the floor to the new version and clears
     the pending marker. Nothing else to do.
   - **Not healthy in time**: the guard restores the previous build,
     restarts onto it, marks the failed version bad (a plain re-`apply` of it
     is then refused; `--force` overrides that), and sends a critical alert.
     Your data, config, and the floor are untouched.
   - **Not healthy in time, and restoring the previous build also fails**
     (e.g. a write error): the pending update is kept, not cleared, so the
     update watchdog retries the restore every minute until it succeeds;
     nothing is marked bad yet and a critical alert fires once (`trinetra
     update status` shows the failure under `pending`). Once a retry
     restores successfully, it proceeds exactly like an ordinary rollback
     above.

#### The update watchdog

`install` also sets up a small persistent safety net:
`trinetra-update-watchdog.timer` fires 2 minutes after boot and then every
minute, running `trinetra-update-watchdog.service`, a oneshot that executes
the pinned guard with `update guard --if-pending`. When nothing is pending,
or a guard is already at work (it holds `update/guard.lock`), it exits at
once and does nothing. Otherwise it finishes the job:

- a guard that was killed, or a host that rebooted or lost power inside the
  90-second window: it restarts onto the pending build and runs the health
  check again (commit if healthy, roll back if not);
- an `apply` that died half-way through the swap (the pending update is
  recorded as `swapping` and no apply holds `update/apply.lock` any more):
  it restores the previous build and restarts onto it;
- a `rollback` whose restore was interrupted: it finishes the restore and
  confirms it through the same health check;
- a forward update whose health-gate rollback could not restore the
  previous build: it retries the restore; the pending update stays until a
  retry succeeds (see above).

Because the watchdog runs the pinned guard, recovery never depends on the new
build being able to start -- a release whose daemon exits at once is rolled
back even if its guard was killed. `update apply` re-creates the timer if it
is missing before it swaps anything. Check it with:

```bash
systemctl status trinetra-update-watchdog.timer
journalctl -u trinetra-update-watchdog -u 'trinetra-update-guard*'
```

Only one apply, rollback or `install` runs at a time on a host
(`update/apply.lock`); a second one -- from the CLI, the web UI or another
shell -- is refused with "an update is already in progress". `install` also
refuses while an update is pending: wait until `trinetra update status`
shows it confirmed or rolled back.

Apply and rollback starts, and the guard's commit or rollback, are recorded
in `/var/lib/trinetra/update/audit.jsonl` (or, on a fleet master, in the
fleet audit log) with who asked: `cli:<user>`, `socket` (web UI or
`trinetra-ctl`) or `guard`.

`update apply --version X.Y.Z` installs an exact version instead of the
channel's latest (still gated by the floor and the release's own minimum
upgrade version); `--channel beta` tries the beta channel for this one apply
without changing `update.channel`; `--force` retries a version this host
previously marked bad.

The daemon also checks the configured channel on its own, every
`update.check_interval` (default 24h), and alerts when a new version becomes
available (only one this host would accept: right channel, above the floor,
not marked bad) and when a background `apply` (yours, or a scripted one)
commits or rolls back -- so `update check` is for "right now", not something
you need to run on a timer yourself. `trinetra update status` shows when the
last successful check ran, and the Telegram `/version` command replies with
the running version plus "update available: X" when there is one.

It also warns when the channel looks **frozen** -- the signal that someone
may be withholding updates -- but only once this host has verified a signed
channel pointer at least once; freeze detection has nothing to compare
against before that. Once it has: the warning fires at once if the signed
channel pointer has expired or is missing (including a pointer this host
used to see going missing later, e.g. `update.github_token` is removed from
a private repo), and otherwise once the newest pointer it has seen is more
than 14 days old, whatever the reason. A plain network outage alone does not
warn until those 14 days have passed. The warning is sent once per episode
and resets when a fresh pointer arrives.

Before the first pointer ever verifies -- a fresh install still pointed at
`update.source=github` with a private release repo and no
`update.github_token`, say -- a failing check is logged once per distinct
cause instead of warning, and `trinetra update status` shows it as the
check error, so an unconfigured host is diagnosable without paging anyone.

### Updating in a fleet

On a fleet master, `update apply` still updates only the host you run it on. To
update the whole fleet in stages, with a canary, soak time, a maintenance window
and an automatic stop on failure, use `trinetra fleet rollout` on the master
instead:

```bash
trinetra fleet rollout check     # fetch and cache the newest release
trinetra fleet rollout start     # master, then canary, then batches
trinetra fleet rollout status
```

Each child still verifies the release itself and updates through the same
guarded `update apply` path, so everything above (the pinned guard, the
watchdog, the health window, automatic rollback and `update/audit.jsonl`) holds
per node. A child's install is recorded with the actor `fleet:<rollout id>`.
Rollouts default to `manual`, so nothing updates until you start one; `auto`
mode, the maintenance window, pins and holds are described in [Fleet mode:
Rolling out updates](13-fleet.md#rolling-out-updates). A child whose update
rolled back pauses the rollout and raises one incident; roll a committed node
back with `trinetra update rollback` on that node.

A master with rollouts on also words its "update available" message as "start a
fleet rollout: trinetra fleet rollout start" instead of suggesting `update
apply`. A child can use `update.source=fleet` to learn about releases from the
master rather than GitHub, and `update.fleet_rollout=refuse` to opt out of
offers.

### Coming from an unsigned/manual binary

If you would rather not rely on `update.source=github` -- an air-gapped host,
or a release you built yourself -- download or build the three binaries plus
`manifest.json`/`manifest.ci.sig`/`manifest.maint.sig` into one directory and
point `apply` at it:

```bash
sudo trinetra update apply --bundle /tmp/trinetra-0.6.0
```

This runs the exact same verify/stage/smoke-test/swap/guard pipeline as a
network `apply`; only where the bytes came from differs. `trinetra install`
(no `update` prefix) remains the lower-level, unguarded path -- an atomic
binary swap plus a plain `systemctl restart`, no health check or automatic
rollback -- used for the very first install and for the one-time
`serverwatch` migration described below; add `--require-signed` to make it
refuse an unsigned bundle the same way `update apply` always does (see
[Installation: verify what you downloaded](03-installation.md#option-a-prebuilt-release-asset)).

Coming from a `serverwatch` install for the first time is a different,
one-time path — the same `install` command detects it and migrates config,
state, and fleet identity into the new `trinetra` paths automatically. See
[Upgrading from a serverwatch install](03-installation.md#upgrading-from-a-serverwatch-install).

## Uninstalling

To remove the service cleanly:

```bash
sudo trinetra uninstall
```

This disables and stops the unit (`systemctl disable --now trinetra`),
removes `/etc/systemd/system/trinetra.service`, disables and removes the
update watchdog timer and service and the pinned guard under
`/usr/local/lib/trinetra/guard`, reloads systemd, and deletes the
`/usr/bin/trinetra` symlink. It removes that symlink only when it is
still the one `install` created pointing back into `/usr/local/bin`, so it will
never delete a real distro-provided binary that happened to share the name.

By default `uninstall` leaves your data and configuration in place, so you can
reinstall later and pick up where you left off. Everything under
`/var/lib/trinetra` (status, time-series history, downtime events) and the
config at `/etc/trinetra/config.json` stays put.

To wipe those too, add `--purge`:

```bash
sudo trinetra uninstall --purge
```

That additionally deletes the entire state directory and the config file,
secrets included. Use it when you are done with the host for good.

## Migrating legacy data

Older, pre-storage-epic versions of `trinetra` wrote their history as
per-day JSONL files (`samples/YYYY-MM-DD.jsonl`) plus a `downtime.jsonl` log,
rather than the compact time-series store under `ts/`. If you are upgrading from
one of those, a one-time import pulls that old history into the new store so
your graphs and downtime reports stay continuous across the upgrade:

```bash
sudo trinetra migrate
```

This reads every legacy sample and downtime record, appends them into the
configured time-series store using the same metric keys the live daemon uses,
downsamples the result, and then archives the old files by renaming them to a
`*.migrated` sibling. It never deletes the originals, so the archive is an audit
trail you can remove yourself later if you want.

The command is idempotent. After a successful import it drops a `.migrated`
marker file in the state directory, and a second run sees that marker and does
nothing:

```
already migrated at 2026-07-31T10:04:11Z; nothing to do (use --force to re-import)
```

That makes it safe to leave in an upgrade script that might run more than once.
Running it on a fresh install with no legacy files present is also harmless: it
reports `nothing to migrate` and leaves no marker, so it stays re-runnable if
legacy data appears later. If you ever genuinely need to import again, force
past the marker:

```bash
sudo trinetra migrate --force
```

## Release keys and releasing (maintainers only)

This section is for whoever cuts trinetra releases, not for operators
running it. Every release ships a `manifest.json` naming its files' exact
sizes and SHA-256 hashes, plus two detached signatures over that manifest --
one from CI (automatic), one from a maintainer (a deliberate human step) --
which is what `trinetra update`/`install --require-signed` verify before
trusting anything. See [internal/update](../../internal/update) for the
verification code, [cmd/trinetra-release](../../cmd/trinetra-release) for
the tooling below, and [Security](14-security.md) for the trust model, the
published public keys and what each key's compromise would give an attacker.

### One-time key ceremony

Three ed25519 key pairs, each a distinct role:

```bash
trinetra-release keygen --role ci      --out ci.key       # seed file, paste into a secret
trinetra-release keygen --role pointer --out pointer.key  # seed file, paste into a secret
trinetra-release keygen --role maint   --out maint.key    # passphrase-encrypted; keep this one offline
```

`keygen` prints each key's public half and fingerprint; the private halves
never touch stdout. `--role ci` and `--role pointer` write a plain base64
seed, meant to live only as a GitHub Actions secret; `--role maint` prompts
for a passphrase and writes a scrypt+XChaCha20-Poly1305-encrypted envelope,
meant to live on a maintainer's own machine, never in CI.

Each role has a **current** and a **next** key, so the ceremony makes six
key pairs (run `keygen` twice per role). Wire the six public keys into this
repo's `internal/update/keys.go` (`productionKeyB64`, current first). A build
with no keys fails closed with "no release keys compiled in", by design. The
production keys are in place (see
[Security: The published release keys](14-security.md#the-published-release-keys));
`go run ./cmd/trinetra-release fingerprints` prints their fingerprints. Only
the **current** CI and pointer seeds go into GitHub; the next seeds are not
stored there until a rotation needs them.

The two seeds live in two GitHub Actions **environments**, each limited in
what may deploy to it:

| Environment | Deployment restricted to | Secret | Used by |
| --- | --- | --- | --- |
| `release` | tags matching `v*` | `TRINETRA_CI_SIGNING_KEY` (the current ci key's seed) | `.github/workflows/release.yml`, on every `vX.Y.Z` tag push: builds, embeds the production keys (`scripts/release-check-keys.sh` fails the build if they are missing or still the test keys), signs the manifest, and opens a draft release |
| `channels` | the `main` branch | `TRINETRA_POINTER_SIGNING_KEY` (the current pointer key's seed) | `.github/workflows/channels.yml`, weekly and on every publish: signs `stable.json`/`beta.json`, the pointers `trinetra update check` reads |

Neither environment has a required reviewer while the repository is private
(GitHub does not offer environment reviewers for it on the current plan), so
the maintainer's offline co-signature in step 2 below is the human approval
gate. Add the maintainer as a required reviewer on `release` when the
repository goes public. The deployment restrictions already mean a run from
any other ref -- a feature branch, or a `workflow_dispatch` from one -- can
never reach either signing key.

For the same private-repo-plan reason, `release.yml`'s
`actions/attest-build-provenance` step (build-provenance attestations) is
conditioned on the repo being public and is skipped, not failed, until then.
Both the required-reviewer gate above and build-provenance attestations turn
on at the same launch moment, when the repository goes public -- see
[Security: Honest limits](14-security.md#honest-limits).

### Publishing a release

1. Push a tag `vX.Y.Z` (or `vX.Y.Z-beta.N` for a beta prerelease).
   `release.yml` builds the linux release matrix, generates and CI-signs
   `manifest.json`, and opens a **draft** GitHub release -- unpublished, so
   nothing downloads it yet.
2. A maintainer reviews the draft and co-signs it:

   ```bash
   trinetra-release cosign vX.Y.Z --key maint.key --rebuild
   ```

   `--rebuild` compiles the nine linux binaries locally from the tag with the
   pinned Go toolchain and the exact release flags, and refuses to sign unless
   every hash equals the manifest (see
   [Security: Reproducible rebuild check](14-security.md#reproducible-rebuild-check)).
   Always use it; run `trinetra-release` from a checkout you trust.

   This downloads the draft's manifest and CI signature, verifies the CI
   signature, shows exactly what is about to be signed (version, channel,
   every file's size and hash, and `keys: unchanged` -- or a prominent
   **KEY ROTATION** block if the release changes the keys hosts will trust:
   `release.yml` fills the manifest's `keys` from the key set compiled into
   the release, so this only appears when keys really changed), requires
   retyping the version on the actual
   terminal, asks for the maintainer key's passphrase, signs, uploads
   `manifest.maint.sig`, re-verifies the complete signed release, and only
   then publishes it.
3. `channels.yml` runs on every published release, every Monday, and on
   demand, and signs fresh `stable.json`/`beta.json` pointers naming
   the highest version on each channel, uploaded to the `channels` release.
   Hosts on that channel see it on their next `update check`. `beta.json`
   names the newest release of either kind, so beta hosts also move to each
   final release. Pointers expire 14 days after they are issued, so the
   weekly run is what keeps a quiet channel from looking frozen.

   A run triggered by the publish event runs against the release's tag, and
   the `channels` environment allows both the `main` branch and `v*` tags, so
   this run goes through automatically right after publishing -- no manual
   step required. If you want to refresh the pointers sooner (or re-run after
   a failure) you can always trigger it by hand:

   ```bash
   gh workflow run channels.yml --ref main
   ```

Nothing here ever needs a repo secret on a maintainer's own machine: the CI
key lives only in the `release` environment, the pointer key only in
`channels`, and the maintainer key never leaves whoever holds it.

### Publishing a plugin version (plugin registry)

Plugins, first-party ones included, live in and are published from the
separate registry repository,
[InfoDiveLabs/trinetra-plugins](https://github.com/InfoDiveLabs/trinetra-plugins).
They are signed with the **same release keys**; there is no extra registry
key. A Trinetra release does not trigger the registry. The registry's
[MAINTAINING.md](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/MAINTAINING.md)
is the full runbook: review criteria, version bumps, `.go-version` moves,
revocation, the index re-sign and key rotation.

1. A merge to the registry's `main` starts its `release.yml`. It builds each
   new plugin version, CI-signs its `plugin.json` and uploads a draft release
   `<id>-vX.Y.Z` with a `build-info.json`.
2. A maintainer co-signs the drafts with the same `trinetra-release` tool:

   ```bash
   trinetra-release cosign --key maint.key                    # menu of everything awaiting a signature
   trinetra-release cosign --pending                          # list only, sign nothing
   trinetra-release cosign vX.Y.Z --key maint.key --rebuild   # a Trinetra release
   trinetra-release cosign uptime-v0.1.1 --key maint.key      # a plugin version
   ```

   Without a target it lists Trinetra release drafts and registry plugin
   drafts and you pick one (`1`), several (`1,3`) or all (`a`). For a plugin
   draft it shows what it will sign and the build info CI reported, labelled
   unsigned: SDK version, Go version and origin. It checks that
   `build-info.json` is the file named by the `trinetra-build:` line of the
   release notes. On a match it asks `Co-sign <target>? [y/N]`. If the file is
   missing, unreadable or does not match, it warns and accepts only the typed
   `<id>@<version>`, and it refuses outright when
   `TRINETRA_MAINT_PASSPHRASE_FILE` is set. Plugin targets do not support
   `--rebuild`. Each signature is uploaded as `plugin.json.maint.sig`, and the
   registry's `release.yml` starts once per invocation, after the last upload.
   Ctrl-C abandons the current item and still starts it for the signatures
   already uploaded.
3. That run publishes every draft whose two signatures verify against the
   release keys and signs a new `index.json` with the **pointer** key. It runs
   daily too and re-signs the index before it goes stale (the index expires
   after 21 days).

To retry anything that stalled, start the same workflow by hand. It is safe
to repeat:

```bash
gh workflow run release.yml -R InfoDiveLabs/trinetra-plugins
```

This repository checks plugins in three ways: the plugin smoke test builds
`uptime` and `prometheus` from the registry's `main`, a daily `registry-live`
job checks the live registry, and a weekly `go-latest` workflow checks
`go.mod` against the latest stable Go.

The registry repository has its own `registry` environment, limited to `main`,
holding the CI and pointer seeds (`TRINETRA_CI_SIGNING_KEY` and
`TRINETRA_POINTER_SIGNING_KEY`, the same values as the `release` and
`channels` environments above). When the release keys rotate, update those two
secrets at the same time.

## Troubleshooting

When something is not behaving, start with the built-in diagnostic before
anything else:

```bash
sudo trinetra doctor
```

`doctor` runs the same probes the daemon runs and prints what actually works on
this host: the Docker access method it found (`socket`, `group`, `sudo`, or
`unavailable`), whether `smartctl` responds, how many thermal zones exist, the
total number of targets discovery found, the on/off state of each opt-in
collector (`container_stats`, `net_throughput`, `services`, `processes`,
`smart_attrs`), how plugins are isolated on this host, and the time-series
store's current series count and on-disk size. A typical run looks like:

```
docker: available=true method=sudo
smartctl: ok
thermal zones: 2
targets discovered: 14
collectors: container_stats=on net_throughput=on services=on processes=on smart_attrs=on
plugin isolation: systemd
plugin ping: datagram
plugin log roots: /var/log (hidden from plugins by the unit's InaccessiblePaths; read through logs.files)
plugin control: unverified plugins up to high; pushed control refused; deny list: none; daemon does not run as root
Trinetra's own container: not in a container
plugin docker read: needs a sudoers rule for docker inspect, system df
plugin docker control: needs a sudoers rule for docker inspect, start, stop, restart, pause, unpause, kill
plugin docker prune: needs a sudoers rule for docker image prune, builder prune
plugin docker compose: needs a sudoers rule for docker inspect, compose
docker compose plugin: unknown: the sudoers rule does not allow docker compose
plugin audit log: 412.3 KiB, 0 rotated files
errors: 3 in the last 24 h, 1 crash reports (latest 2026-12-11T09:12:44Z)
  journal: /var/lib/trinetra/errors, 1.2 MiB in 2 files
time-series: 14 series, 2.3 MB on disk (raw+1m)
```

The `plugin` lines are about [plugins](15-plugins.md). `plugin isolation:` names the tier plugins run under (`systemd`, `namespaces-root`, `namespaces-user` or `none`), with a `(no cgroup limits)` label when only rlimits apply and indented lines for anything it found wrong, such as why a stronger tier was skipped. `plugin ping:` shows how the daemon sends ping for plugins (`datagram`, `raw (root)` or `unavailable: ...` with the fix), and `plugin log roots:` the directories plugins with `logs.files` may read. When the running daemon builds the report it states the tier the plugins actually use; a probe run by the command line itself is labelled `[fresh probe, not the running daemon's result]`.

That single output answers most "why isn't X being monitored" questions
directly. Anything shown as unavailable is simply skipped, never a crash.

The container lines are about plugins that control Docker ([Container control](15-plugins.md#container-control)):

- `Trinetra's own container:` the first 12 characters of the container id, `not in a container`, `in a container it cannot identify: container control is off` or `could not tell whether it runs in a container: container control is off`. When control is off for a specific reason, an indented line gives it, for example that Trinetra most likely shares another container's network and the host's cgroup namespace.
- `plugin docker read:`, `plugin docker control:`, `plugin docker prune:`, `plugin docker compose:` say whether the Docker commands behind each plugin permission may run: `available`, `Docker is not available`, or, when Docker is reached through sudo, `needs a sudoers rule for docker ...` with the commands `sudo -n -l` refused. Doctor only asks sudo; it runs no Docker command except `docker compose version`. The rules are in [Docker through sudo](15-plugins.md#docker-through-sudo).
- `plugin unisolated: WARNING ...` appears whenever enabled plugins run unisolated as a non-root daemon's user. Such a plugin is not a security boundary: it can use what that user reaches, and the line names Docker when the user reaches it by sudo or through the socket. `no_new_privs` and the non-dumpable daemon only block sudo and ptrace. A root doctor with the daemon stopped cannot tell whether the daemon's user can isolate plugins and prints `plugin unisolated: unknown: ...`.
- A sudo rule that needs a password shows as `needs a NOPASSWD rule for docker ...`.
- `docker compose plugin:` is `available`, `not installed`, or `unknown: ...` when sudo does not allow `docker compose`.
- `plugin audit log:` is the size of the plugin audit log and how many rotated files sit beside it.
- `errors:` counts the error journal's occurrences in the last 24 hours and the crash reports kept, with the time of the newest. The indented lines give the journal's size and anything wrong with the directory, each with its fix: a missing directory, a mode other than `0700` on it or `0600` on its files, a symlink in its place (crash reports cannot be written then), or a directory doctor cannot read (`run doctor as root: sudo trinetra doctor`). Doctor reads the files itself, so the line is there even when the daemon is down.

`sudo trinetra doctor` prints the running daemon's own report when it can reach it over the control socket, so the Docker and sudo lines are checked as the daemon's user. With the daemon stopped, a root doctor checks the user from the unit (`systemctl show -p User trinetra`; empty, `root` or `0` is root): it asks `sudo -n -l -U <user>`, checks that user's write access to the Docker socket (the unit's `DOCKER_HOST` when it is `unix://`; TCP and rootless Docker show `unknown`), and shows `(as <user>)` on the `docker:` line. Without a loaded unit it says `daemon user unknown` rather than assume root.

**The plugin audit log.** Plugin installs, consents, settings changes, every action the host runs, and the refusals made by the grant, the ticket, the protected set and the limits are lines in `/var/lib/trinetra/plugins/audit.jsonl` (`0600`). Every writer, daemon or command line, takes a lock on `audit.lock` beside it first. When the next line would take it past 8 MiB it is rotated: `audit.jsonl.2` becomes `.3`, `.1` becomes `.2` and `audit.jsonl` becomes `.1`, so at most three old files are kept and the oldest is dropped. If the rotation or the write fails, the action is refused: nothing runs that is not in the log.

### Reading errors

Every warning, error and panic of the daemon, `trinetra-web`, the plugin brokers and the plugins goes to the error journal under `/var/lib/trinetra/errors/` (see [Storage: The error journal](09-storage-and-data-model.md#the-error-journal-what-went-wrong-inside-trinetra)). Repeats of the same error are grouped under one `err_id`. Three ways to read it:

```bash
sudo trinetra errors                         # groups from the last 24 h, newest first
sudo trinetra errors --since 7d --component plugin
sudo trinetra errors --host web1             # on a fleet master: one child's errors
sudo trinetra errors show <err_id>           # one group: fields, stack, 5 recent occurrences
sudo trinetra errors --json
```

`--component plugin` matches `plugin:<id>` too, and `--component broker` every `broker:<permission>`. The command asks the daemon over the control socket. When the daemon is down it says `daemon not reachable; reading /var/lib/trinetra/errors` and reads the files itself, which needs root. That is the case it matters most: a daemon that will not stay up.

- **The Errors page** (`/errors`, admins only) shows the same groups with filters for time, component and host, one page per error with its stack and the fields of the latest occurrence, and the crash reports. See [The web UI](08-web-ui.md#the-errors-page).
- **`trinetra doctor`** prints the `errors:` line above.

Components you will see: `daemon` and the daemon's parts (`config`, `control`, `notifier`, `store`, `telegram`, `update`, `statuspage`), `fleet`, `rollout`, `web`, `plugins`, `registry`, `plugin:<id>` for one plugin, `broker:<permission>` for a plugin's Docker action, and `stdlog` for a line logged through Go's `log` package. A panic is filed under the name of the goroutine it happened in, such as `collector`, `watchdog` or `fleet:ship`.

**A plugin's Docker action failed.** When a container start or stop, an image prune, a Compose update, a Compose check or a sudo rule refuses or fails, the plugin sees a short message and the full detail goes to the journal under `broker:<permission>`: the plugin, verb and target, the kind of failure, the Docker command (`argv`), its exit code, how long it ran, any kill attempts, and the last lines of its output (`stderr_tail`, `stdout_tail`). The record's message is a fixed summary (permission, verb, target, kind and exit status); Docker's own error text is kept with the output. Secrets in the command and output are redacted, and so are container ids, which look like secrets to the redactor; the container's name is in `target`. Failures of the same verb and kind share one `err_id`, and repeats within a minute are counted, not written again, so only the first and the last keep the target and output; the plugin audit log keeps every action. Plugins with `errors.read` see the summary but never the command, its output or Docker's error text. The `broker-errors.jsonl` files of 0.8.0-beta.1 are imported into the journal at the next daemon start, oldest first, and then removed.

**A component stopped.** A panic in a daemon goroutine is caught, journaled with its stack and the goroutine is started again after 1 s, then 2 s, doubling up to 5 minutes. After 5 panics in 10 minutes it stays stopped and you get one warning alert, `component <name> stopped after repeated panics`. The control socket listener, the fleet listener and the plugin host socket are not restarted: one panic stops them, with the alert `component <name> stopped after a panic`. Monitoring and alerting carry on either way; `sudo systemctl restart trinetra` brings the component back. Attach `trinetra errors show <err_id>` for the panic to a bug report.

### Crash reports

When the daemon or `trinetra-web` dies, it leaves a crash report in `/var/lib/trinetra/errors/crash-<time>.json`, and the newest 10 are kept. They come from three places (the `source` field):

- `panic`: a panic reached the daemon's main goroutine. The report is written, the stack printed to stderr, and the daemon exits with code 2; systemd restarts it.
- `fatal`: the daemon gave up on purpose, for example a panic during shutdown. Exit code 1.
- `runtime`: the Go runtime killed the process (an unrecovered panic in a goroutine, `fatal error: concurrent map writes`, `SIGQUIT`). A process killed with `SIGKILL`, by the kernel's out-of-memory killer for example, leaves no report. The runtime writes its output to `crash-output-trinetra.txt` (or `crash-output-trinetra-web.txt`); the next daemon start, or the web supervisor when `trinetra-web` exits, turns it into a report and empties the file.

Each crash also adds an `ERROR` record to the journal (`previous run crashed` for a runtime crash), so `trinetra errors` and doctor show it. A report holds the time, the process, the Trinetra version, how long the process had been up, the SHA-256 of `/etc/trinetra/config.json`, the crashing record with its stack, and every goroutine's stack (at most 1 MiB). It never holds the config itself or the environment, and its stacks and message go through the secret redactor. Read the list and each report on the Errors page, or with `sudo ls /var/lib/trinetra/errors` and `sudo cat` the file. When the first line of a runtime crash (`fatal error: ...`) went only to stderr, the report says so; `journalctl -u trinetra` has it.

**What to attach to a bug report.** `trinetra version`, the output of `sudo trinetra doctor`, `sudo trinetra errors show <err_id> --json` for the error, and for a crash the `crash-*.json` file. Read them first: the journal and crash reports are redacted as they are written, but redaction is best effort (a secret with no known shape or name can survive), and they name your host, paths, containers and plugins. Compare the config hash with `sha256sum /etc/trinetra/config.json` rather than sending the config.

A few specific things worth knowing:

**`sudo trinetra` says command not found.** This only happens on older or
minimal distributions (RHEL and CentOS 7 family, some stripped-down images)
whose sudo `secure_path` does not include `/usr/local/bin`. The install step
handles it by also linking the binary into `/usr/bin`, which is on
`secure_path` everywhere. If you hit this, you are almost certainly on a host
where the `/usr/bin/trinetra` symlink failed to be created (`install` prints
a warning when it cannot make it, but keeps going because the service itself
runs fine off its absolute `ExecStart`). Re-running `sudo /usr/local/bin/trinetra install`
recreates the link.

**The control socket.** The daemon serves its control API over a Unix socket at
`/run/trinetra/control.sock` (see [Architecture](02-architecture.md)). It is mode `0600` and owned by root, so only
root can talk to it, and it is created for you by systemd, not the daemon: the
unit sets `RuntimeDirectory=trinetra`, which makes systemd create
`/run/trinetra` before the service starts and clean it up when the service
stops. If the socket is missing, the daemon is not running; check
`systemctl status trinetra`.

**`trinetra cli` / `trinetra web` refuses to run, warning about
tampering.** Both are front-doors that exec the companion plugin binaries as
root, so before handing off control the core verifies the plugin's owner,
permissions, and SHA-256 against the install-time manifest at
`/var/lib/trinetra/plugins.json` (see [Architecture](02-architecture.md)
and [Command reference](11-command-reference.md)). A refusal means one of
those checks failed. If you just rebuilt or hand-copied `trinetra-ctl` or
`trinetra-web` into place yourself, this is expected: run `sudo trinetra
install` to record its checksum, then try again. If you did not touch the
plugin binary, do not just re-run install to make the warning go away;
investigate first, since it means something replaced or modified the file
since the last install.

**The web UI would not start.** (See [The web UI](08-web-ui.md).) If you are running the `trinetra-web` binary
with `web.enabled true` and the web server fails to come up (a bad TLS config, a
port already in use), that failure is logged to the journal but never stops
monitoring. The daemon keeps sampling and alerting over Telegram regardless.
Look for the error with `journalctl -u trinetra` and fix the `web.*` config,
then restart, since `web.*` needs a restart rather than a SIGHUP.

**Plugins are installed but not started.** Run `doctor`. If `plugin isolation:` says `none`, this host cannot isolate plugins (no usable systemd, and no namespace support for the user the daemon runs as), so they are refused with "not started: this host cannot isolate plugins". The lines under it say why: for example `install systemd`, run the daemon as root, or on Ubuntu 23.10 and later run `sudo trinetra apparmor-install` so a non-root daemon may create user namespaces. Restart `trinetra` after the fix. As a last resort, `sudo trinetra config set plugins.allow_unisolated true` runs them without isolation (see [Isolation](15-plugins.md#isolation)).

**A plugin's container button does nothing.** Run `doctor` and read the container lines above: own container unknown (all control off), a missing sudoers rule or a missing Compose plugin each stop it. Then look at the plugin's `plugin.action` lines in the plugin audit log: a refusal recorded there names the rule, such as a container outside the granted targets, one in `plugins.control_deny`, Trinetra's own container, or `already running on <name>`. Failed or timed-out Docker commands are also recorded in the error journal under component `broker:<permission>` (see [Reading errors](#reading-errors)). See [Plugins: Troubleshooting](15-plugins.md#troubleshooting).

**Docker is not being monitored.** Run `doctor`. If it reports docker
`unavailable`, either add the service user to the `docker` group or make sure
`sudo docker` works without a password. The daemon runs as root by default, so
the socket is normally reachable directly; if it is not, it falls back to `sudo`
automatically.

**SMART shows nothing.** Install `smartmontools` (`apt install smartmontools`
or your distro's equivalent). Some disks and USB-to-SATA bridges do not expose
SMART at all; those devices are simply skipped.

---

[Previous: Storage and the data model](09-storage-and-data-model.md) | [Handbook index](README.md) | [Next: Command reference](11-command-reference.md)
