#!/usr/bin/env bash
# test-all.sh -- run every check unattended and write a short summary.
#
#   scripts/test-all.sh [--quick] [--with-validate] [--serial | --pair] [--out DIR]
#
# Stages: gofmt, vet, unit (go test -race), sdk (the nested module), build, then the four Docker
# suites fleet-e2e, migration-e2e, update-e2e and rollout-e2e, and optionally
# validate (the older single-host Docker scenarios; off by default while issue #135
# keeps scenario 3 red). --quick stops after build (no Docker).
#
# The unit stage runs the registry-plugin e2e tests when TRINETRA_REGISTRY_DIR
# names a trinetra-plugins checkout, defaulting to ./registry when present.
#
# The Docker suites run concurrently by default: each has its own compose
# project, networks and image tag, and none publishes a fixed host port, so they
# cannot collide. --serial runs them one after another
# (the old behaviour); --pair runs fleet-e2e alongside migration-e2e then
# update-e2e then rollout-e2e (half the peak load, about the same wall time,
# since fleet-e2e is the longest). Before the concurrent suites start, an
# "images" stage builds the fleet, update and rollout images (concurrently):
# their Go compiles are the heavy part, and fleet-e2e's timing-sensitive steps should not run
# while the update image is still compiling ten binaries. Each suite's own
# build step is then a cache hit. validate always runs on its own afterwards
# (it loads the CPU with stress-ng and drives the host Docker daemon
# directly).
#
# Every stage runs even if an earlier one failed, so one run gives the whole
# picture. Each stage's output goes to <out>/<stage>.log; <out>/summary.txt
# lists PASS/FAIL with durations, the total wall time and the tail of each
# failed log. The exit status is non-zero if any stage failed.
#
# Ctrl-C (or SIGTERM) stops every running stage and its process group, waits
# for each suite's cleanup (compose down -v) to finish, then exits 130.
#
# Every stage appends one line to the flake log (default
# ~/.cache/trinetra/test-history.tsv, override with TESTALL_HISTORY):
# UTC time, git sha (+dirty), stage, PASS/FAIL, seconds, mode.
#
# For testing the runner itself: TESTALL_SKIP is a space-separated list of
# stages to skip, and TESTALL_CMD_FLEET / _MIGRATION / _UPDATE / _ROLLOUT replace the
# suite commands (see scripts/test-all-signals.sh).
set -uo pipefail

ROOT=$(cd "$(dirname "$0")/.." && pwd)
OUT="$ROOT/.test-results/$(date +%Y%m%d-%H%M%S)"
QUICK=0
VALIDATE=0
MODE=parallel
while [ $# -gt 0 ]; do
	case "$1" in
	--quick) QUICK=1 ;;
	--with-validate) VALIDATE=1 ;;
	--serial) MODE=serial ;;
	--pair) MODE=pair ;;
	--out) OUT="$2"; shift ;;
	-h | --help) sed -n '2,41p' "$0"; exit 0 ;;
	*) echo "unknown flag: $1" >&2; exit 2 ;;
	esac
	shift
done
mkdir -p "$OUT"
cd "$ROOT" || exit 2
[ -n "${TRINETRA_REGISTRY_DIR:-}" ] || [ ! -d registry/plugins ] || export TRINETRA_REGISTRY_DIR="$ROOT/registry"

SKIP=" ${TESTALL_SKIP:-} "
CMD_FLEET=${TESTALL_CMD_FLEET:-make fleet-e2e}
CMD_MIGRATION=${TESTALL_CMD_MIGRATION:-make migration-e2e}
CMD_UPDATE=${TESTALL_CMD_UPDATE:-make update-e2e}
CMD_ROLLOUT=${TESTALL_CMD_ROLLOUT:-make rollout-e2e}
HISTORY=${TESTALL_HISTORY:-${XDG_CACHE_HOME:-$HOME/.cache}/trinetra/test-history.tsv}
GITREV=$(git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)
[ -z "$(git status --porcelain 2>/dev/null)" ] || GITREV="$GITREV+dirty"

SUMMARY="$OUT/summary.txt"
T0=$(date +%s)
STAGES=()
: >"$SUMMARY"

# stage NAME TIMEOUT_SECONDS CMD... : run CMD with a wall-clock limit, log it
# to <out>/NAME.log and record the result in <out>/NAME.result (one summary
# line) -- a file rather than a variable so it also works when the stage runs
# in a background subshell. The limit is enforced with a watchdog so this
# works on macOS without GNU timeout.
stage() {
	local name=$1 limit=$2
	shift 2
	case "$SKIP" in *" $name "*) return 0 ;; esac
	local log="$OUT/$name.log" start end rc
	start=$(date +%s)
	echo "== $name start ($(date +%H:%M:%S))" >>"$OUT/progress.log"
	echo "== $name ($(date +%H:%M:%S))"
	("$@") >"$log" 2>&1 </dev/null &
	local pid=$!
	(sleep "$limit" && kill -TERM "$pid" 2>/dev/null && echo "TIMEOUT after ${limit}s" >>"$log") &
	local dog=$!
	wait "$pid"
	rc=$?
	pkill -P "$dog" 2>/dev/null
	kill "$dog" 2>/dev/null
	wait "$dog" 2>/dev/null
	end=$(date +%s)
	echo "== $name end ($(date +%H:%M:%S), exit $rc, $((end - start))s)" >>"$OUT/progress.log"
	record_history "$name" "$rc" "$((end - start))"
	if [ "$rc" -eq 0 ]; then
		printf 'PASS  %-14s %5ss\n' "$name" "$((end - start))" >"$OUT/$name.result"
	else
		printf 'FAIL  %-14s %5ss  (exit %s, log: %s)\n' "$name" "$((end - start))" "$rc" "$log" >"$OUT/$name.result"
	fi
}

