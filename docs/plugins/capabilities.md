# Capabilities

Plugins can build on each other. A plugin that provides a **capability** offers data and services to other plugins; a plugin that **requires** one uses them. The two never know each other by name: a consumer asks for `checks@1`, and any plugin that provides `checks@1` can answer. Every read and call goes through the Trinetra host, so each plugin stays in its own sandbox with no shared files or sockets.

The first use is built in. `uptime` (0.4.0) provides `checks@1`, and `slo` (0.3.0) optionally requires it so an objective can track an uptime check with `series=checks:<name>`. Both declare host_api `^1.2`.

## Contracts

A capability has a published, versioned **contract**: a JSON file named `<name>@<major>.json` that lists the series the provider publishes and the methods it serves, with request and response schemas. The host enforces it at runtime, so a consumer sees only what the contract names.

```json
{
  "capability": "checks@1",
  "minor": 0,
  "title": "Service checks",
  "description": "Results of up/down checks against network targets.",
  "series": [
    {"pattern": "check.<name>.up", "unit": "bool", "description": "1 when the last run succeeded", "since": 0},
    {"pattern": "check.<name>.latency_ms", "unit": "ms", "since": 0}
  ],
  "services": [
    {"method": "list", "description": "All configured checks", "since": 0,
     "request": {"type": "object", "properties": {}},
     "response": {"type": "object", "properties": {"checks": {"type": "array", "maxItems": 100,
       "items": {"type": "object", "properties": {"name": {"type": "string"}, "kind": {"type": "string"}, "target": {"type": "string"}}}}}}}
  ]
}
```

