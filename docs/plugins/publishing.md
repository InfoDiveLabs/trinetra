# Publishing to the registry

Once your plugin works locally (see the [authoring guide](authoring.md)), you can offer it to every Trinetra user by adding it to the public registry, [InfoDiveLabs/trinetra-plugins](https://github.com/InfoDiveLabs/trinetra-plugins). First-party plugins are not submitted to the registry by pull request; they are published from Trinetra releases. This page is for third-party authors. Plugins in the registry show up as **verified** in `trinetra plugin catalog` and the Integrations page. This page is the author's view of the process. The registry's [CONTRIBUTING.md](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/CONTRIBUTING.md) holds the checklist and local workflow, and is the source of truth; read it first.

You do not have to publish. Anyone can distribute a plugin as a package file or an `https://` URL, but hosts then treat it as **unverified** and show operators a risk warning (see the [operator chapter](../handbook/15-plugins.md#verified-and-unverified)).

## The flow

1. **Prepare.** Copy [`plugins/_template`](https://github.com/InfoDiveLabs/trinetra-plugins/tree/main/plugins/_template) to `plugins/<id>` in a fork of the registry and implement it. Keep to the checklist: a valid manifest that the binary embeds, only the permissions you use (each with a `permission_reasons` entry, which `trinetra plugin lint --fix` writes into a generated Permissions section of your README), `publisher`, a `description` of at most 160 characters, an SPDX `license` and a `homepage` that links to the source, standard library and the plugin SDK only, timeouts on every outbound call, and `binaries: []` in source. A published version is immutable, so fixes ship as a new `version`.
2. **Open a pull request.** CI (`pr.yml`) runs `go vet`, `go test` and `go build` for linux on amd64, arm64 and arm, validates the manifest and its `host_api` range, lints the plugin with every warning counted as an error (the same rules as `trinetra plugin lint --registry`), builds the binary and checks that `<binary> manifest` matches your `plugin.json`, and checks the binaries hash. Pull request builds have no access to signing secrets.
3. **Review.** A maintainer reads the code and the permissions you ask for. Expect questions about anything broader than your features need, undeclared network use, missing timeouts, and unclear publisher identity. The criteria are listed in CONTRIBUTING.md and in the maintainers' [MAINTAINING.md](https://github.com/InfoDiveLabs/trinetra-plugins/blob/main/MAINTAINING.md).
4. **Merge.** On merge to `main`, the registry's `release.yml` builds each new plugin version, writes the binary hashes into `plugin.json`, signs it with the CI key and prepares a draft release `<id>-v<version>`. Nothing is public yet.
5. **Maintainer co-signature.** A maintainer checks the draft against the pull request they reviewed and signs it with the offline maintainer key. You do not do anything in this step, and it can take a while, since it is a deliberate human action.
6. **Index.** `release.yml` then packages each platform, refuses anything whose two signatures do not verify against the Trinetra release keys, publishes the release and signs a new catalog index. It also re-signs the index before it goes stale (at least weekly). If a step stalls, maintainers restart it with `gh workflow run release.yml -R InfoDiveLabs/trinetra-plugins`. Hosts pick it up on their next refresh (about daily), or at once with `trinetra plugin catalog --refresh`.

Nothing reaches the verified catalog without a maintainer signature.

## Updating and withdrawing

- **New version:** change `version` in `plugin.json` and open another pull request. If the new version asks for more permissions, operators have to consent again before it takes effect, so explain why in the pull request and the README.
- **Withdrawing a bad version:** maintainers revoke it in the registry. Hosts stop a revoked plugin on their next catalog refresh. Report a problem with your own plugin to the maintainers promptly.

## Verifying your build before you submit

```bash
trinetra-registry check -dir plugins/<id>      # manifest, registry lint rules (warnings are errors) and the embedded manifest
trinetra-registry check -dir plugins/<id> -catalog capabilities   # required when the plugin provides or requires a capability
trinetra plugin lint plugins/<id>              # the same rules with warnings shown as warnings
scripts/build-all.sh /tmp/build <id>           # vet, test, build and hash, like CI
sudo trinetra plugin dev /tmp/build/<id>       # run it on a local daemon
```

These commands, and how to get `trinetra-registry`, are described in CONTRIBUTING.md.

## Capabilities

A plugin that provides a capability ships its contract in `contracts/`. The registry checks that the contract equals the catalog's entry (or, for a new capability, adds it to `capabilities/` after review), that a new minor only adds to the previous one, and that a verified plugin's mandatory requirements have a verified default provider. See [Capabilities](capabilities.md#proposing-a-capability) and run `trinetra plugin lint --registry --catalog <registry>/capabilities plugins/<id>` from a local checkout of the registry to check it first.

See also: the [manifest reference](manifest-reference.md) for every `plugin.json` rule and [permissions](permissions.md) for what each permission grants.
