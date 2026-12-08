#!/usr/bin/env bash
# Usage: scripts/build-plugin.sh <plugin-id> [out-dir]
# Env:   PLUGIN_MATRIX=1  also build linux amd64/arm64/arm (default: host os/arch only)
# Builds plugins/<id> into <out-dir>/<id>/ (default dist/plugins), fills hashes in plugin.json.
# The result is ready for trinetra-registry sign and package.
# Env:   SIGN=testkeys    also sign plugin.json with the CI and maintainer TEST keys and package each
#                         platform into <out-dir>/packages/. Only hosts built with -tags trinetra_testkeys
#                         trust these signatures; production hosts report the package as unsigned.
set -euo pipefail

id=${1:?usage: build-plugin.sh <plugin-id> [out-dir]}
root=$(cd "$(dirname "$0")/.." && pwd)
out=${2:-$root/dist/plugins}
src="$root/plugins/$id"
[ -d "$src" ] || { echo "no such plugin: $id" >&2; exit 1; }

case "${SIGN:-}" in
'' | testkeys) ;;
*) echo "SIGN must be empty or testkeys, got ${SIGN}" >&2; exit 1 ;;
esac

mkdir -p "$out"
out=$(cd "$out" && pwd)
build="$out/$id"
rm -rf "$build"
mkdir -p "$build"

reg="$out/trinetra-registry"
regtags=()
[ "${SIGN:-}" = testkeys ] && regtags=(-tags trinetra_testkeys)
(cd "$root" && go build ${regtags[@]+"${regtags[@]}"} -o "$reg" ./cmd/trinetra-registry)
# Without CATALOG (a capabilities source dir), check against one built from this repo's own contracts.
catalog=${CATALOG:-}
if [ -z "$catalog" ]; then
	catalog="$out/capabilities"
	rm -rf "$catalog"
	mkdir -p "$catalog"
	for c in "$root"/plugins/*/contracts/*.json; do
		[ -e "$c" ] || continue
		owner=$(basename "$(dirname "$(dirname "$c")")")
		key=$(basename "$c" .json)
		minor=$(sed -n 's/^ *"minor": *\([0-9][0-9]*\).*/\1/p' "$c" | head -1)
		mkdir -p "$catalog/$key"
		cp "$c" "$catalog/$key/${minor:-0}.json"
		printf '{"default_provider": "%s"}\n' "$owner" > "$catalog/$key/meta.json"
	done
fi
"$reg" check -dir "$src" -catalog "$catalog" -plugins "$root/plugins"

platforms=("$(go env GOOS)/$(go env GOARCH)")
if [ "${PLUGIN_MATRIX:-}" = 1 ]; then
	platforms=(linux/amd64 linux/arm64 linux/arm)
fi

for p in "${platforms[@]}"; do
	os=${p%/*}
	arch=${p#*/}
	dir="$build/bin/$os-$arch"
	mkdir -p "$dir"
	(cd "$root" && CGO_ENABLED=0 GOOS=$os GOARCH=$arch GOARM=7 go build -trimpath -o "$dir/trinetra-plugin-$id" "./plugins/$id")
done

cp "$src/plugin.json" "$build/plugin.json"
if [ -d "$src/files" ]; then
	cp -R "$src/files" "$build/files"
fi
if [ -d "$src/contracts" ]; then
	cp -R "$src/contracts" "$build/contracts"
fi
"$reg" hash -dir "$build" -manifest plugin.json

if [ "${SIGN:-}" = testkeys ]; then
	"$reg" sign-testkeys -dir "$build"
	version=$(sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "$build/plugin.json" | head -n 1)
	mkdir -p "$out/packages"
	for p in "${platforms[@]}"; do
		os=${p%/*}
		arch=${p#*/}
		pkg="$out/packages/$id-$version-$os-$arch.tgz"
		"$reg" package -dir "$build" -os "$os" -arch "$arch" -out "$pkg"
		echo "packaged $pkg (TEST-signed: verified only on a trinetra_testkeys build)"
	done
	rm -f "$reg"
	exit 0
fi

rm -f "$reg"
echo "built $build (sign plugin.json with trinetra-registry sign, then package)"