record_history() {
	mkdir -p "$(dirname "$HISTORY")" 2>/dev/null || return 0
	printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$GITREV" "$1" \
		"$([ "$2" -eq 0 ] && echo PASS || echo FAIL)" "$3" "$MODE" >>"$HISTORY" 2>/dev/null || true
}

# run NAME TIMEOUT CMD... : a stage, run in the foreground.
run() {
	STAGES+=("$1")
	stage "$@"
}

# lane NAME TIMEOUT CMD [-- NAME TIMEOUT CMD ...]: runs one or more stages
# one after another in a background lane (each stage's CMD is a single word,
# which is all the Docker stages need). Callers `wait` for every lane.
lane() {
	local specs=("$@") i
	for ((i = 0; i < ${#specs[@]}; i += 3)); do STAGES+=("${specs[i]}"); done
	(
		set +m
		for ((i = 0; i < ${#specs[@]}; i += 3)); do
			stage "${specs[i]}" "${specs[i + 1]}" ${specs[i + 2]}
		done
	) &
}
# Job control gives every background job (stage or lane) its own process
# group, so one signal to -PID reaches the whole chain (lane subshell, make,
# run.sh, docker) and a terminal Ctrl-C reaches only this script. On INT/TERM
# the groups get SIGTERM, which fires each run.sh EXIT trap (compose down -v);
# we wait until every group has drained. A second signal kills the groups outright.
set -m
STOPPING=0
signal_jobs() {
	local pid
	for pid in $(jobs -p); do kill "-$1" -- "-$pid" 2>/dev/null || kill "-$1" "$pid" 2>/dev/null; done
}
on_signal() {
	if [ "$STOPPING" -eq 1 ]; then
		signal_jobs KILL
		exit 130
	fi
	STOPPING=1
	echo "interrupted: stopping stages and waiting for suite cleanup (signal again to force)" >&2
	local pids pid
	pids=$(jobs -p)
	signal_jobs TERM
	wait
	for pid in $pids; do
		while kill -0 -- "-$pid" 2>/dev/null; do sleep 0.2; done
	done
	exit 130
}
trap on_signal INT TERM

gofmt_check() {
	local bad
	bad=$(gofmt -l internal cmd test sdk)
	[ -z "$bad" ] || { echo "unformatted files:"; echo "$bad"; return 1; }
}

sdk_check() {
	(cd sdk && go vet ./... && go test -race -count=1 -timeout 30m ./...) && bash scripts/check-sdk-module.sh
}

# build_images: the fleet, update and rollout e2e images, built concurrently (each
# suite rebuilds its own image first anyway, so if this fails the suites
# still run and report their own build error).
build_images() {
	local rc=0 p1 p2 p3
	docker compose -f test/docker/fleet/compose.yml build --quiet &
	p1=$!
	docker compose -f test/docker/update/compose.yml build --quiet &
	p2=$!
	docker compose -f test/docker/rollout/compose.yml build --quiet master &
	p3=$!
	wait "$p1" || rc=1
	wait "$p2" || rc=1
	wait "$p3" || rc=1
	return "$rc"
}

run gofmt 120 gofmt_check
run vet 600 go vet ./...
run unit 1800 go test -race -count=1 ./...
run sdk 2100 sdk_check
run build 600 make build
if [ "$QUICK" -eq 0 ]; then
	[ "$MODE" = serial ] || run images 1800 build_images
	case "$MODE" in
	serial)
		run fleet-e2e 3600 $CMD_FLEET
		run migration-e2e 1800 $CMD_MIGRATION
		run update-e2e 1800 $CMD_UPDATE
		run rollout-e2e 2400 $CMD_ROLLOUT
		;;
	pair)
		lane fleet-e2e 3600 "$CMD_FLEET"
		lane migration-e2e 1800 "$CMD_MIGRATION" update-e2e 1800 "$CMD_UPDATE" rollout-e2e 2400 "$CMD_ROLLOUT"
		wait
		;;
	*)
		lane fleet-e2e 3600 "$CMD_FLEET"
		lane migration-e2e 1800 "$CMD_MIGRATION"
		lane update-e2e 1800 "$CMD_UPDATE" rollout-e2e 2400 "$CMD_ROLLOUT"
		wait
		;;
	esac
	[ "$VALIDATE" -eq 1 ] && run validate 1800 make validate
fi

FAILED=0
for name in "${STAGES[@]}"; do
	case "$SKIP" in *" $name "*) continue ;; esac
	res="$OUT/$name.result"
	if [ ! -f "$res" ]; then
		printf 'FAIL  %-14s     ?s  (no result recorded)\n' "$name" >"$res"
	fi
	cat "$res" >>"$SUMMARY"
	if grep -q '^FAIL' "$res"; then
		FAILED=1
		{
			echo "---- last 40 lines of $name ----"
			tail -n 40 "$OUT/$name.log" 2>/dev/null
			echo
		} >>"$OUT/failures.txt"
	fi
done
printf 'total wall time: %ss (docker stages: %s)\n' "$(($(date +%s) - T0))" "$([ "$QUICK" -eq 1 ] && echo skipped || echo "$MODE")" >>"$SUMMARY"
if [ -f "$OUT/failures.txt" ]; then
	cat "$OUT/failures.txt" >>"$SUMMARY"
fi
echo "results: $OUT" >>"$SUMMARY"
cat "$SUMMARY"
exit "$FAILED"
