#!/usr/bin/env bash
# End-to-end test of the fleet staged rollout (trinetra fleet rollout, the
# master's rollout engine, the child rollout agent, the signed-release path).
#
# Topology (compose.yml): a master and four children, each a systemd-less host
# running the real trinetra binaries built with -tags trinetra_testkeys (see
# ../update/README.md for the fake systemctl, guard launcher and watchdog), a
# fake GitHub API (relsrv, reachable by the master only) serving pre-signed
# releases, and the mock Telegram API. child1 is tagged canary, child3 takes its
# updates through update.source=fleet, child4 emulates a build that predates
# rollouts (TRINETRA_E2E_NO_UPDATE_REPORT).
#
# Scenarios, one continuous narrative (0.5.0 -> 0.5.1 -> failed 0.5.2 -> 0.5.8):
#   1 bring-up        install 0.5.0 --require-signed everywhere, fleet init/join
#   2 check           the master caches 0.5.1; status shows arch/channel/accept
#   3 full rollout    master, canary, batches, complete; one started and one
#                     complete message, no node-down page, old child4 skipped
#   4 canary fails    0.5.2 crashes on start; the guard rolls child1 back; the
#                     rollout pauses with ONE page; child2/3 are never offered
#   5 resume, retry  resume is refused while the canary is failed; retry re-offers
#                     it alone (it fails again, no second page, child2/3 never
#                     offered); abort ends the rollout
#   6 auto mode       auto does not restart the aborted 0.5.2; a newer pointer
#                     starts a rollout that completes (update.source=fleet child);
#                     an operator pause resumes
#   7 audit           create/offer/healthy/pause/resume/abort/complete entries
#
# Cadences are shortened in this harness only (rollout soak minimum 5s, node
# timeout minimum 1m, guard health window 30s, update loop 5s; see compose.yml
# and ../update/Dockerfile). Every wait is a bounded poll.
#
# Environment:
#   ROLLOUT_PROJECT   compose project, network and image prefix (default swrollout)
#   KEEP_ON_FAIL=1    leave the containers up after a failure
#   ROLLOUT_SHOT_CMD  a command run as `$ROLLOUT_SHOT_CMD <label>` (with
#                     ROLLOUT_WEB_URL set) at the in-progress, paused and
#                     complete states, to capture the web UI
set -euo pipefail
cd "$(dirname "$0")"

export ROLLOUT_PROJECT=${ROLLOUT_PROJECT:-swrollout}
T_START=$(date +%s)
STEP=""
HOSTS="master child1 child2 child3 child4"
CHILDREN="child1 child2 child3 child4"
B=/releases/v0.5.0/trinetra

compose() { docker compose -f compose.yml "$@"; }
on() { local svc=$1; shift; compose exec -T "$svc" "$@"; }
R() { on master trinetra fleet rollout "$@"; }

dump_evidence() {
	echo "---------------- evidence ----------------"
	for h in $HOSTS; do
		echo "--- $h: tail of /var/log/trinetra.log ---"
		on "$h" sh -c 'tail -n 30 /var/log/trinetra.log 2>/dev/null || echo "(no log)"' 2>/dev/null || echo "(container unavailable)"
	done
	for h in $CHILDREN; do
		echo "--- $h: guard log, update status, rollout.json ---"
		on "$h" sh -c 'tail -n 15 /var/log/trinetra-guard.log 2>/dev/null; trinetra update status 2>&1; cat /var/lib/trinetra/fleet-child/rollout.json 2>/dev/null' 2>/dev/null || true
	done
	echo "--- master: rollout status ---"
	R status 2>&1 || true
	echo "--- master: audit.jsonl (tail) ---"
	on master sh -c 'tail -n 40 /var/lib/trinetra/fleet/audit.jsonl 2>/dev/null' 2>/dev/null || true
	echo "--- mocktg: messages ---"
	on mocktg curl -s http://localhost:8080/_messages 2>/dev/null || true
	echo
	echo "--- compose ps ---"
	compose ps 2>&1 || true
	echo "------------------------------------------"
}

