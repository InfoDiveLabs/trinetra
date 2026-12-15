#!/usr/bin/env bash
# test-all-signals.sh -- check that interrupting scripts/test-all.sh stops every
# parallel suite and lets each suite's cleanup run. Uses stub suites (make ->
# bash -> foreground sleep, the same shape as make fleet-e2e -> run.sh ->
# docker compose), never Docker. Exit status is non-zero if any check fails.
#
#   scripts/test-all-signals.sh
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
W=$(mktemp -d)
FAILS=0
trap 'pkill -f "$W/" 2>/dev/null; rm -rf "$W"' EXIT

cat >"$W/stub.sh" <<'E'
#!/usr/bin/env bash
# Mimics test/docker/*/run.sh: an EXIT trap does the teardown, the work is a
# long foreground child.
name=$1 dir=$(dirname "$0")
cleanup() { sleep 1; echo cleaned >"$dir/$name.cleaned"; }
trap cleanup EXIT
STEP=x
#SIGTRAPS#
sleep 300 &
echo $! >"$dir/$name.sleeppid"
echo started >"$dir/$name.started"
wait
E
for f in fleet migration update; do
	t=$(grep -E "^trap '.*' (INT|TERM)$" "$ROOT/test/docker/$f/run.sh")
	[ "$(printf '%s\n' "$t" | wc -l)" -eq 2 ] || { echo "FAIL test/docker/$f/run.sh lacks INT and TERM traps"; FAILS=$((FAILS + 1)); }
	SIGTRAPS=$t
done
while IFS= read -r line; do
	if [ "$line" = "#SIGTRAPS#" ]; then printf '%s\n' "$SIGTRAPS"; else printf '%s\n' "$line"; fi
done <"$W/stub.sh" >"$W/stub.new" && mv "$W/stub.new" "$W/stub.sh"

cat >"$W/Makefile" <<E
fleet:
	bash $W/stub.sh fleet
migration:
	bash $W/stub.sh migration
update:
	bash $W/stub.sh update
E

mkdir -p "$W/bin"
printf '#!/bin/sh\necho "docker must not run in this test" >&2\ntouch "%s/docker.called"\nexit 99\n' "$W" >"$W/bin/docker"
chmod +x "$W/bin/docker"
PATH="$W/bin:$PATH"

check() {
	if [ "$2" = ok ]; then echo "  ok   $1"; else echo "  FAIL $1"; FAILS=$((FAILS + 1)); fi
}

# scenario NAME KILL_MODE: start test-all in its own process group, wait until
# all three stubs run, then signal it.
#   group   SIGINT to the whole group, as Ctrl-C does
#   leader  SIGTERM to test-all alone
scenario() {
	local label=$1 mode=$2 d="$W/$1" pid t i
	mkdir -p "$d"
	cp "$W/stub.sh" "$W/Makefile" "$d/"
	sed -i.bak "s#$W/stub.sh#$d/stub.sh#" "$d/Makefile"
	echo "scenario: $label"
	set -m
	TESTALL_SKIP="gofmt vet unit build images sdk" TESTALL_HISTORY="$d/history.tsv" \
		TESTALL_CMD_FLEET="make -f $d/Makefile fleet" \
		TESTALL_CMD_MIGRATION="make -f $d/Makefile migration" \
		TESTALL_CMD_UPDATE="make -f $d/Makefile update" \
		bash "$ROOT/scripts/test-all.sh" --out "$d/out" >"$d/stdout" 2>&1 &
	pid=$!
	set +m
	for ((i = 0; i < 100; i++)); do
		[ -f "$d/fleet.started" ] && [ -f "$d/migration.started" ] && [ -f "$d/update.started" ] && break
		sleep 0.1
	done
	[ -f "$d/update.started" ] || cat "$d/stdout" >&2
	[ -f "$d/update.started" ] && check "all suites started" ok || check "all suites started" bad
	if [ "$mode" = group ]; then kill -INT -- "-$pid"; else kill -TERM "$pid"; fi
	t=0
	while kill -0 "$pid" 2>/dev/null && [ "$t" -lt 100 ]; do sleep 0.2; t=$((t + 1)); done
	if kill -0 "$pid" 2>/dev/null; then
		check "test-all exits within 20s" bad
		kill -KILL -- "-$pid" 2>/dev/null
	else
		check "test-all exits within 20s" ok
	fi
	wait "$pid" 2>/dev/null
	[ "$?" -eq 130 ] && check "exit status 130" ok || check "exit status 130" bad
	local n
	for n in fleet migration update; do
		[ -f "$d/$n.cleaned" ] && check "$n cleanup ran" ok || check "$n cleanup ran" bad
		kill -0 "$(cat "$d/$n.sleeppid" 2>/dev/null)" 2>/dev/null && check "$n child gone" bad || check "$n child gone" ok
	done
	[ ! -e "$W/docker.called" ] && check "docker never invoked" ok || check "docker never invoked" bad
	pgrep -f "$d/" >/dev/null && check "no stray processes" bad || check "no stray processes" ok
	pkill -f "$d/" 2>/dev/null
}

scenario ctrl-c group
scenario sigterm leader

if [ "$FAILS" -ne 0 ]; then echo "$FAILS check(s) failed"; exit 1; fi
echo "all checks passed"
