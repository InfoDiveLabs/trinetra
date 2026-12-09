#!/usr/bin/env bash
# Usage: scripts/bump-plugins.sh [plugin-id ...]
# Raises the patch number of each plugin's version in plugins/<id>/plugin.json.
# With no ids, bumps the plugins scripts/check-plugin-versions.sh reports. Refuses prerelease versions.
set -euo pipefail

cd "$(dirname "$0")/.."

if [ "$#" -gt 0 ]; then
	ids=("$@")
else
	ids=()
	status=0
	found=$(bash scripts/check-plugin-versions.sh "" -ids) || status=$?
	if [ "$status" -gt 1 ]; then
		echo "bump-plugins: check-plugin-versions.sh failed with status $status" >&2
		exit "$status"
	fi
	while IFS= read -r id; do
		[ -n "$id" ] && ids+=("$id")
	done <<<"$found"
fi

for id in ${ids[@]+"${ids[@]}"}; do
	f="plugins/$id/plugin.json"
	[ -f "$f" ] || { echo "bump-plugins: $f not found" >&2; exit 1; }
	cur=$(sed -n 's/^[[:space:]]*"version":[[:space:]]*"\([^"]*\)".*/\1/p' "$f" | head -n1)
	if ! [[ "$cur" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]; then
		echo "bump-plugins: $id: version \"$cur\" is not a plain x.y.z; edit $f by hand" >&2
		exit 1
	fi
	next="${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.$((BASH_REMATCH[3] + 1))"
	CUR=$cur NEXT=$next perl -pi -e 'if (!$d && s/("version"\s*:\s*")\Q$ENV{CUR}\E"/$1$ENV{NEXT}"/) { $d = 1 }' "$f"
	echo "$id: $cur -> $next"
done
