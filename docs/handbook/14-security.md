# Security

trinetra runs as root on the machines it watches, and it can replace its own
binary. That makes its security model worth reading in full, not just
trusting. This chapter sets it out in one place: what trinetra trusts, how a
release gets from a git tag onto your host without any single party being
able to forge one, what happens when an update goes wrong, and what each of
the other layers (web UI, fleet, plugins, control socket, secrets, audit)
protects against. It also says plainly what these defences do **not** cover.

If you only want to check a download by hand, jump to
[Verify a download yourself](#verify-a-download-yourself).

- [Trust boundaries](#trust-boundaries)
- [Signed releases](#signed-releases)
  - [Keys and roles](#keys-and-roles)
  - [The published release keys](#the-published-release-keys)
  - [How a release is made](#how-a-release-is-made)
  - [Reproducible rebuild check](#reproducible-rebuild-check)
  - [Channel pointers and freeze detection](#channel-pointers-and-freeze-detection)
- [How a host applies an update](#how-a-host-applies-an-update)
  - [Downgrade protection](#downgrade-protection)
  - [The guard, the watchdog and automatic rollback](#the-guard-the-watchdog-and-automatic-rollback)
  - [Fleet rollouts](#fleet-rollouts)
- [If a key is compromised](#if-a-key-is-compromised)
- [Honest limits](#honest-limits)
- [Verify a download yourself](#verify-a-download-yourself)
- [Other security layers](#other-security-layers)
- [Reporting a vulnerability](#reporting-a-vulnerability)

## Trust boundaries

trinetra draws one hard line: **the only trust anchor for software it will
run is the set of public keys compiled into the binary that is running right
now.** Everything that arrives from outside, over any route, is checked
against those keys or refused.

What trinetra trusts:

- **Its own compiled-in release keys** (`internal/update/keys.go`): two
  public keys (current and next) for each of three roles, `ci`, `maint` and
  `pointer`. Nothing at runtime can add to them.
- **The local root-owned system**: the kernel, systemd, root-owned files
  under `/usr/local/bin`, `/usr/local/lib/trinetra`, `/etc/trinetra` and
  `/var/lib/trinetra`. An attacker who is already root on the host is out of
  scope; root can run anything.
- **For a fleet child**: the CA whose key hash it was given in the join code,
  and nothing else. **For a fleet master**: the client certificates its own
  CA issued, minus any node you revoked.
- **For the web UI**: a registered passkey, and the session the server made
  after a passkey sign-in.

What trinetra never trusts:

- **The network, GitHub, a proxy, a USB stick, or (later) the fleet master
  as a source of updates.** They are transport. Every byte they deliver is
  verified against the compiled-in keys before it is used.
- **The `keys` field inside a release manifest.** It echoes the key set the
  new build compiles in, so a key rotation is visible when the maintainer
  co-signs. Hosts never take trust from it.
- **`checksums.txt`.** It is published for convenience and never read by a
  host.
- **A channel pointer beyond naming a version.** The release it names is
  verified in full, like any other.
- **The new build to recover from its own failure.** The guard and watchdog
  that confirm or roll back an update run a pinned copy of the previous,
  known-good binary.
- **`$PATH`, or a plugin file it did not record at install time.**
- **Anything in a fleet request body about who sent it.** The master
  identifies a node only by its verified client certificate.

```mermaid
flowchart LR
  subgraph untrusted["Untrusted: transport only"]
    gh["GitHub releases<br/>and the API"]
    net["network, proxies,<br/>mirrors"]
    bundle["a bundle directory<br/>on disk"]
  end
  subgraph anchors["Trust anchors compiled into the running binary"]
    kci["ci keys<br/>current + next"]
    kmaint["maint keys<br/>current + next"]
    kptr["pointer keys<br/>current + next"]
  end
  subgraph host["The host: root-owned, trusted"]
    verify["update verifier<br/>internal/update"]
    floor["version floor<br/>and bad_versions"]
    guard["pinned guard binary<br/>and watchdog timer"]
  end
  gh --> verify
  net --> verify
  bundle --> verify
  kci -->|"release signature 1 of 2"| verify
  kmaint -->|"release signature 2 of 2"| verify
  kptr -->|"pointer: names a version only"| verify
  verify --> floor
  floor --> guard
```

## Signed releases

Every release is signed **twice**, independently, and a host needs both.

- **The CI signature** is made by the GitHub Actions release workflow, which
  builds the binaries from the tagged commit.
- **The maintainer co-signature** is made afterwards, on the maintainer's own
  machine, with a key that never goes near CI.

Each signature is ed25519 (Go standard library) over the exact bytes of
`manifest.json`, prefixed with a fixed domain-separation line:

```
"trinetra-release-v1\n" || manifest.json bytes
```

The prefix means a signature made for one kind of object (a release
manifest) can never be replayed as a signature for another (a channel
pointer uses `"trinetra-channel-v1\n"`). A host accepts a release only when
the CI signature verifies against one of its compiled-in `ci` keys **and**
the maintainer signature verifies against one of its compiled-in `maint`
keys. Either one missing, malformed or signed by any other key refuses the
release before anything is downloaded beyond the manifest.

`manifest.json` is the whole contract for a release:

```json
{
  "schema": 1,
  "product": "trinetra",
  "version": "0.5.0",
  "channel": "stable",
  "published": "2026-10-01T10:00:00Z",
  "min_upgrade_from": "0.4.1",
  "keys": { "ci": ["..."], "maint": ["..."], "pointer": ["..."] },
  "files": [
    { "name": "trinetra-linux-amd64", "os": "linux", "arch": "amd64", "size": 11812345, "sha256": "..." }
  ]
}
```

It is decoded strictly: an unknown field, trailing data, a wrong `product`
or `schema`, a pre-release version on the `stable` channel, a file name with
a path separator, a platform other than `linux/{amd64,arm64,arm}`, or a
malformed hash is a refusal. It lists exactly nine files: `trinetra`,
`trinetra-ctl` and `trinetra-web` for each of the three architectures.

### Keys and roles

| Role | Signs | Where the private key lives |
| --- | --- | --- |
| `ci` | Release manifests (first signature) | GitHub Actions secret `TRINETRA_CI_SIGNING_KEY` in the `release` environment, which only `v*` tags can deploy to. |
| `maint` | Release manifests (co-signature) | The maintainer's machine only, encrypted with a passphrase (scrypt, then XChaCha20-Poly1305). Never in CI. |
| `pointer` | Channel pointers `stable.json` / `beta.json` | GitHub Actions secret `TRINETRA_POINTER_SIGNING_KEY` in the `channels` environment, which only the `main` branch can deploy to. It cannot sign releases. |

Each role has a **current** and a **next** key compiled into every build; a
signature from either is accepted. That is how keys rotate without any
out-of-band "trust this new key" message, which would itself be an attack
surface:

1. Generate a new key pair for the role.
2. Ship a normal release, signed with the keys hosts trust today, whose
   binary compiles in the new key set (for example: old next becomes current,
   new key becomes next). When the maintainer co-signs it, `trinetra-release
   cosign` shows a prominent **KEY ROTATION** block listing exactly which
   keys are added and removed.
3. Once hosts have updated onto that release, a later release can drop the
   retired key.

A release build must carry the production keys: the release workflow runs
`scripts/release-check-keys.sh`, which fails unless the built binary's key
fingerprints are non-empty, equal the ones `trinetra-release fingerprints`
reports, and are not the test keys. A build with no keys fails closed:
every update and every signed install is refused with "this build has no
release keys compiled in".

### The published release keys

These are the production public keys compiled into trinetra, copied from
`internal/update/keys.go`. They are public by design. Each is a raw 32-byte
ed25519 key, base64-encoded; the fingerprint is the SHA-256 of those 32 raw
bytes, exactly as `trinetra update status --json` (`fingerprints`) and
`trinetra-release fingerprints` print it.

| Role | Slot | Public key (base64) |
| --- | --- | --- |
| ci | current | `qYrzYRct8xy9iJR6Xm8ow+u33GMc8fAoqaX9GZh4+N4=` |
| ci | next | `UMoRKBR5eR908Tu+9wQ6les9m6Aa4pZBbITaJ3QSJuI=` |
| maint | current | `CCoIiySogUWY6OFBHGFfRTGFDOnUp+teJKY/Dxh1uaQ=` |
| maint | next | `/GzPC6QaaouUzZCnnQODcpU07ZStPHIjZ5I1A4fGiAE=` |
| pointer | current | `kwnelcUBEYplJz/eccyffudFShPlErYGP7S2WGWdCR8=` |
| pointer | next | `jHQ3krsljylnDlWIZhwPUwxiQzCK5Kg+q+WVE9Icv20=` |

Fingerprints, in the order the tools print them (current then next per
role):

```
ci:12fa1a1532ab468b3c552db2021b267515bd548bc3e08a0ad4dbc7def3611bb6
ci:2fe78c6f6d7e40ea751cc401952174ffd6da7889a60abcf2949616d9b785d2eb
maint:4becedfe2eea9d5689d6f073869f36b1a082d0ab16e10569660050997696f859
maint:1a77db1b45597594a02371f192c6b4eb115ae437a930b6ee1a11d967b69b4089
pointer:75c9c40cae8c66cee6d266ed276f19b11658a9c1906dcce9dda1fc1cd17750fa
pointer:6eda935c4f3885e91419c01fe751efbb581053f3b8e57a8d36f7cf32a48f0725
```

Check that an installed binary carries these keys with
`trinetra update status --json` (`keys_loaded` must be `true` and
`fingerprints` must match the list above). Recompute any fingerprint from its
key with OpenSSL 3:

```bash
printf '%s' 'qYrzYRct8xy9iJR6Xm8ow+u33GMc8fAoqaX9GZh4+N4=' | openssl base64 -d -A | openssl dgst -sha256 -r
```

### How a release is made

```mermaid
sequenceDiagram
  autonumber
  actor M as Maintainer
  participant GH as GitHub (tag, releases)
  participant R as release.yml<br/>env "release", v* tags only
  participant C as channels.yml<br/>env "channels", main only
  M->>GH: push tag vX.Y.Z
  GH->>R: run on the v* tag
  R->>R: validate tag format
  R->>R: go test -race ./...
  R->>R: build 9 linux binaries (make release-prod)
  R->>R: release-check-keys.sh: production keys embedded, not test keys
  R->>R: manifest.json (keys from this commit) and manifest.ci.sig
  R->>GH: build provenance attestation for each binary
  R->>GH: DRAFT release: binaries, manifest.json, manifest.ci.sig, checksums.txt
  M->>GH: trinetra-release cosign vX.Y.Z --key maint.key
  GH-->>M: draft manifest.json and manifest.ci.sig
  M->>M: verify CI signature, review version, hashes, key changes
  M->>M: confirm, enter the passphrase, sign
  M->>GH: upload manifest.maint.sig
  M->>M: download the whole draft, verify 2-of-2 and every hash
  M->>GH: publish the release
  GH->>C: release published (also weekly and on demand)
  C->>C: pick the highest version per channel
  C->>C: stable.json and beta.json, expires = issued + 14 days
  C->>GH: upload pointers and pointer signatures to the "channels" release
```

The workflow itself is hardened: third-party actions are pinned to commit
hashes, the checkout does not persist credentials, the tag reaches the shell
only through an environment variable after a strict `vX.Y.Z(-pre)` format
check, and the release is created as a **draft** so nothing is downloadable
until the maintainer has co-signed it. `cosign` also refuses when the
manifest's version does not match the tag, and refuses a maintainer key that
is not one of the compiled-in `maint` keys.

A tag with a pre-release suffix (`vX.Y.Z-beta.N`) is signed for the `beta`
channel; every other tag is signed for `stable`. The channel is inside the
signed manifest, so a beta build cannot be passed off as stable.

The maintainer procedure, with the GitHub environment setup, is in
[Operations: Release keys and releasing](10-operations.md#release-keys-and-releasing-maintainers-only).

### Reproducible rebuild check

`trinetra-release cosign vX.Y.Z --rebuild` runs after the CI signature and the
manifest review, and before the confirmation and passphrase prompts:

1. It clones the tag (`--source URL` overrides the default
   `https://github.com/<repo>.git`) into a fresh temporary directory, never
   your working tree.
2. It reads the exact Go toolchain from that tree's `go.mod` (the `toolchain`
   line, else the `go x.y.z` line) and builds with `GOTOOLCHAIN` pinned to it.
   The first run downloads that toolchain.
3. It builds the nine linux binaries with the shared definition: `go build
   -trimpath -buildvcs=false -mod=readonly -ldflags "-s -w -X ...Version=vX.Y.Z"`,
   `CGO_ENABLED=0`, `GOAMD64=v1`, `GOARM=7`, `GOARM64=v8.0`, and `GOFLAGS`,
   `GOEXPERIMENT`, `GOWORK` and every `CGO_*` variable overridden or removed.
4. It prints a per-file table and refuses (non-zero exit, nothing signed or
   uploaded) if any file is missing, differs in size or sha256 from the
   manifest entry, or if the manifest lists a file that is not one of the nine
   targets.

The build definition lives in the tool you run, not in the tagged source, so a
malicious commit cannot loosen its own check. Run `trinetra-release` from a
checkout you trust (the previous release or `main` you reviewed). The same
code builds the release in CI (`make release-prod`), so the two cannot drift.

This closes the gap where CI turns honest source into a backdoored binary: the
CI signature and the hashes the maintainer co-signs are proven to be what the
tagged source produces. Residual risks:

- **The tagged source itself.** If a malicious commit is on the tag, both
  builds agree. Review what is tagged.
- **The clone and the Go toolchain and module downloads.** A compromised
  GitHub, Go toolchain download or module proxy is mitigated, not eliminated:
  the toolchain and modules are checked against the Go checksum database and
  `go.sum`, which the machine trusts.
- **The maintainer's machine.** A compromised local toolchain or `go` binary
  can produce matching output. The rebuild makes CI no longer a single point
  of failure; it does not make the maintainer's laptop one-of-many.
- **Only the linux binaries are covered.** `manifest.json`, `checksums.txt`
  and the signatures are not binaries; the manifest is what is being signed.
- **It is opt-in.** A plain `cosign` still works; the release procedure
  requires `--rebuild`.

Required Go version: whatever `go.mod` declares (currently `go 1.27.5`); CI
uses the same file through `setup-go`, so the toolchains are identical.

### Channel pointers and freeze detection

A host learns "what is the newest release on my channel" from a small signed
file on a long-lived GitHub release named `channels`:

```json
{ "schema": 1, "product": "trinetra", "channel": "stable", "version": "0.5.0",
  "issued": "2026-10-05T03:17:00Z", "expires": "2026-10-19T03:17:00Z" }
```

It is signed with a `pointer` key over `"trinetra-channel-v1\n" || bytes`.
A host rejects a pointer that is expired, issued more than an hour in the
future, or claims a lifetime longer than 14 days (plus one hour of clock
slack), so even a stolen pointer key cannot mint a pointer that stays valid
for months. `channels.yml` re-signs both pointers every Monday and whenever a
release is published.

A pointer only names a version. That version's manifest must still pass the
full 2-of-2 check and every host policy below, so a forged pointer can at
worst name an older genuine release (refused by the floor) or a version that
does not exist.

The real threat a pointer defends against is a **freeze**: someone quietly
withholding updates so hosts stay on a vulnerable version. The daemon checks
the channel every `update.check_interval` (default 24h) and raises a warning
alert, once per episode, when:

- the pointer or its signature is missing, or it has expired; or
- the newest pointer this host has ever verified was issued more than 14
  days ago, whatever the reason (a blocked connection, a replayed old
  pointer).

A plain network outage does not warn until those 14 days have passed, and the
warning clears when a fresh pointer verifies.

**No freeze alert until a pointer has verified once.** A fresh host that has
never verified a pointer (for example `update.source=github` against the
private release repo with no `update.github_token`, which answers 404) does
not alert at all: freeze detection needs a good pointer to go stale first.
Such a host logs the cause once per distinct cause ("updates not
configured: ...") and shows it as `check error:` in `trinetra update
status`. The trade-off is deliberate: a host blocked from its very first
check is never freeze-alerted, so look at `update status` on a new host.

The daemon only **checks** and notifies. It never installs an update on its
own; applying one is always `trinetra update apply` (or the web UI's
admin-only Apply button).

## How a host applies an update

`trinetra update apply` (and `check`, and `install` when a manifest is
present) run the same verification. All of it happens on the host, against
the host's own compiled-in keys.

```mermaid
flowchart TD
  start(["trinetra update apply"]) --> lock{"take update/apply.lock"}
  lock -->|held| busy["refuse: an update is already in progress"]
  lock -->|taken| src{"--bundle DIR?"}
  src -->|no| ptr["fetch channel pointer<br/>verify pointer signature, channel, lifetime"]
  src -->|yes| man
  ptr --> man["fetch manifest.json, manifest.ci.sig, manifest.maint.sig"]
  man --> sig{"CI sig verifies with a ci key<br/>AND maint sig with a maint key?"}
  sig -->|no| refuse["refuse, nothing staged"]
  sig -->|yes| pol{"channel accepted, version above floor,<br/>running at least min_upgrade_from,<br/>not in bad_versions, unless forced?"}
  pol -->|no| refuse
  pol -->|yes| dl["download only this arch and the installed binaries<br/>check size and SHA-256 while streaming"]
  dl -->|mismatch| refuse
  dl --> smoke{"staged trinetra version --json<br/>answers the manifest version within 5 s?"}
  smoke -->|no| refuse
  smoke -->|yes| prep["ensure watchdog timer<br/>copy previous build and plugins.json to update/previous<br/>copy the running binary to the pinned guard path<br/>record pending phase swapping, fsync"]
  prep --> swap["re-hash each staged file, then atomic rename into /usr/local/bin<br/>rewrite plugins.json, pending phase swapped"]
  swap --> guard["systemd-run trinetra-update-guard<br/>runs the PINNED guard, never the new build"]
  guard --> restart["systemctl restart trinetra"]
  restart --> health{"within 90 s: unit active, control socket answers,<br/>reports the target version, fresh sample after restart?"}
  health -->|yes| commit["commit: floor = new version, clear pending<br/>info alert, audit entry"]
  health -->|no, deadline passed| rollback["roll back: restore previous binaries and plugins.json, restart<br/>mark version bad, critical alert, audit entry"]
  wd["trinetra-update-watchdog.timer<br/>2 min after boot, then every minute"] -.->|"pending and no guard holds guard.lock"| guard
```

Details that matter:

- **Only what is needed is fetched.** A host downloads only its own
  architecture, and only the binaries it has installed (`trinetra` always,
  `trinetra-ctl`/`trinetra-web` if present). Signature files and the manifest
  are capped at 1 MiB; a binary stream is cut off one byte past its signed
  size.
- **No time-of-check/time-of-use gap.** Each staged file is re-hashed
  immediately before its atomic rename into place.
- **Staging is private.** `/var/lib/trinetra/update/` and everything under
  it is `0700` root; `state.json` is written with a temp file, fsync and
  rename, then a directory fsync, so a power cut never leaves a half-written
  floor.
- **Channel rule.** A `stable` host accepts only `stable` releases. A `beta`
  host accepts `beta` and `stable`, so it moves on to each final release. With
  `update.channel=off` only an explicit `--bundle DIR` apply is possible.
- **Locks.** `update/apply.lock` allows one apply, rollback or `install` at a
  time per host; `update/guard.lock` allows one guard at a time; every
  read-modify-write of `state.json` happens under `update/state.lock`. They
  are kernel `flock`s, so a killed process releases its lock. `install`
  refuses while an update is pending.

### Downgrade protection

- **The floor** is the highest version this host ever committed. A
  successful update raises it; a verified `install` raises it too (never
  lowers it). A release **lower** than the floor is refused always, and
  `--force` does not change that. The **same** version is "already
  installed" (a verified `install` may re-install it as a repair).
- **`update rollback`** restores the build kept in `update/previous/`, which
  passed verification when it was installed, through the same guarded
  restart. It does not lower the floor; the next apply moves forward again.
- **`min_upgrade_from`** in the signed manifest names the oldest running
  version allowed to upgrade straight to this release. An older host must
  step through an intermediate release first.
- **`bad_versions`**: a version that failed its health check on this host is
  never offered or retried automatically; `update apply --version X --force`
  retries it deliberately.

These rules protect the update path. They do not stop root from installing an
unsigned binary by hand with plain `trinetra install` (it warns; add
`--require-signed` to make it refuse).

### The guard, the watchdog and automatic rollback

Before the first binary is replaced, `apply` copies the binary that is doing
the apply to `/usr/local/lib/trinetra/guard/trinetra` (an exec-friendly root
path, since `/var/lib` is often `noexec`). That **pinned guard** is what
confirms or rolls back the update, launched as the transient unit
`trinetra-update-guard`. The code that wrote the pending update is the code
that resolves it, and it never depends on the new build starting.

`install` also installs `trinetra-update-watchdog.timer`: two minutes after
boot and then every minute, it runs the pinned guard with `update guard
--if-pending`. It does nothing when no update is pending or a guard already
holds `guard.lock`. Otherwise it finishes the job, so recovery survives a
killed guard, an apply that died half-way through the swap, a rollback whose
restore was interrupted, a reboot or a power cut inside the health window, and
a new build whose daemon crashes the moment it starts. `update apply`
re-creates the timer before swapping if it is missing.

If a forward update fails its health gate and restoring the previous build
itself then fails too (e.g. a write error), the pending update is kept, not
cleared: nothing would otherwise make the watchdog retry. The failure is
recorded on the pending update (`trinetra update status`) and a critical
alert fires once, deduped across however many minute-by-minute retries it
takes; the version is only marked bad and the pending marker only cleared
once a retry actually restores the previous build.

Every apply/rollback start and every guard commit or rollback is written to
`/var/lib/trinetra/update/audit.jsonl` (on a fleet master, to the fleet audit
log) with the actor: `cli:<user>`, `socket` or `guard`. The full operator
walkthrough is in [Operations: Updating](10-operations.md#updating).

### Fleet rollouts

A fleet master can roll a release out to its children
([Fleet mode: Rolling out updates](13-fleet.md#rolling-out-updates)). It does
this as transport only. The master verifies a release before it caches it, but
that is a convenience to avoid serving junk, never a trust step: each child
downloads the files over the fleet's mutual-TLS link and then runs the same
verification as an update from GitHub.

| The master could try to... | Outcome |
|---|---|
| Serve a tampered binary or manifest | The child checks both signatures against its own compiled-in keys, and each file's size and SHA-256 while streaming. The offer fails with a `verify` error, the rollout pauses and an incident is raised. The child's installed binaries are untouched. |
| Offer a downgrade or an equal version | The child's version floor refuses it (`policy`). |
| Offer a beta build to a stable host | The child checks its own `update.channel` and refuses. |
| Force a version that failed on that host before | An offer never carries `--force`, so the host's known-bad list always wins. |
| Make a child update when it opted out | A child with `update.fleet_rollout=refuse` declines every offer. |
| Offer repeatedly | An offer only asks the child to run the normal `update apply` for a version, which can only move it forward through a fully verified release. The child ignores a repeat of an offer it already handled. |
| Withhold updates, or hold the fleet on an older genuine release | Possible; this is the same power as `fleet rollout pin`. A child on `update.source=fleet` reads a channel pointer that the pointer key signed and the master only relays. The master cannot forge or refresh it, so withholding lets the pointer expire and the child's freeze alert fires. A child with a route to GitHub keeps its own daily check. |

The child also applies the same guard and rollback as any update, and the
guard additionally requires the fleet link to the master to come back after the
restart for an update that arrived from the master.

## If a key is compromised

| Compromised | What an attacker gains | What still stops them |
| --- | --- | --- |
| **`ci` key**, or the CI runner / GitHub org that holds it | Can produce CI signatures over any manifest, including one describing a backdoored build. | No host installs it without a maintainer signature. |
| **`maint` key** (and its passphrase) | Can co-sign any manifest. | No host installs it without a CI signature. |
| **`pointer` key** | Can sign pointers naming any existing version, each valid for at most 14 days. If they also control what hosts download, they can keep re-issuing fresh pointers to an **old** version, holding hosts back without tripping the freeze alert. | A pointer cannot install anything: every release it names is verified 2-of-2, a lower version is refused by the floor, and an operator can always `update apply --version X` a newer release directly. |
| **`ci` and `maint` together** | Full release forgery: hosts would install a signed malicious build. | Nothing on the host. This is why the two keys live in different places, with different people and protections. Recovery is a normal release with rotated keys, which is a race until hosts update. |
| **GitHub, the network, or a mirror** (no keys) | Can withhold, delay or corrupt downloads. | Corruption fails the signature or hash checks. Withholding raises the freeze alert once a pointer has verified. |
| **A fleet master** (staged rollouts) | Transport only, like GitHub: it can withhold or delay updates, and hold the fleet on an older genuine release (the same power as `fleet rollout pin`). It cannot make a child install anything the child would refuse from GitHub. | Every child verifies every release itself against its own compiled-in keys; see [Fleet rollouts](#fleet-rollouts). |

There is no remote kill switch and no out-of-band revocation list, by design:
either would be one more thing that could be forged. A compromised key is
retired by shipping a release, signed with keys hosts still trust, whose
binary compiles in a key set without it.

## The plugin registry

Installable [plugins](15-plugins.md) are published through a public registry,
[InfoDiveLabs/trinetra-plugins](https://github.com/InfoDiveLabs/trinetra-plugins),
and use the **same three release keys** as Trinetra itself; there is no
separate registry key, and the public keys are the ones compiled into every
build.

| Object | Signed by | Prefix |
| --- | --- | --- |
| A plugin's `plugin.json` (it pins the sha256 and size of every per-platform binary) | `ci` key **and** `maint` key, both required | `"trinetra-plugin-v1\n"` |
| The catalog `index.json` (versions, package URLs pinned by sha256 and size, revocations) | `pointer` key | `"trinetra-plugin-index-v1\n"` |

The registry repository's `registry` GitHub environment (deployments limited
to `main`) holds the CI and pointer seeds, the same values as this
repository's `release` and `channels` environments. The maintainer key stays on
a maintainer's machine, and a plugin version is co-signed with
`trinetra-release cosign`; see [Operations](10-operations.md#publishing-a-plugin-version-plugin-registry).
The step-by-step procedure, review criteria and revocation are in the
registry's
[MAINTAINING.md](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/MAINTAINING.md).

Each signature has its own domain prefix, so a plugin signature can never
stand in for a release or channel signature, or the reverse. A host marks a
plugin **verified** only when both manifest signatures verify and the index
that lists it verifies. The index has a serial (a lower one is refused) and an
expiry; a host refuses one valid for more than 30 days and treats an expired
one as stale (installed plugins keep running, new registry installs are
refused). The registry re-signs weekly with a 21-day expiry. Revocations ship
inside the signed index.

What each key can and cannot do on its own:

| Compromised | What an attacker gains | What still stops them |
| --- | --- | --- |
| **`ci` key** | Can CI-sign any plugin manifest. | No plugin is verified without the maintainer signature. |
| **`maint` key** (and passphrase) | Can co-sign any manifest. | No plugin is verified without the CI signature. |
| **`pointer` key** | Can sign an index: re-list existing packages, hold hosts on older versions, or drop revocations until the next genuine index. It cannot add code. | Every listed package still needs both manifest signatures, which hosts check themselves. |
| **`ci` and `maint`** | Can publish a malicious plugin that hosts treat as verified. | Per-permission consent: a plugin still runs sandboxed with only the permissions you approve, and an update that adds permissions needs fresh consent. |

Key rotation follows the release keys: each build trusts a current and a next
key per role, so plugins signed with the old key keep verifying until a
release drops it, and live plugin versions are re-signed with the new keys
before that release. A compromised key is handled by rotating it with the
release keys and revoking affected plugin versions.

## Honest limits

- **Without `--rebuild`, the co-signature cannot detect a malicious CI
  build.** A plain `cosign` shows the version, channel, file hashes and key
  set; a compromised CI runner could build a backdoored binary from clean
  source and the maintainer would co-sign its hash. Use
  `trinetra-release cosign vX.Y.Z --rebuild` for every release: it rebuilds
  the nine linux binaries on the maintainer's machine from the tag, with the
  build definition compiled into the maintainer's own `trinetra-release`
  (`internal/releasebuild`), and refuses unless every size and sha256 equals
  the manifest. See [Reproducible rebuild check](#reproducible-rebuild-check)
  for what that does and does not cover. GitHub build provenance
  ([below](#optional-github-build-provenance)) records which workflow run
  built each binary, but it is issued by the same CI.
- **No build provenance attestation yet, either.** GitHub artifact
  attestations aren't available for private repositories on this org's
  current plan, so `release.yml`'s `actions/attest-build-provenance` step is
  conditioned on the repo being public
  (`if: ${{ !github.event.repository.private }}`) and is simply skipped for
  now -- it does not fail the release. It starts producing attestations
  automatically the moment the repository goes public, with no workflow
  change needed.
- **No required reviewer on the `release` environment yet.** GitHub does not
  offer environment reviewers for this private repository, so the
  maintainer's offline co-signature is the approval gate today. The
  environment is still restricted to `v*` tags (and `channels` to `main`), so
  a branch cannot reach either signing key. A required reviewer is added
  when the repository goes public -- the same launch moment build-provenance
  attestations switch on above.
- **A host that never verified a pointer is never freeze-alerted** (see
  above). Its `update status` shows why.
- **A pointer-key compromise can hold hosts back** without an alert, as in the
  table above. It cannot push anything onto them.
- **Root is out of scope.** Anyone who is already root on a host can replace
  binaries, keys and state directly.
- **A fleet master can withhold updates.** Staged rollouts
  ([Fleet rollouts](#fleet-rollouts)) leave the master transport only, but a
  master that never offers a release, or pins the fleet to an older genuine
  one, holds its children back. Children on `update.source=github` keep their
  own daily check and freeze alert; children on `update.source=fleet` get the
  freeze alert when the relayed pointer expires.

## Verify a download yourself

You do not have to take trinetra's word that a release is genuine. With
standard tools you can check the same two things a host checks: that each
binary matches `manifest.json`, and that `manifest.json` carries a valid CI
signature **and** a valid maintainer signature from the
[published keys](#the-published-release-keys).

**You need** `sha256sum` (Linux; on macOS use `shasum -a 256`), and **OpenSSL
3.0 or newer** for the signatures. macOS ships LibreSSL as `/usr/bin/openssl`,
which cannot verify raw Ed25519 signatures (it fails with "unsupported
algorithm"); install OpenSSL 3 with `brew install openssl@3` and call it as
`"$(brew --prefix openssl@3)/bin/openssl"`. `openssl version` must print
`OpenSSL 3.x`. `jq` is optional.

### Download a release into one directory

Keep the release's own file names (with the `-linux-<arch>` suffix) while you
verify. Download the binaries you want plus the manifest and both signatures:

```bash
mkdir trinetra-release && cd trinetra-release
arch=linux-amd64     # or linux-arm64, linux-arm
base=https://github.com/InfoDiveLabs/trinetra/releases/latest/download
for f in trinetra-$arch trinetra-ctl-$arch trinetra-web-$arch \
         manifest.json manifest.ci.sig manifest.maint.sig; do
  curl -fsSL -o "$f" "$base/$f"
done
```

### Step 1: check the binaries against the manifest

With `jq`:

```bash
jq -r '.files[] | "\(.sha256)  \(.name)"' manifest.json | sha256sum -c --ignore-missing
```

Without `jq` (the manifest has one field per line, `name` before `sha256`):

```bash
awk -F'"' '/"name":/ {n=$4} /"sha256":/ {print $4 "  " n}' manifest.json | sha256sum -c --ignore-missing
```

On macOS, replace `sha256sum` with `shasum -a 256` in either line. Every file
you downloaded must print `OK` and the command must exit 0. `--ignore-missing`
skips the architectures you did not download; with no matching file at all it
fails ("no file was verified").

This step alone only proves the files match *a* manifest. Step 2 proves the
manifest is genuine. Do both.

### Step 2: verify both signatures with OpenSSL 3

Build the exact message both signatures cover: the line
`trinetra-release-v1` plus one newline, then `manifest.json` byte for byte.
Use `printf` (not `echo`) so there is exactly one newline, and `cat` so the
manifest is not altered:

```bash
{ printf 'trinetra-release-v1\n'; cat manifest.json; } > signed-message.bin
```

Decode the two signature files (one line of base64 each) into raw 64-byte
signatures:

```bash
openssl base64 -d -A -in manifest.ci.sig    -out ci.sig.bin
openssl base64 -d -A -in manifest.maint.sig -out maint.sig.bin
```

Turn the published keys into PEM public keys. An Ed25519 public key in PEM
form is the fixed 12-byte DER header `302a300506032b6570032100` followed by
the 32 raw key bytes, base64-encoded. Because the header is a multiple of
three bytes long, its base64 (`MCowBQYDK2VwAyEA`) simply goes in front of the
key's own base64, so no binary tools are needed:

```bash
pem() { printf '%s\n' '-----BEGIN PUBLIC KEY-----' "MCowBQYDK2VwAyEA$1" '-----END PUBLIC KEY-----'; }
pem 'qYrzYRct8xy9iJR6Xm8ow+u33GMc8fAoqaX9GZh4+N4=' > ci-current.pem
pem 'UMoRKBR5eR908Tu+9wQ6les9m6Aa4pZBbITaJ3QSJuI=' > ci-next.pem
pem 'CCoIiySogUWY6OFBHGFfRTGFDOnUp+teJKY/Dxh1uaQ=' > maint-current.pem
pem '/GzPC6QaaouUzZCnnQODcpU07ZStPHIjZ5I1A4fGiAE=' > maint-next.pem
```

Verify the CI signature with the CI key and the maintainer signature with the
maintainer key:

```bash
openssl pkeyutl -verify -pubin -inkey ci-current.pem    -rawin -in signed-message.bin -sigfile ci.sig.bin
openssl pkeyutl -verify -pubin -inkey maint-current.pem -rawin -in signed-message.bin -sigfile maint.sig.bin
```

Each must print `Signature Verified Successfully` and exit 0. A release made
after a key rotation may be signed with a role's **next** key instead: if a
`current` check prints `Signature Verification Failure`, repeat it with
`ci-next.pem` or `maint-next.pem`. The release is genuine only when **both**
roles pass, each with one of its own two keys. A CI signature checked against
a maintainer key, or either signature checked against a modified manifest,
fails.

If both steps pass, the binaries are exactly what CI built and the maintainer
approved. Drop the architecture suffix and install as usual; keep the
manifest and signatures next to the binaries so `install` checks them again:

```bash
for b in trinetra trinetra-ctl trinetra-web; do mv "$b-$arch" "$b"; done
chmod +x trinetra trinetra-ctl trinetra-web
sudo ./trinetra install --require-signed
```

### Optional: GitHub build provenance

The release workflow also records a GitHub build-provenance attestation for
each binary -- **once the repository is public.** GitHub doesn't offer
artifact attestations for private repositories on this org's current plan,
so `release.yml` skips that step entirely while the repo is private (see
[Honest limits](#honest-limits)); there is nothing to verify here until then.
With the GitHub CLI and access to the repository you can check which
workflow run produced a file:

```bash
gh attestation verify trinetra-linux-amd64 --repo InfoDiveLabs/trinetra
```

This is a useful extra, not a substitute for step 2: it is issued by the same
CI that makes the first signature, and it says nothing about the maintainer's
approval.

### The easy path

Everything above is what trinetra does for you on every install and update:

- `curl -fsSL https://www.infodivelabs.com/products/trinetra/install.sh | sudo sh` downloads the release and its signed manifest, then runs the
  `install --require-signed` below. The script itself is not signed: it is
  fetched over HTTPS from infodivelabs.com, and you can read it first
  (`curl -fsSLO` it, then `sudo sh install.sh`). What it installs is verified
  either way.
- `sudo ./trinetra install --require-signed`, run from a directory holding
  `manifest.json`, both `.sig` files and the binaries, verifies both
  signatures and every binary's hash, and refuses before copying anything
  on any mismatch (without the flag, a missing manifest is only a warning;
  a present one is always verified).
- `sudo trinetra update apply --bundle DIR` does the same for an upgrade from
  a directory laid out like the one above (release file names kept), then
  runs the guarded, rolled-back-on-failure swap.
- `sudo trinetra update apply` does it against GitHub, via the signed
  channel pointer.

## Other security layers

### Web UI

- **Passkeys only.** Accounts sign in with WebAuthn passkeys (platform
  authenticators or security keys); there are no passwords to steal or reuse.
  The first passkey on a fresh instance becomes admin, atomically; after
  that, new accounts need a single-use, expiring invite from an admin.
- **Roles.** `admin` and `viewer`, plus anonymous access to `/public` only
  when an admin enables it. Every mutation (config, channels, users, alert
  acknowledgement, updates) is admin-only, and the last admin cannot be
  demoted or removed.
- **Sessions and CSRF.** Sessions are server-side, in an `HttpOnly`,
  `SameSite=Lax` cookie that is `Secure` whenever the request arrived over
  HTTPS, with a 24-hour default lifetime (`web.session_ttl`). Every
  state-changing request must carry the session's CSRF token, compared in
  constant time.
- **Headers.** A strict Content-Security-Policy (scripts only from the
  server itself plus a per-request nonce, `frame-ancestors 'none'`),
  `X-Content-Type-Options: nosniff`, `Referrer-Policy: same-origin`, and HSTS
  when this process terminates TLS itself.
- **Rate limits** on the unauthenticated passkey ceremonies.
- **Updates page.** `/updates` (admin only, CSRF-protected) offers Check,
  Apply and Roll back through the control socket; it runs the exact
  verification described above.

Details: [The web UI: Authentication and roles](08-web-ui.md#authentication-and-roles).

### Fleet

```mermaid
flowchart TD
  op(["operator on the master"]) -->|"fleet token create"| code["join code swj1_...<br/>master URL + join token + CA pin"]
  code -->|"copied by hand"| join["child: fleet join<br/>generates its private key locally"]
  join -->|"master's chain must match the CA pin, else refuse"| enroll["master spends the token<br/>its CA signs a 90-day client certificate"]
  enroll --> mtls["every later request: mutual TLS, TLS 1.2+<br/>client certificate from the fleet CA"]
  mtls --> ident{"node known from the verified certificate,<br/>and revoked in the registry?"}
  ident -->|"not revoked"| served["request served"]
  ident -->|"revoked or unknown"| deny["refused"]
  mtls -.->|"at 2/3 of its life"| renew["child renews its certificate<br/>over the same connection"]
```

- **Pinned CA, no trust on first use.** The join code carries a SHA-256 pin
  of the master CA's public key. The child generates its private key locally
  and refuses to talk to a master whose certificate chain does not match the
  pin. Join tokens are short-lived, single- or limited-use, and joins are
  rate-limited per source IP.
- **Mutual TLS.** After joining, every request is mutual TLS with a
  certificate signed by the fleet CA, and the master identifies the node from
  that certificate, never from the request body. Do not put a TLS-terminating
  proxy in front of the fleet port.
- **Revoke.** `trinetra fleet node revoke` refuses a node's certificate from
  then on; `fleet node remove` also drops it from the registry and liveness
  tracking.
- **Updates stay local.** A child never takes an update from the master on
  trust; see [Fleet rollouts](#fleet-rollouts).

Details: [Fleet mode](13-fleet.md) and
[Architecture: Enrollment](02-architecture.md#enrollment).

### Plugins

`trinetra cli` and `trinetra web` exec the plugin binaries as root, so the
core first proves they are the ones it installed: the path is next to the
core binary (never `$PATH`), the file and its directory are owned by root (or
the core binary's owner) and not group- or world-writable, and the file's
SHA-256 matches `/var/lib/trinetra/plugins.json` (`0600`), which `install`
and every update rewrite. Any failure is a refusal. See
[Architecture: The front-door safe-exec trust model](02-architecture.md#the-front-door-safe-exec-trust-model).

Installable plugins (`uptime`, `prometheus`, third-party) are a separate
mechanism: sandboxed processes, per-permission consent, and registry packages
signed with the release keys. See [The plugin registry](#the-plugin-registry)
and the [Plugins chapter](15-plugins.md).

Plugins that change the host (high and critical permissions) go through the
host, never around it:

- **Ticket.** An admin's click mints a single-use ticket, valid for 10
  seconds, bound to the plugin, permission, verb, target and user. A plugin
  cannot mint one. A call without a ticket works only for a permission the
  admin granted for unattended use, and is capped at 6 per target per hour.
- **Confirmation.** A plugin button opens a dialog written by Trinetra. The
  plugin's own text is cut to 160 characters and shown apart, and an action
  runs only by POST with the CSRF token, so a link cannot run one. A
  placement a plugin adds on a core screen needs your consent like a
  permission does.
- **Critical actions** (reboot, package upgrade, `commands.run`) need one
  fresh passkey assertion per action, with a PIN or biometric, and the typed
  server name (`server.name`, else the hostname).
- **Scope and targets.** The host checks the grant the admin consented to,
  never the manifest on disk, and only the targets the admin picked.
- **Protected set.** The [protected targets](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/permissions.md#protected-targets),
  the container Trinetra runs in and anything in `plugins.control_deny` are
  refused whatever the grant says.
- **Audit.** Every call, allowed or refused, writes a `plugin.action` line to
  the plugin audit log before it runs. If the line cannot be written, the
  action does not run.
- **Containers.** A plugin never sees the Docker socket. Trinetra resolves
  the container or Compose project name itself, acts on the id it found, and
  runs one fixed `docker` command. A target is always the container's or
  project's own name, never an id. Trinetra's own container, any container
  sharing its network namespace and any Compose project containing one are
  never targets; in a container it cannot identify, container control and
  Compose updates are off. No probe returns a container's environment
  variables (no probe row runs `docker inspect`). `docker.update` checks
  every file Compose will read against the ownership rule and refuses a path
  it cannot resolve ahead of time. Where the daemon reaches Docker through
  sudo, the sudoers rules it needs are close to root (`docker compose *` is
  root-equivalent). Give Docker sudoers rules or Docker socket access to the
  daemon's user only when no plugin runs unisolated: an unisolated plugin
  runs as the daemon's user and is not a security boundary. It can use
  anything that user can reach, including Docker, the control token, the
  state directory and the plugin grants. `no_new_privs` and the
  non-dumpable daemon only block sudo and ptrace. `trinetra plugin dev` is
  not sandboxed and has no `no_new_privs`. See
  [Plugins: Container control](15-plugins.md#container-control).
- **Shared providers.** A plugin that provides a capability and holds
  unattended use of a ticketed permission can be driven, with no click, by
  any plugin that consumes the capability. Its consent carries the line
  `shared: other plugins that use this plugin's capabilities can make it act`,
  and registry lint warns; nothing is refused.
- **Policy keys.** `plugins.*` change only by a local file edit plus `SIGHUP`
  or `sudo trinetra config set`. The web, the control socket and the fleet
  are refused.
- **Unverified plugins** are capped at high after the admin types the plugin
  id. Critical permissions are registry-only unless
  `plugins.unverified_max_risk` is raised.

See the [permissions reference](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/docs/permissions.md).

When Trinetra reaches Docker through sudo, plugin Docker actions have these
limits:

- **sudo needs `NOPASSWD`.** Trinetra runs `sudo -n` with no terminal, so
  credentials cached on a terminal do not apply.
- **The busy key can be released up to about 2 s early.** This applies to an
  old sudo with `log_output` set. That sudo can put the command in its own
  process group, so Trinetra stops waiting before the command is gone.
- **A container named like a removed container's id** is refused by a fresh
  inspect just before each action. A window of about 10 to 30 ms remains
  between that inspect and the action.
- **Broker failures are in the error journal, which rotates.** Each Docker
  failure behind a plugin action is a journal record with component
  `broker:<permission>`, read with `trinetra errors --component broker` and
  `trinetra errors show <err_id>`. The command and its output are redacted
  and kept only in the `argv`, `stderr_tail` and `stdout_tail` fields;
  plugins with `errors.read` never see the command or its output. The
  journal rotates, so it is a debugging aid. The plugin audit log is the
  durable record.

In the user-namespace tier (a non-root daemon), the jail binds `/usr`,
`/lib*`, `/bin` and `/sbin` with every mount below them, because the kernel
refuses a plain bind there. Each of those mounts is read-only, nosuid and
nodev, and the plugin does not start if one is not. Files and Unix sockets
inside those mounts are still reachable read-only, and read-only does not
stop a socket connect. Do not mount sockets, secrets or the host root below
these four directories on a host that runs a non-root daemon. The root tiers
bind only the directories themselves and do not show mounts below them.

Container control has these further limits:

- **Docker errors can name host paths.** When a `docker.control` action
  fails, the plugin gets Docker's first error line, which can name a bind
  mount's source path, such as `bind source path does not exist: /srv/...`.
- **Compose output names Compose file paths.** A successful `docker.update`
  returns Compose's output to the plugin, including the paths of the
  project's compose files. Failed Compose steps return a generic line.
- **Containers Trinetra depends on are not protected** unless they share its
  network or process namespace. A plugin granted `all` can stop a Docker
  socket proxy Trinetra talks through, or the reverse proxy in front of the
  web UI, and getting them back then needs a host shell. List such
  containers in `plugins.control_deny`.
- **One layout hides a network owner.** If Trinetra runs with
  `--network container:X`, the host cgroup namespace (the default on
  cgroup v1), and `/etc/hostname`, `/etc/hosts` and `/etc/resolv.conf` all
  bind-mounted from elsewhere, Trinetra identifies its own container but not
  X, so a plugin may stop X and cut Trinetra's network. Add X to
  `plugins.control_deny` in that layout.
- **Docker-in-docker and cgroup v1 fail closed.** If Trinetra cannot match
  its hostname file and cgroup to one container, as can happen inside
  docker-in-docker or with a cgroup v1 layout its tests have not covered, it
  treats its container as unknown and turns container control and Compose
  updates off.

### The error journal and plugins

The [error journal](09-storage-and-data-model.md#the-error-journal-what-went-wrong-inside-trinetra)
is root-only (`0700` directory, `0600` files) and the daemon is its only
writer. Admins read all of it through `trinetra errors` and the Errors page.

**What goes in from outside the daemon.** Plugins, `trinetra-web` and fleet
children send records; none of them is trusted with the shape of a record.

- A plugin's record is always filed under `plugin:<its own id>` with this
  host's name and version; `component`, `host`, `level`, `err_id` or `count`
  sent as fields stay plain fields. At most 16 fields with plain keys are kept,
  the message, stack and values are capped, control and bidi characters are
  stripped, and everything goes through the secret redactor before it is
  written. Each plugin may write 60 records and 256 KiB a minute, error reports
  and `warn` or `error` log lines together, each record at most 16 KiB; the
  rest is dropped and counted in one `plugin <id>: N records dropped (rate or
  size budget)` record. One plugin cannot rotate the journal out from under the
  daemon in minutes; at the full budget it takes about two hours.
- A plugin's crash record is written by the daemon. Its last 4 KiB of output is
  stripped of terminal escapes, cut at a line boundary so no half-line of a
  secret survives the cut, redacted, and kept only in `stderr_tail`.
- `trinetra-web` holds the full-grant token, as before. Its records are capped
  at 600 a minute after repeats are folded, so a client that makes one line
  repeat on every request does not use up the budget. They are filed under
  `web`, stamped with the daemon's host and version, and redacted, and fields
  carrying output or command lines are dropped.
- Fleet children are untrusted input. See
  [Fleet: Errors from the children](13-fleet.md#errors-from-the-children): the
  master sets the host from the authenticated node, scopes the `err_id` to the
  node so a child cannot merge into or change another group, strips tails and
  command lines, redacts again and rate-limits each node.

**The redactor is best effort.** It replaces known token shapes (GitHub,
GitLab, Slack, AWS, Google and Telegram tokens, JWTs, PEM blocks), the values
of `Authorization`, cookie and API-key headers, `user:password@` in URLs,
values of keys named like `password`, `token`, `secret` or `api_key`, password
flags of `curl`, `mysql` and `sshpass`, and long random-looking strings. It
runs in linear time on any input. It cannot know a secret that has no
recognisable shape or name, or one a writer split across two fields; such a
secret can reach the journal and, if a plugin can read it, that plugin. It
also redacts things that only look secret, such as a container's 64-character
id.

**`errors.read`.** A plugin that holds `errors.read` (tier medium, read,
host_api 1.4) can call `Plugin.Errors` and `Plugin.Error`. Its consent line
is: "can read Trinetra's error reports from all components and fleet nodes,
which may include host names and file paths; secrets are redacted on a
best-effort basis". It
reads every component's records, other plugins' and the fleet's children's
included, because a plugin that files bug reports needs them.

- It sees: groups (id, component, level, message, hosts, count, first and
  last seen), and for one group the stack of the latest occurrence (at most
  16 KiB) and up to 5 recent occurrences with their remaining fields. Also the
  host's Trinetra version, OS, architecture and isolation tier.
- It never sees: command lines (`argv`), command output (`stderr_tail`,
  `stdout_tail` and any other tail), Docker's error text from a broker
  failure, or any field whose name contains, among others, `token`, `pass`, `secret`, `key`,
  `auth`, `cookie`, `session`, `env`, `cmd`, `stdout`, `stderr` or `output`.
  Every message, stack and remaining value goes through the redactor first.
  A crash is visible only as its journal record; crash reports and their
  goroutine dumps are not readable.
- It is limited to 100 groups a call and 120 calls a minute, and an `err_id`
  that is not 12 hex characters is refused before anything is read.
- A plugin without the grant gets a permission error and nothing is read.

Every plugin, granted or not, may send its own errors with
`Plugin.ReportError`; it reads nothing.

**Link widgets.** A plugin's panel can show links (the `link` widget,
host_api 1.4), for example to open an issue. The web UI shows a link only
when its URL starts with `https://`, is at most 8,192 bytes, has a real host
name (no IP address, no user name or password, at most 253 bytes), and
contains no space, control character or backslash. A URL that carries
something the redactor would remove is refused, so a plugin cannot smuggle a
secret out in a prefilled link. Labels and text may not contain bidi
overrides or C1 controls, so a label cannot reorder the host shown beside it.
Each link opens in a new tab with `rel="noopener noreferrer nofollow"`, and
the button shows the destination host, in punycode when it is not plain ASCII,
so a lookalike host is visible. A widget that breaks any rule turns into the
plugin's error card. The link is plain HTML, so the content security policy
is unchanged.

### Control socket

Plugins reach the daemon through `/run/trinetra/control.sock`: the directory
is `0700` root and the socket `0600`, and every connection's opening hello
must carry a per-launch random token (compared in constant time) read from
the root-only `/run/trinetra/token`,
regenerated at every daemon start. If the token cannot be generated or
written, the daemon logs it and serves the socket on file permissions alone
rather than crash-looping. See
[Architecture: The control socket](02-architecture.md#the-control-socket).

### Secrets

- `/etc/trinetra/config.json` is written `0600`, root-owned, with an atomic
  replace.
- Secret keys (`telegram.token`, `update.github_token`) are never shown in
  the clear: `config get` prints `(set)` / `(not set)` and the full-config
  display does the same. The web config page never renders
  `update.github_token` back, and its audit entries record only `(set)` /
  `(not set)`.
- `update.github_token`, needed only while the release repository is
  private, should be a read-only token. The GitHub client sends it only to
  the GitHub API and drops it on the redirect to GitHub's download storage.
- Release signing keys never appear in output: `trinetra-release keygen`
  prints only the public key and fingerprint.

### Audit logs

- **Web UI changes** (config, channels, users, alert acks):
  `/var/lib/trinetra/audit.jsonl`, with the acting account.
- **Fleet changes** (nodes, tokens, silences, routing, managed config,
  incident acks): the fleet audit log, shown at `/fleet/audit`.
- **Updates** (apply and rollback starts, guard commits and rollbacks):
  `/var/lib/trinetra/update/audit.jsonl`, or the fleet audit log on a master.
- **Plugins** (install, consent, settings, every action run, and refusals by
  the grant, ticket, protected set and limits):
  `/var/lib/trinetra/plugins/audit.jsonl`, rotated at 8 MiB with three old
  files kept, under a file lock shared by every writer. A failed write or
  rotation refuses the action.

### A small, stdlib-only core

The `trinetra` daemon, including every line of update verification, is
built from the Go standard library only; a test
(`TestDefaultBuildIsStdlibOnly`) fails the build if a third-party package ever
creeps into it. The plugins (`trinetra-web`, `trinetra-ctl`) and the
maintainer-only `trinetra-release` tool carry their own dependencies, outside
the core.

## Reporting a vulnerability

Please do not open a public issue for a security problem. See
[SECURITY.md](../../SECURITY.md) for how to report one privately (GitHub's
["Report a vulnerability"](https://github.com/InfoDiveLabs/trinetra/security/advisories/new)
under this repository's Security tab), what to include, and what to expect.
A confirmed fix ships as a normal signed release; the advisory follows once
hosts can update.

---

[Previous: Fleet mode](13-fleet.md) | [Handbook index](README.md) | [Next: Plugins](15-plugins.md)
