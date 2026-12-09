#!/usr/bin/env bash
# check-sdk-module.sh -- enforce the sdk/ module boundary.
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$ROOT" || exit 2
fail=0

if grep -nE '^[[:space:]]*(require|replace|toolchain)([[:space:]]|$)' sdk/go.mod; then
	echo "sdk/go.mod must not contain require, replace or toolchain lines" >&2
	fail=1
fi

if find sdk -name '*.go' -print0 | xargs -0 grep -nE 'github\.com/InfoDiveLabs/trinetra/' | grep -vE 'github\.com/InfoDiveLabs/trinetra/sdk(/|")'; then
	echo "files under sdk/ must not import trinetra packages outside sdk/" >&2
	fail=1
fi

if git ls-files | grep -E '(^|/)go\.work(\.sum)?$'; then
	echo "go.work must not be committed" >&2
	fail=1
fi

exit "$fail"
