#!/usr/bin/env bash
# Usage: scripts/check-plugin-versions.sh [base-tag [bump-check args...]]
# Fails when a first-party plugin changed since base-tag (default: newest v* tag) without a higher version.
# An empty base-tag means the default. Pass -ids after the tag to print only the plugin ids.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

base=${1:-}
[ "$#" -gt 0 ] && shift
if [ -z "$base" ]; then
	base=$(git -c versionsort.suffix=- tag -l 'v*' --sort=-v:refname | head -n1)
fi
if [ -z "$base" ]; then
	echo "no v* tag found; nothing to compare"
	exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
git archive "$base" go.mod plugins | tar -x -C "$tmp"
go build -o "$tmp/trinetra-registry" ./cmd/trinetra-registry
"$tmp/trinetra-registry" bump-check -base "$tmp" -head "$root" "$@"
