#!/usr/bin/env bash
# test-check-sdk-tag.sh -- exercise check-sdk-tag.sh in a throwaway repository.
set -uo pipefail

SRC=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp" || exit 2

git init -q .
git config user.email t@example.invalid
git config user.name t
mkdir scripts sdk
cp "$SRC/check-sdk-tag.sh" scripts/
printf 'module example.invalid/x\n\ngo 1.27.5\n\nrequire github.com/InfoDiveLabs/trinetra/sdk v0.1.0\n' >go.mod
printf 'module github.com/InfoDiveLabs/trinetra/sdk\n\ngo 1.27.5\n' >sdk/go.mod
printf 'package sdk\n' >sdk/a.go
printf 'readme\n' >sdk/README.md
git add -A
git commit -qm base

fails=0
expect() {
	local want=$1 name=$2
	bash scripts/check-sdk-tag.sh >/dev/null 2>&1
	local got=$?
	if [ "$got" -ne "$want" ]; then
		echo "FAIL: $name: exit $got, want $want" >&2
		fails=$((fails + 1))
	else
		echo "ok: $name"
	fi
}

expect 1 "no tag"
git tag sdk/v0.1.0
expect 0 "at the tag"

printf 'changed\n' >sdk/README.md
printf 'package sdk\n' >sdk/x_test.go
git add -A
git commit -qm docs-and-tests
expect 0 "README and _test.go changed"

printf 'package sdk\n\nvar A = 1\n' >sdk/a.go
git commit -qam source
expect 1 "sdk .go changed"
git reset -q --hard HEAD~1

printf 'module github.com/InfoDiveLabs/trinetra/sdk\n\ngo 1.27.6\n' >sdk/go.mod
git commit -qam gomod
expect 1 "sdk/go.mod changed"
git reset -q --hard HEAD~1

git tag sdk/v0.2.0
expect 1 "go.mod requires another version"
sed -i.bak 's#sdk v0.1.0#sdk v0.2.0#' go.mod && rm go.mod.bak
git commit -qam bump
expect 0 "go.mod names the newest tag"

git tag sdk/v0.10.0
sed -i.bak 's#sdk v0.2.0#sdk v0.10.0#' go.mod && rm go.mod.bak
git commit -qam bump2
expect 0 "version order, not text order"

[ "$fails" -eq 0 ] || exit 1
