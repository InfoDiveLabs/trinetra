#!/usr/bin/env bash
# Usage: curl -fsSL 'https://go.dev/dl/?mode=json' | scripts/check-go-latest.sh [go.mod]
set -euo pipefail

gomod="${1:-go.mod}"

latest=$(jq -r 'map(select(.stable == true)) | .[0].version // empty' | sed 's/^go//')
if [ -z "$latest" ]; then
  echo "::error::no stable Go release in the input" >&2
  exit 1
fi

mod=$(sed 's://.*$::' "$gomod")
want=$(printf '%s\n' "$mod" | sed -n 's/^toolchain[[:space:]]\{1,\}go\([0-9][^[:space:]]*\).*/\1/p' | head -1)
if [ -z "$want" ]; then
  want=$(printf '%s\n' "$mod" | sed -n 's/^go[[:space:]]\{1,\}\([0-9][^[:space:]]*\).*/\1/p' | head -1)
fi
if [ -z "$want" ]; then
  echo "::error::no go or toolchain directive in $gomod" >&2
  exit 1
fi

if [ "$want" = "$latest" ]; then
  echo "go.mod is on $want, latest stable Go is $latest"
  exit 0
fi

echo "::error::go.mod is on $want, latest stable Go is $latest. Bump go.mod and sdk/go.mod, tag a new sdk/vX.Y.Z (the release guard counts sdk/go.mod), and open a registry PR moving .go-version" >&2
exit 1
