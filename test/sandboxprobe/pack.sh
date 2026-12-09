#!/usr/bin/env bash
# Usage: test/sandboxprobe/pack.sh <source-dir> <out-dir> [manifest]
# An optional manifest replaces the plugin.json in the package (the binary keeps its embedded copy).
# Ships the plugin's files/ and contracts/ when present.
# Builds the plugin in <source-dir> for the host platform and writes an unsigned package, <out-dir>/<id>.tgz.
set -euo pipefail

src=$(cd "${1:?usage: pack.sh <source-dir> <out-dir>}" && pwd)
mkdir -p "${2:?usage: pack.sh <source-dir> <out-dir>}"
out=$(cd "$2" && pwd)
root=$(cd "$(dirname "$0")/../.." && pwd)
id=$(sed -n 's/^[[:space:]]*"id":[[:space:]]*"\([^"]*\)".*/\1/p' "$src/plugin.json" | head -n 1)
os=$(go env GOOS)
arch=$(go env GOARCH)
build="$out/build-$id"
reg="$out/trinetra-registry"

rm -rf "$build"
mkdir -p "$build/bin/$os-$arch"
(cd "$root" && go build -o "$reg" ./cmd/trinetra-registry)
(cd "$root" && CGO_ENABLED=0 go build -trimpath -o "$build/bin/$os-$arch/trinetra-plugin-$id" "$src")
cp "${3:-$src/plugin.json}" "$build/plugin.json"
for d in files contracts; do
	[ ! -d "$src/$d" ] || cp -R "$src/$d" "$build/$d"
done
"$reg" hash -dir "$build" -manifest plugin.json
"$reg" package -unsigned -dir "$build" -os "$os" -arch "$arch" -out "$out/$id.tgz"
rm -rf "$build" "$reg"