| Field | Rule |
|---|---|
| `capability` | `name@major`; the name matches `^[a-z][a-z0-9-]{1,31}$`, the major is a positive integer. |
| `minor` | The contract's minor version, 0 to 9999. |
| `title`, `description` | Title 1-64 characters, description at most 280. Shown on the consent and plugin pages. |
| `requires_permissions` | Read permissions that protect the host data the contract passes on (see [Permissions and anti-laundering](#permissions-and-anti-laundering)). |
| `series` | Up to 64 patterns. Each has `pattern`, optional `unit` and `description`, and `since`. |
| `services` | Up to 64 methods. Each has `method` (`^[a-z][a-z0-9_]{0,31}$`), `request` and `response` schemas (both required), optional `since`, `description` and its own `requires_permissions`. |

The contract file is at most 64 KiB and is decoded strictly. Request and response schemas use a small JSON Schema subset: `type` (`object`, `array`, `string`, `number`, `integer` or `boolean`), `properties`, `required`, `items`, `enum`, `additionalProperties`, `maxItems` and `maxLength`.

**Series names are an identity mapping.** A contract series name is exactly the name the provider publishes, with its `plugin.<id>.` prefix removed; a provider cannot rename series. In a pattern, `<name>` matches any non-empty text, dots allowed, between the fixed prefix and suffix, so `check.<name>.up` matches `check.web.prod.up` with name `web.prod`. A pattern has exactly one `<name>`, and two patterns in one contract may not overlap. A consumer asks for a pattern with `<name>` or `*`, or for one literal name.

**Minor versions only add.** `since` is the minor that introduced a series or method. A newer minor may add series, methods and optional fields, and may not remove or retype anything, add a required request field, or change `requires_permissions`. A consumer can require a floor, `checks@1.2`; binding refuses a provider whose contract minor is lower, and a call to a method newer than the provider's minor fails with `ErrUnavailable` ("provider implements checks@1.0, method needs 1.2").

## Providing a capability

1. Put `contracts/<name>@<major>.json` in the plugin directory for each capability.
2. Declare it in `plugin.json`: `"provides": ["checks@1"]` (at most 8) with `"host_api": "^1.2"`.
3. Serve every method of the contract:

```go
p.Serve("checks@1", "list", func(ctx context.Context, caller string, req json.RawMessage) (any, error) {
    return map[string]any{"checks": listChecks()}, nil
})
```

The handler receives the caller's plugin id, set by the host and never by the consumer, so a provider can scope its answers. Return an error to reply with one. A contract method with no handler answers "method not served" and counts against your health (lint reports it as `cap-unserved`). Publish the series the contract promises under their ordinary names with `Publish`.

`trinetra-registry hash` fills `contracts` in the packaged manifest: a map from each `provides` entry to the sha256 of its contract. That pins the contract to the signed manifest. The host refuses a package whose contract files do not match, and checks the hash again whenever it loads a contract. Leave `contracts` out of the source `plugin.json`. Providing a capability needs no permission of its own.

## Requiring a capability

Declare the requirement in `plugin.json`:

```json
"host_api": "^1.2",
"requires": [{"capability": "checks@1", "optional": true}]
```

A requirement is mandatory unless `optional` is true, and a mandatory one blocks enabling the plugin until it is bound. A plugin cannot require a capability it provides, and mandatory requirements may not form a cycle.

In code, read series and call services through the SDK:

```go
series, truncated, err := p.CapSeries("checks@1", "check.<name>.up", from, to, 0) // map of contract name to points
var out struct{ Checks []struct{ Name, Kind, Target string } }
err = p.Call(ctx, "checks@1", "list", struct{}{}, &out)
```

`CapSeries` returns points keyed by contract name, never by the provider's own key, for the provider's node only; `from`, `to` and `res` mean the same as for `Series`. At most 500 series come back per call and the reply is also limited to the host message size; when the host dropped any, `truncated` is true, and a single series too large for one reply fails with a "narrow the time range" error. It needs no `metrics.read`, since provider data is not host metrics.

Treat unavailability as a normal state. A consumer whose provider is stopped, disabled or missing gets `ErrUnavailable` with a reason such as "checks@1 is not available: no provider installed" or "provider uptime is disabled". Report it in your status (`slo` says `waiting for checks@1`) and keep running.

### Errors and limits

| Error | Meaning |
|---|---|
| `ErrUnavailable` | No bound, running provider, or the provider's contract is too old for the method. |
| `ErrProvider` | The provider's handler failed (its message reaches the consumer truncated to 512 bytes), or its response did not match the contract or exceeded 256 KiB. |
| `ErrDeadline` | The provider did not answer in time. |
| `ErrRateLimited`, `ErrBusy` | A limit below was hit. |
| `ErrTooLarge` | The request exceeded the payload limit. |
| `ErrPermissionDenied` | The caller lacks a permission the contract or method requires, or the plugin did not declare the capability in `requires`. |

A request that does not match the contract's request schema is refused by the host before the provider sees it.

| Limit | Value |
|---|---|
| Timeout per call | 10 seconds |
| Request and response size | 256 KiB each |
| Rate | 120 calls a minute per consumer and capability (series reads count too) |
| In flight | 4 per consumer and provider |

Calls to providers use their own concurrency pool, separate from slot rendering and alert delivery, so a busy consumer cannot starve a channel plugin. Breaches are counted on the provider's health. The counters live in memory and reset when the daemon restarts.

## Bindings

The host keeps one binding per consumer and capability, mapping it to a provider plugin.

- **Auto-bind.** A provider is an installed, enabled, **verified** plugin that declares the capability, running or not. When exactly one exists, the consumer is bound to it. When several do, the requirement shows the state `choose` until an admin picks.
- **Community providers are never auto-bound.** An unverified provider needs an explicit bind.
- **Choosing.** In the web UI, the plugin page has a **Uses** panel with a provider selector. From the CLI:

```bash
sudo trinetra plugin bind slo checks@1 uptime     # <consumer> <capability> <provider>
trinetra plugin status slo                        # requires: checks@1: bound (uptime)
```

  A binding is recorded in the audit log and survives upgrades. It never changes silently: if the bound provider is removed, the binding is cleared and the auto-bind rules apply again, and the plugin page and audit log say if another provider takes over. Rebinding to a provider with the same contract needs no new consent from the consumer.
- **States.** `trinetra plugin status` and the web page show each requirement as `bound`, `unbound` (with the reason) or `choose`; a requirement bound to an unverified provider is marked `unverified`.

The **Provides** panel lists each capability a plugin offers and who uses it.

## Installing a plugin that needs a provider

Installing a consumer resolves its mandatory requirements, to a depth of 3, and shows one plan.

- A capability already provided by an installed verified plugin is bound to it; nothing more to install.
- Otherwise the registry catalog names a `default_provider`. When it is a verified registry plugin it joins the plan.
- A community provider is never installed for you. If one is installed and enabled, the plan notes that you choose it with `trinetra plugin bind`.
- With no verified provider the install fails with "checks@1 has no verified provider; install one first", listing the providers the catalog knows. A cycle of mandatory requirements is refused with the cycle printed.
- Optional requirements are never installed for you; install a provider yourself when you want one.

On the CLI, the command prints what it will also install and asks first:

```
$ sudo trinetra plugin install <consumer>
also installs: Uptime 0.4.0 (provides checks@1) — asks for: net.outbound, metrics.publish, ...
Install these first? [y/N]
```

Scripts pass `--yes` to answer for the providers (`trinetra plugin install <consumer> --yes`). The providers are installed before the consumer, then you enable each one as usual (the permissions are listed once, with the same consent as any other plugin); the web UI shows the same plan on one page and installs and enables every step once you confirm. Each step is pinned to the package that was shown, so a changed package is refused.

### Disabling and removing a provider

- **Disable** is allowed; the CLI and web warn with the list of consumers first. Mandatory consumers show `waiting for <capability>`, and nothing is disabled for you.
- **Remove** is refused while an enabled consumer has a mandatory requirement bound to this provider and no other verified provider could take over. The message lists the consumers: "uninstall them first or use --force". `trinetra plugin remove <id> --force` (the web UI offers a button) disables those consumers first, and records it in the audit log.
- **An update** that drops a `provides` entry that consumers use is held as a pending update, like new permissions, with the affected consumers listed.

## Consent

- The consumer's consent screen lists what it uses: "Uses Service checks from Uptime", or "Uses checks@1: no provider is bound yet". The provider's lists "Provides Service checks to other plugins you approve".
- An update that adds a requirement or a capability goes through the same re-consent as new permissions.
- A verified consumer bound to a community provider works, and both plugin pages show "uses an unverified plugin for Service checks".

### Permissions and anti-laundering

A plugin can never gain access through a provider that its own permissions would not allow.

- A contract's top-level `requires_permissions` lists the **read permissions that protect the host data** the contract passes on, never the permissions the provider needs to do its job. Only `metrics.read`, `alerts.read`, `docker.read`, `logs.read`, `fleet.read` and `hw.gpu` are allowed there. A contract built from Docker data lists `docker.read`; `checks@1` lists nothing, because probing a URL uses the provider's `net.outbound` but the results are not host data. A consumer must itself hold these permissions, and lint requires them in its `permissions` (`cap-perm`).
- A single service method may also list `requires_permissions`, including action permissions: every caller must hold them.
- **Unofficial contracts.** A contract is official when its provider is verified (the signed manifest pins its hash and the registry checked it against the catalog), or when its hash equals the signed catalog's. For any other contract, a consumer must also hold every read permission the provider holds, or have been bound explicitly. An explicit binding covers the contract and the provider's read permissions as they were when the admin bound it: an update of the provider that changes either needs consent, lists the consumers to bind again, and until they are bound again they must hold the provider's read permissions themselves. The plugin page marks such a provider `community` and says "contract differs from the registry" when it differs from the catalog, or "not compared" when no catalog is available.

## The capabilities catalog

The registry keeps the canonical contracts in `capabilities/` (one directory per `<name>@<major>` with a file per minor and a `meta.json` naming the `default_provider`), reviewed like plugins, and publishes them signed, as a separate file, `capabilities.json` with `capabilities.json.sig`, next to the plugin index. Hosts fetch and cache it with the index, about once a day. It is separate so older hosts, which reject unknown index fields, never see it.

Each entry has the capability, its `default_provider`, the providers the registry knows and every published minor with its contract hash. `default_provider` lives only in the catalog and never inside a contract. The catalog carries a `serial` and the `index_serial` it was built with. A host refuses a catalog with a lower serial than one it has seen, one that has expired, and, when it fetches one, one built against an older index than the one it just fetched. At start a host loads its cached catalog after checking the signature, the serial and the expiry; the index check waits for the next refresh. A refused or failed refresh keeps the last verified catalog until it expires, so a host that cannot reach the registry keeps comparing contracts with that catalog. With no catalog at all (none cached, or the cached one expired) unverified providers are treated as unofficial, and the plugin page says the contract was not compared with the registry rather than that it differs. The catalog uses its own signature prefix, so an index signature is never valid for a catalog.

## Lint

`trinetra plugin lint` runs the capability rules; pass `--catalog <dir>` (with `--plugins <dir>` when the plugin's parent is not the registry's `plugins/` directory) to compare against a local checkout of the registry's `capabilities/`. Without a catalog the plugin's own contracts are used.

| Rule | Meaning |
|---|---|
| `cap-unknown` | A `provides` or `requires` entry, or a `Call` or `Serve` reference, is not in the catalog or the plugin's contracts, names a method the contract lacks, or is not declared in `requires` (an error). |
| `cap-contract-missing` | A provided capability has no `contracts/<name>@<major>.json`. |
| `cap-contract-drift` | A provider's contract differs from the catalog's, or is not backward compatible with an older catalog minor. |
| `cap-unserved` | A contract method has no `p.Serve` call in the source. |
| `cap-unused` | A requirement has no `Call` or `CapSeries` use (a warning locally). |
| `cap-self` | A plugin requires a capability it provides. |
| `cap-api` | `provides` or `requires` without host_api `^1.2`. |
| `cap-perm` | A required contract needs a permission the plugin does not declare. |
| `cap-dynamic` | A `Call` or `Serve` whose capability or method is not a string literal, so it cannot be checked (a warning). |
| `cap-default-verified` | Registry only: a mandatory requirement's capability has no verified default provider. |
| `cap-catalog` | Registry only: the plugin provides or requires a capability but no catalog was given. In registry mode every provided contract, at its exact minor, must be in the catalog (`cap-unknown`). |

The host applies `cap-contract-missing`, `cap-self` and `cap-api` at install, plus the contract shape rules.

## Fleet push

Pushing a consumer from a fleet master sends the whole plan. Providers a node needs show once in the confirmation, and each node resolves them against its own installed plugins: it never overrides a provider the node already uses. `trinetra plugin push` asks "Install these providers on each node too?" and `--yes` answers for it in scripts; the web push form has a checkbox listing them. The confirmation is bound to a digest of the providers, so the master and nodes agree on what was approved. A node that cannot install a provider (host_api too old, or the install is refused) fails that push as a whole with the reason, and the other nodes carry on.

## Proposing a capability

A capability is official once its contract is in the signed catalog. To propose one, open a pull request in the [registry](https://github.com/InfoDiveLabs/trinetra-plugins) that adds `capabilities/<name>@<major>/<minor>.json` and a `meta.json` with the `default_provider`, together with a provider that serves it. A maintainer reviews the new contract like a new plugin. Keep a first contract small: series and methods you can keep supporting, because a major version never loses anything.

Until a contract is in the catalog, a plugin may still ship it for its own consumers; hosts treat it as unofficial (above).
