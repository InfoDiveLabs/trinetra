# Trinetra plugins

A plugin is a separate, signed program that extends Trinetra without touching the core. It runs as its own process under a sandbox, talks to the daemon over a local socket, and describes its UI as data that `trinetra-web` renders. The core binary stays standard-library only.

- **Writing a plugin.** The plugin author handbook lives in the registry: [InfoDiveLabs/trinetra-plugins `docs/`](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/docs). It covers authoring with `trinetra-plugin`, the manifest reference, permissions, capabilities, slots and widgets, and publishing.
- **The SDK.** The Go API and the `trinetra-plugin` developer CLI are the `github.com/InfoDiveLabs/trinetra/sdk` module in this repository. See [`sdk/README.md`](../../sdk/README.md) for its packages and versioning.
- **Running plugins.** Installing, granting permissions, dev mode and fleet pushes are in the handbook chapter [Plugins](../handbook/15-plugins.md).

Companion binaries that ship with Trinetra (`trinetra-ctl`, `trinetra-web`) are not plugins in this sense; see the [handbook](../handbook/plugins/README.md).