cleanup() {
	local rc=$?
	trap - EXIT INT TERM
	if [ "$rc" -ne 0 ] && [ -n "$STEP" ]; then dump_evidence; fi
	if [ "$rc" -ne 0 ] && [ -n "${KEEP_ON_FAIL:-}" ]; then
		echo "KEEP_ON_FAIL set: leaving the containers up (ROLLOUT_PROJECT=$ROLLOUT_PROJECT docker compose -f $(pwd)/compose.yml down -v)"
		exit "$rc"
	fi
	echo "== cleanup =="
	compose down -v -t 2 >/dev/null 2>&1 || true
	echo "runtime: $(($(date +%s) - T_START))s"
	exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

step() { STEP="$1"; echo "== $1 == (+$(($(date +%s) - T_START))s)"; }
pass() { echo "PASS $STEP${1:+: $1}"; }
fail() { echo "FAIL $STEP: $*"; exit 1; }

# wait_until <timeout-seconds> <what> <command...>: poll every second.
wait_until() {
	local timeout=$1 what=$2
	shift 2
	local deadline=$(($(date +%s) + timeout))
	while ! "$@" >/dev/null 2>&1; do
		if [ "$(date +%s)" -ge "$deadline" ]; then
			fail "timed out after ${timeout}s waiting for: $what"
		fi
		sleep 1
	done
}

# rs <jq filter>: a field of `fleet rollout status --json`.
rs() { R status --json | jq -r "$1"; }
rs_is() { [ "$(rs "$1" 2>/dev/null)" = "$2" ]; } # <jq filter> <expected>
node_f() { rs ".nodes[] | select(.name==\"$1\") | $2"; }  # <node> <jq filter>
node_is() { [ "$(node_f "$1" "$2" 2>/dev/null)" = "$3" ]; } # <node> <filter> <expected>
running_on() { [ "$(on "$1" trinetra update status --json | jq -r .running)" = "$2" ]; } # <host> <version>
last_at() { on "$1" trinetra update status --json | jq -r '.last.at // 0'; }
msgs() { on mocktg curl -s http://localhost:8080/_messages; }
msg_count() { msgs | jq --arg s "$1" '[.[] | select(contains($s))] | length'; } # <substring>
mocktg_has() { msgs | jq -e --arg s "$1" 'any(.[]; contains($s))' >/dev/null; }
swap_pointer() { on relsrv sh -c "cp /releases/pointers/beta-$1.json /releases/channels/beta.json && cp /releases/pointers/beta-$1.json.sig /releases/channels/beta.json.sig"; }
daemon_up() { on "$1" pgrep -f '^/usr/local/bin/trinetra daemon$' >/dev/null 2>&1; }

shot() {
	[ -n "${ROLLOUT_SHOT_CMD:-}" ] || return 0
	local port
	port=$(compose port master 8088 | sed 's/.*://')
	ROLLOUT_WEB_URL="http://localhost:$port" "$ROLLOUT_SHOT_CMD" "$1" || echo "  (screenshot $1 failed)"
}

# ---------------------------------------------------------------------------
step "1 bring-up: install 0.5.0 --require-signed everywhere, fleet init and join"
compose down -v -t 1 >/dev/null 2>&1 || true
compose build --quiet master
UP=$(compose up -d 2>&1) || fail "compose up: $UP"
wait_until 30 "relsrv" on relsrv curl -sf -H "Authorization: Bearer e2etoken" \
	http://localhost:8080/repos/InfoDiveLabs/trinetra/releases/tags/channels
wait_until 30 "mock telegram" on mocktg curl -sf http://localhost:8080/_messages
swap_pointer 0.5.1

for h in $HOSTS; do on "$h" "$B" config set update.channel beta >/dev/null; done
on master "$B" config set update.source github >/dev/null
on master "$B" config set update.github_token e2etoken >/dev/null
on master "$B" telegram set-token TESTTOKEN >/dev/null
on master "$B" config set telegram.chat_id 999 >/dev/null
on master "$B" config set fleet.node_down_after 30s >/dev/null
on master "$B" config set web.enabled true >/dev/null
on master "$B" config set web.listen 0.0.0.0:8088 >/dev/null
for h in child1 child2 child4; do on "$h" "$B" config set update.source none >/dev/null; done
on child3 "$B" config set update.source fleet >/dev/null

for h in $HOSTS; do
	OUT=$(on "$h" "$B" install --require-signed 2>&1) || fail "$h install --require-signed: $OUT"
	wait_until 30 "$h daemon up" daemon_up "$h"
	running_on "$h" 0.5.0 || fail "$h running after install: $(on "$h" trinetra update status --json | jq -r .running)"
done

INIT=$(on master trinetra fleet init --address master) || fail "fleet init: $INIT"
on master systemctl restart trinetra
wait_until 30 "master fleet status" on master trinetra fleet status
for c in $CHILDREN; do
	tags=lab
	[ "$c" = child1 ] && tags=canary
	TOK=$(on master trinetra fleet token create --uses 1 --tags "$tags") || fail "token create: $TOK"
	CODE=$(grep -o 'swj1_[A-Za-z0-9_=-]*' <<<"$TOK" | head -1)
	[ -n "$CODE" ] || fail "no swj1_ code in: $TOK"
	J=$(on "$c" trinetra fleet join "$CODE" --name "$c") || fail "$c join: $J"
	on "$c" trinetra telegram set-token "TESTTOKEN_$c" >/dev/null
	on "$c" trinetra config set telegram.chat_id 999 >/dev/null
	on "$c" trinetra config set fleet.fallback_after 90s >/dev/null
	on "$c" systemctl restart trinetra
done
for c in $CHILDREN; do
	wait_until 60 "$c online on the master" sh -c "[ \"\$(docker compose -f compose.yml exec -T master trinetra fleet nodes | awk '\$1==\"$c\" {print \$2}')\" = online ]"
done
# The children cannot reach the release server; only the master can.
for c in $CHILDREN; do
	if on "$c" curl -s --max-time 3 -H "Authorization: Bearer e2etoken" http://relsrv:8080/repos/InfoDiveLabs/trinetra/releases/tags/channels >/dev/null 2>&1; then
		fail "$c can reach relsrv"
	fi
done
R settings set mode=manual batch_size=1 soak=5s canary_soak=15s node_timeout=1m max_failures=0 >/dev/null
pass "five hosts on 0.5.0, four children enrolled (child1 canary), children cannot reach relsrv"

# ---------------------------------------------------------------------------
step "2 check caches 0.5.1; status shows each child's arch, channel and accept"
CHECK=$(R check) || fail "rollout check: $CHECK"
grep -q '^beta  *0.5.1 (cached' <<<"$CHECK" || fail "check output: $CHECK"
for c in child1 child2 child3; do
	[ "$(node_f $c .arch)" != "" ] && [ "$(node_f $c .arch)" != null ] || fail "$c has no arch in status"
	[ "$(node_f $c .channel)" = beta ] || fail "$c channel: $(node_f $c .channel)"
	[ "$(node_f $c .accept)" = true ] || fail "$c accept: $(node_f $c .accept)"
done
[ "$(node_f child4 .reported)" = false ] || fail "child4 reported an update posture"
[ "$(rs .available)" = 0.5.1 ] || fail "available: $(rs .available)"
pass "0.5.1 cached; children report arch/channel/accept; child4 reports nothing"

# ---------------------------------------------------------------------------
step "3 rollout 0.5.1: master, canary, batches, complete"
R start >/dev/null
wait_until 120 "canary phase" rs_is .active.phase canary
shot in-progress
wait_until 420 "rollout complete (catchup phase)" rs_is .active.phase catchup
[ "$(rs ".active.failures // 0")" = 0 ] || fail "failures: $(rs .active.failures)"
for h in master child1 child2 child3; do running_on "$h" 0.5.1 || fail "$h not on 0.5.1"; done
running_on child4 0.5.0 || fail "child4 was updated"
[ "$(node_f child4 .skip)" = unsupported ] || fail "child4 skip: $(node_f child4 .skip)"
[ "$(node_f child4 .state)" != failed ] || fail "child4 failed"
A=$(last_at master) B1=$(last_at child1) B2=$(last_at child2) B3=$(last_at child3)
[ "$A" -lt "$B1" ] && [ "$B1" -lt "$B2" ] && [ "$B2" -lt "$B3" ] || fail "order master=$A child1=$B1 child2=$B2 child3=$B3"
wait_until 120 "the 'started' message" mocktg_has "rollout to 0.5.1 started"
wait_until 120 "the 'complete' message" mocktg_has "rollout to 0.5.1 complete"
[ "$(msg_count 'rollout to 0.5.1 started')" = 1 ] || fail "started messages: $(msg_count 'rollout to 0.5.1 started')"
[ "$(msg_count 'rollout to 0.5.1 complete')" = 1 ] || fail "complete messages: $(msg_count 'rollout to 0.5.1 complete')"
[ "$(msg_count 'is down')" = 0 ] || fail "a node-down page was sent: $(msgs)"
shot complete
pass "master, child1, child2, child3 on 0.5.1 in that order; child4 skipped (unsupported); 1 started + 1 complete message; no node-down page"

# ---------------------------------------------------------------------------
step "4 canary 0.5.2 crashes on start: rolled back, rollout paused, one page, others never offered"
swap_pointer 0.5.2
R settings set include_master=false >/dev/null
R check >/dev/null
R start >/dev/null
wait_until 240 "rollout paused for the failure" rs_is .active.paused true
[ "$(rs .active.version)" = 0.5.2 ] || fail "active version: $(rs .active.version)"
node_is child1 .state failed || fail "child1 state: $(node_f child1 .state)"
wait_until 60 "child1 back on 0.5.1" running_on child1 0.5.1
for c in child2 child3; do
	running_on "$c" 0.5.1 || fail "$c left 0.5.1"
	[ "$(node_f $c .state)" = pending ] || fail "$c state: $(node_f $c .state)"
	if on "$c" test -s /var/lib/trinetra/fleet-child/rollout.json && on "$c" grep -q 0.5.2 /var/lib/trinetra/fleet-child/rollout.json; then fail "$c was offered 0.5.2"; fi
done
on master sh -c '[ "$(trinetra update status --json | jq -r .running)" = 0.5.1 ]' || fail "master left 0.5.1"
shot paused
# The incident page waits out the grouping delay; the child's own fallback timer
# (90s) must also have run out before "exactly one page" means anything.
wait_until 120 "the rollout incident page" mocktg_has "fleet rollout to 0.5.2"
sleep 100
[ "$(msg_count 'fleet rollout to 0.5.2')" = 1 ] || fail "rollout pages: $(msg_count 'fleet rollout to 0.5.2')"
[ "$(msg_count 'rolled back')" = 1 ] || fail "want one message mentioning the rollback (the incident), got $(msg_count 'rolled back'): $(msgs)"
[ "$(msg_count '🚨')" = 1 ] || fail "want exactly one critical message, got $(msg_count '🚨'): $(msgs)"
[ "$(msg_count 'is down')" = 0 ] || fail "a node-down page was sent: $(msgs)"
pass "child1 rolled back to 0.5.1, rollout paused, exactly one incident page, child2/child3 untouched"

# ---------------------------------------------------------------------------
step "5 resume is refused while the canary is failed; retry re-offers it alone; abort ends the rollout"
WANT_MSG="canary child1 failed: retry it (trinetra fleet rollout retry child1) and resume once it passes, or abort"
if OUT=$(R resume 2>&1); then fail "resume succeeded with a failed canary: $OUT"; fi
grep -qF "$WANT_MSG" <<<"$OUT" || fail "resume refusal text: $OUT"
rs_is .active.paused true || fail "the refused resume cleared the pause"
[ "$(rs .active.resume_blocked)" = "$WANT_MSG" ] || fail "status resume_blocked: $(rs .active.resume_blocked)"
OUT=$(R status 2>&1)
grep -qF "Resume blocked: $WANT_MSG" <<<"$OUT" || fail "text status lacks the reason"
sleep 10
for c in child2 child3; do
	[ "$(node_f $c .state)" = pending ] || fail "$c state after the refused resume: $(node_f $c .state)"
done
shot paused-blocked
# child1 marked 0.5.2 bad when it rolled it back, so a retry cannot re-offer it: it
# stays failed and keeps blocking resume.
LAST1=$(last_at child1)
canary_refailed() { [ "$(last_at child1)" -gt "$LAST1" ] && node_is child1 .state failed; }
R retry child1 >/dev/null
wait_until 60 "the retried canary to be refused" node_is child1 .state failed
node_f child1 .reason | grep -q "marked this version bad" || fail "child1 reason: $(node_f child1 .reason)"
[ "$(last_at child1)" = "$LAST1" ] || fail "child1 was offered the version it marked bad"
if OUT=$(R resume 2>&1); then fail "resume succeeded after a refused retry: $OUT"; fi
# With the node's bad mark cleared, the retry is offered to it alone, it crashes and
# rolls back again, and the rollout stays paused and blocked.
on child1 sh -c 'jq "del(.bad_versions)" /var/lib/trinetra/update/state.json > /tmp/st.json && cat /tmp/st.json > /var/lib/trinetra/update/state.json'
sleep 10
R retry child1 >/dev/null
wait_until 240 "the retried canary to fail again" canary_refailed
[ "$(last_at child1)" -gt "$LAST1" ] || fail "child1 was not re-offered: last result unchanged ($LAST1)"
[ "$(on child1 trinetra update status --json | jq -r .last.outcome)" = rolled_back ] || fail "child1 last outcome: $(on child1 trinetra update status --json | jq -c .last)"
wait_until 60 "child1 back on 0.5.1" running_on child1 0.5.1
rs_is .active.paused true || fail "the rollout left its pause"
for c in child2 child3; do
	running_on "$c" 0.5.1 || fail "$c left 0.5.1 after the canary retry"
	[ "$(node_f $c .state)" = pending ] || fail "$c state after the canary retry: $(node_f $c .state)"
	if on "$c" test -s /var/lib/trinetra/fleet-child/rollout.json && on "$c" grep -q 0.5.2 /var/lib/trinetra/fleet-child/rollout.json; then fail "$c was offered 0.5.2 by the retry"; fi
done
if OUT=$(R resume 2>&1); then fail "resume succeeded after the retried canary failed again: $OUT"; fi
grep -qF "$WANT_MSG" <<<"$OUT" || fail "second resume refusal text: $OUT"
[ "$(msg_count '🚨')" = 1 ] || fail "the retry paged again, critical messages: $(msg_count '🚨'): $(msgs)"
[ "$(msg_count 'is down')" = 0 ] || fail "a node-down page was sent: $(msgs)"
shot paused-after-retry
R abort >/dev/null
wait_until 30 "no active rollout" rs_is .active null
rs_is '.history[0].outcome' aborted || fail "history: $(rs '.history[0]')"
[ "$(msg_count '🚨')" = 1 ] || fail "critical messages after abort: $(msg_count '🚨'): $(msgs)"
pass "resume refused with the canary failed (CLI, status), retry re-offered child1 alone and it rolled back again, child2/child3 untouched, no second page, abort closed the rollout"

# ---------------------------------------------------------------------------
step "6 auto mode ignores the aborted 0.5.2, then rolls out 0.5.8"
R settings set mode=auto >/dev/null
R check >/dev/null
sleep 15
rs_is .active null || fail "auto mode restarted the aborted version: $(rs .active)"
swap_pointer 0.5.8
R check >/dev/null
wait_until 60 "auto rollout of 0.5.8 created" rs_is .active.version 0.5.8
[ "$(rs .active.auto)" = true ] || fail "rollout not auto: $(rs .active)"
R pause --reason e2e >/dev/null
rs_is .active.paused true || fail "operator pause did not take"
R resume >/dev/null
rs_is '.active.paused // false' false || fail "an operator pause could not be resumed"
wait_until 420 "auto rollout complete" rs_is .active.phase catchup
for h in child1 child2 child3; do running_on "$h" 0.5.8 || fail "$h not on 0.5.8"; done
running_on master 0.5.1 || fail "master moved with include_master=false"
pass "auto skipped aborted 0.5.2; auto rollout 0.5.8 completed on child1..3 (child3 on update.source=fleet)"

# ---------------------------------------------------------------------------
step "7 audit trail"
AUD=$(on master cat /var/lib/trinetra/fleet/audit.jsonl)
for a in fleet.rollout.create fleet.rollout.start fleet.rollout.offer fleet.rollout.node.healthy fleet.rollout.node.failed fleet.rollout.pause fleet.rollout.resume fleet.rollout.abort fleet.rollout.complete; do
	grep -q "\"action\":\"$a\"" <<<"$AUD" || fail "audit has no $a"
done
CAUD=$(on child2 cat /var/lib/trinetra/update/audit.jsonl)
grep -q '"actor":"fleet:' <<<"$CAUD" || fail "child2 update audit has no fleet:<rollout> actor: $CAUD"
pass "master audit holds the rollout lifecycle; child2's update audit names the fleet origin"
