# Trinetra plugin SDK

The Go API and tools for writing Trinetra plugins.

```
go get github.com/InfoDiveLabs/trinetra/sdk@v0.3.0
```

## Packages

| Package | Contents |
|---|---|
| `pluginsdk` | Author API: `Plugin`, `Serve`, host calls, widget builders, log follow |
| `pluginsdktest` | `FakeHost` and test helpers, including `Check` and `Catalog` |
| `protocol` | Wire frames, methods, request and response types, env names, errors, `host_api` version and minimums, widget and slot types, host data types |
| `manifest` | `Manifest`, `Decode`, `DecodeSource`, config schema and validation, `Permission` and the permission table, capability references, resources and scope validation |
| `capability` | `Contract`, `ParseContract`, `MatchSeries`, `ReadDir`, `CheckProvided`, `Catalog`, `DirCatalog` |
| `plugincheck` | The check engine behind `trinetra-plugin check`, `pluginsdktest.Check` and the daemon's install-time manifest lint |
| `plugincheck/srclint` | Source lint rules; the only package that imports `go/ast` |
| `cmd/trinetra-plugin` | The developer CLI |

Plugin tests may import the standard library and any `sdk/` package, normally `pluginsdk` and `pluginsdktest`, and never Trinetra `internal/` or `test/`.

## SDK version and `host_api`

Each SDK version speaks exactly one `host_api`. `host_api` is the wire contract between a plugin process and a host; the SDK version is the version of the Go API and tools.

| SDK version | `host_api` | First Trinetra release that serves it |
|---|---|---|
| v0.1.0 | 1.3 | the first release after the SDK split |
| v0.1.1 | 1.3 | same as v0.1.0 |
| v0.2.0 | 1.3 | same as v0.1.0 |
| v0.2.1 | 1.3 | same as v0.1.0 |
| v0.3.0 | 1.4 | 0.8.0-beta.2 |
| v0.4.0 | 1.5 | 0.8.0-beta.3 |

## Versioning

- Tags are `sdk/vMAJOR.MINOR.PATCH`. The first is `sdk/v0.1.0`.
- While the SDK is `v0`: a minor bump for any added API or any `host_api` minor bump; a patch bump for fixes. New tool flags and their `plugincheck` option fields may land in a patch; anything authors import (`pluginsdk`, `pluginsdktest`, `protocol`, `manifest`, `capability`) still needs a minor.
- Removing or changing exported API needs a deprecation cycle: add the new form, tag, migrate the registry, then remove in a later minor.
- After `v1`, a `host_api` major bump is an SDK major bump (`sdk/v2` import path).
- A Trinetra release tag is refused when `sdk/` has changed since the newest `sdk/v*` tag, so every released daemon has a tagged SDK and its `go.mod` names it.
- A plugin may declare a `host_api` floor older than its SDK's value if it uses nothing newer; `min_trinetra` states the oldest daemon it supports.
- `host_api` and the SDK version are two different things and both stay.

## Handbook

Authoring, manifest reference, permissions, capabilities, slots and publishing live in the plugin registry: https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/docs
