#!/usr/bin/env bash
# check-sdk-tag.sh -- refuse a release while sdk/ is ahead of its newest sdk/v* tag.
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT" || exit 2

tag=$(git tag -l 'sdk/v*' --sort=-v:refname | head -n 1)
if [ -z "$tag" ]; then
	echo "no sdk/v* tag exists" >&2
	exit 1
fi
version=${tag#sdk/}

changed=$(git diff --name-only "$tag" HEAD -- sdk/ | grep -E '^sdk/go\.mod$|\.go$' | grep -vE '_test\.go$')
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
