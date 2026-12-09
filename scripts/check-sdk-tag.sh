#!/usr/bin/env bash
# check-sdk-tag.sh -- refuse a release while sdk/ is ahead of its newest sdk/v* tag.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT"

tags=$(git tag -l 'sdk/v*' --sort=-v:refname) || exit 2
tag=$(grep -E '^sdk/v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' <<<"$tags" | head -n 1 || true)
if [ -z "$tag" ]; then
	echo "no sdk/v* tag exists" >&2
	exit 1
fi
version=${tag#sdk/}

if ! git rev-parse --verify --quiet "$tag^{commit}" >/dev/null; then
	echo "$tag is not a commit" >&2
	exit 2
fi

diff=$(git diff --no-renames --name-only "$tag" HEAD -- sdk/) || {
	echo "cannot diff $tag against HEAD" >&2
	exit 2
}
changed=$(grep -E '^sdk/go\.mod$|\.go$' <<<"$diff" | grep -vE '_test\.go$' || true)
if [ -n "$changed" ]; then
	echo "sdk/ changed since $tag; tag a new sdk version first:" >&2
	echo "$changed" >&2
	exit 1
fi

required=$(awk '$1 == "require" && $2 == "github.com/InfoDiveLabs/trinetra/sdk" {print $3} $1 == "github.com/InfoDiveLabs/trinetra/sdk" && NF == 2 {print $2}' go.mod)
if [ "$required" != "$version" ]; then
	echo "go.mod requires sdk ${required:-<none>}, newest tag is $version" >&2
	exit 1
fi

if ! grep -qxF 'replace github.com/InfoDiveLabs/trinetra/sdk => ./sdk' go.mod; then
	echo "go.mod must contain: replace github.com/InfoDiveLabs/trinetra/sdk => ./sdk" >&2
	exit 1
fi
