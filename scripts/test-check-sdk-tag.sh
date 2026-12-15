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
gomod() {
	printf 'module example.invalid/x\n\ngo 1.27.5\n\n%s\n\nreplace github.com/InfoDiveLabs/trinetra/sdk => %s\n' "$1" "${2:-./sdk}" >go.mod
}
gomod 'require github.com/InfoDiveLabs/trinetra/sdk v0.1.0'
printf 'module github.com/InfoDiveLabs/trinetra/sdk\n\ngo 1.27.5\n' >sdk/go.mod
printf 'package sdk\n' >sdk/a.go
printf 'readme\n' >sdk/README.md
git add -A
git commit -qm base

fails=0
expect() {
	local want=$1 name=$2 msg=${3:-}
	local out
	out=$(bash scripts/check-sdk-tag.sh 2>&1)
	local got=$?
	if [ "$got" -ne "$want" ]; then
		echo "FAIL: $name: exit $got, want $want: $out" >&2
		fails=$((fails + 1))
	elif [ -n "$msg" ] && ! grep -qF -- "$msg" <<<"$out"; then
		echo "FAIL: $name: output lacks \"$msg\": $out" >&2
		fails=$((fails + 1))
	else
		echo "ok: $name"
	fi
}

expect 1 "no tag" "no sdk/v* tag"
git tag sdk/v0.1.0
expect 0 "at the tag"

git tag sdk/v0.9.0-rc1
git tag sdk/vfoo
git tag sdk/v01.2.3
expect 0 "pre-release and junk tags are ignored"
git tag -d sdk/v0.9.0-rc1 sdk/vfoo sdk/v01.2.3 >/dev/null

printf 'changed\n' >sdk/README.md
printf 'package sdk\n' >sdk/x_test.go
git add -A
git commit -qm docs-and-tests
expect 0 "README and _test.go changed"

printf 'package sdk\n\nvar A = 1\n' >sdk/a.go
git commit -qam source
expect 1 "sdk .go changed" "sdk/a.go"
git reset -q --hard HEAD~1

git mv sdk/a.go sdk/a_test.go
git commit -qm rename
expect 1 "a .go renamed to _test.go" "sdk/a.go"
git reset -q --hard HEAD~1

printf 'module github.com/InfoDiveLabs/trinetra/sdk\n\ngo 1.27.6\n' >sdk/go.mod
git commit -qam gomod
expect 1 "sdk/go.mod changed" "sdk/go.mod"
git reset -q --hard HEAD~1

git tag sdk/v0.2.0
expect 1 "go.mod requires another version" "go.mod requires sdk v0.1.0"
sed -i.bak 's#sdk v0.1.0#sdk v0.2.0#' go.mod && rm go.mod.bak
git commit -qam bump
expect 0 "go.mod names the newest tag"

git tag sdk/v0.10.0
sed -i.bak 's#sdk v0.2.0#sdk v0.10.0#' go.mod && rm go.mod.bak
git commit -qam bump2
expect 0 "version order, not text order"

printf 'module example.invalid/x\n\ngo 1.27.5\n\nrequire (\n\tgithub.com/InfoDiveLabs/trinetra/sdk v0.10.0\n)\n\nreplace github.com/InfoDiveLabs/trinetra/sdk => ./sdk\n' >go.mod
git commit -qam block
expect 0 "block-form require"
printf 'module example.invalid/x\n\ngo 1.27.5\n\nrequire (\n\tgithub.com/InfoDiveLabs/trinetra/sdk v0.2.0\n)\n\nreplace github.com/InfoDiveLabs/trinetra/sdk => ./sdk\n' >go.mod
git commit -qam block-wrong
expect 1 "block-form require, wrong version" "go.mod requires sdk v0.2.0"

gomod 'require github.com/InfoDiveLabs/trinetra/sdk v0.10.0' ../elsewhere
git commit -qam replace
expect 1 "wrong replace target" "replace"
gomod 'require github.com/InfoDiveLabs/trinetra/sdk v0.10.0'
printf 'module example.invalid/x\n\ngo 1.27.5\n\nrequire github.com/InfoDiveLabs/trinetra/sdk v0.10.0\n' >go.mod
git commit -qam no-replace
expect 1 "no replace" "replace"
gomod 'require github.com/InfoDiveLabs/trinetra/sdk v0.10.0'
git commit -qam fixed
expect 0 "replace restored"

git tag sdk/v0.11.0 "$(git rev-parse HEAD:go.mod)"
expect 2 "tag pointing at a blob" "not a commit"
git tag -d sdk/v0.11.0 >/dev/null
expect 0 "blob tag removed"

[ "$fails" -eq 0 ] || exit 1
