#!/usr/bin/env bash
# Usage: test/sandboxprobe/ci.sh <systemd|ns-root|ns-user|weak|refuse>
# Runs the isolation conformance probes against one tier on a Linux host. Needs sudo, go and a built ./trinetra in the repo root.
set -euo pipefail

mode=${1:?usage: ci.sh <systemd|ns-root|ns-user|weak|refuse>}
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d)
logdir=/var/log/trinetra-probe
known='trinetra-probe-known-content'
rotated='trinetra-probe-rotated-content'
fail=0

case $mode in
systemd) tier=systemd cli="sudo trinetra" ;;
ns-root) tier=namespaces-root cli="sudo trinetra" ;;
ns-user) tier=namespaces-user cli="trinetra" ;;
weak) tier=none cli="sudo trinetra" ;;
refuse) tier=none cli="trinetra" ;;
*) echo "unknown mode $mode" >&2; exit 2 ;;
esac

note() { echo "=== $*"; }
chk() { if eval "$2"; then echo "ok: $1"; else echo "FAIL: $1"; fail=1; fi; }
t() { $cli "$@"; }

dump_state() {
	set +e
	echo "--- daemon log"
	grep -aE 'escape:|rotation:|ping:|note:' "$work/daemon.log" 2>/dev/null | sort -u | tail -n 20
	tail -n 80 "$work/daemon.log" 2>/dev/null
	sudo journalctl -u trinetra --no-pager 2>/dev/null | tail -n 80
	sudo journalctl -u 'trinetra-plugin@*' --no-pager 2>/dev/null | tail -n 60
	if [ "$mode" = systemd ]; then
		systemctl --version | head -n 2
		systemctl show 'trinetra-plugin@sandboxnet.service' -p SocketBindDeny -p SocketBindAllow -p RestrictAddressFamilies -p ControlGroup 2>&1
		sudo journalctl -b --no-pager 2>/dev/null | grep -aiE 'bpf|socket-bind|SocketBind' | tail -n 10
		sudo bpftool cgroup show /sys/fs/cgroup/system.slice/trinetra-plugin@sandboxnet.service 2>&1 | head -n 10
	fi
	for p in sandboxprobe sandboxgrants probedummy sandboxnet; do t plugin status $p 2>&1; done
	ps -eo user,pid,args | grep -E 'trinetra|sandbox' | grep -v grep
}
trap 'rc=$?; [ $rc -ne 0 ] && dump_state; exit $rc' EXIT

note "pack plugins"
for d in sandboxprobe sandboxprobe-dummy sandboxprobe-net; do
	"$root/test/sandboxprobe/pack.sh" "$root/test/$d" "$work/pk" >/dev/null
done
(cd "$root" && go build -o "$work/verify" ./test/sandboxprobe/verify)

note "host files"
sudo mkdir -p "$logdir"
sudo chmod 755 "$logdir"
printf '%s\n' "$known" | sudo tee "$logdir/a.log" >/dev/null
sudo chmod 644 "$logdir/a.log"
sudo ln -sf /etc/hostname "$logdir/link.log"
echo outside | sudo tee "$logdir/other.txt" >/dev/null
sudo chmod go-w /usr/local/bin
sudo install -m 0755 "$root/trinetra" /usr/local/bin/trinetra
uname -r
[ "$mode" != systemd ] || sudo modprobe sctp || true
cat /sys/kernel/security/lsm 2>/dev/null; echo
sysctl net.ipv4.ping_group_range 2>&1 || true

case $mode in ns-root | ns-user)
	(cd "$root" && go test ./internal/pluginsandbox -run TestLandlockDeniesOutsidePaths -v -count=1) || true
	(cd "$root" && GODEBUG=multipathtcp=0 go test ./internal/pluginsandbox -run TestLandlockDeniesOutsidePaths -v -count=1) || true
	sysctl net.mptcp.enabled 2>&1 || true
	;;
esac

note "start the daemon ($mode)"
daemon_user=
case $mode in
systemd)
	if systemctl cat trinetra >/dev/null 2>&1; then
		sudo systemctl start trinetra
	else
		sudo trinetra install
	fi
	;;
ns-user | refuse)
	daemon_user=$(id -un)
	if [ -e /proc/sys/kernel/apparmor_restrict_unprivileged_userns ]; then
		sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=1
	fi
	sudo mkdir -p /etc/trinetra /var/lib/trinetra /run/trinetra /run/trinetra-plugin /run/trinetra-plugins /usr/local/lib/trinetra/plugins
	sudo chown -R "$daemon_user" /etc/trinetra /var/lib/trinetra /run/trinetra /run/trinetra-plugin /run/trinetra-plugins /usr/local/lib/trinetra
	if [ "$mode" = ns-user ]; then
		sudo /usr/local/bin/trinetra apparmor-install
	fi
	nohup /usr/local/bin/trinetra daemon >"$work/daemon.log" 2>&1 &
	;;
ns-root)
	sudo env TRINETRA_PLUGIN_TIER_FORCE=namespaces-root nohup /usr/local/bin/trinetra daemon >"$work/daemon.log" 2>&1 &
	;;
weak)
	sudo mkdir -p /etc/trinetra
	sudo trinetra config set plugins.allow_unisolated true
	sudo env TRINETRA_PLUGIN_TIER_FORCE=none nohup /usr/local/bin/trinetra daemon >"$work/daemon.log" 2>&1 &
	;;
esac
for _ in $(seq 1 60); do
	t plugin list >/dev/null 2>&1 && break
	sleep 1
done
t plugin list

note "install and enable the probes"
for p in probedummy sandboxprobe sandboxnet; do
	t plugin install "$work/pk/$p.tgz"
	printf 'yes\ny\ny\ny\ny\ny\n' | t plugin enable "$p"
done

install_grants() {
	local manifest=
	if [ "$cgroup" != true ] && [ "$mode" != ns-user ]; then
		manifest="$work/grants-lite.json"
		python3 - "$root/test/sandboxprobe-grants/plugin.json" "$manifest" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
m["permissions"].remove("resources.raise")
m["permission_reasons"].pop("resources.raise")
m.pop("resources")
json.dump(m, open(sys.argv[2], "w"))
PY
	fi
	"$root/test/sandboxprobe/pack.sh" "$root/test/sandboxprobe-grants" "$work/pk" $manifest >/dev/null
	t plugin install "$work/pk/sandboxgrants.tgz"
	printf 'yes\ny\ny\ny\ny\ny\n' | t plugin enable sandboxgrants
}

if [ "$mode" = refuse ]; then
	sleep 15
	out=$(t plugin status sandboxprobe)
	echo "$out"
	chk "probe is not running" 'echo "$out" | grep -q "running:  false"'
	chk "reason names isolation" 'echo "$out" | grep -qi "isolat"'
	chk "no plugin process" '! pgrep -f "trinetra-plugin-sandbox" >/dev/null'
	exit $fail
fi

note "tier"
for _ in $(seq 1 60); do
	line=$(t plugin status sandboxprobe | sed -n 's/^isolation: //p')
	[ -n "$line" ] && break
	sleep 1
done
echo "isolation: $line"
chk "tier is $tier" '[ "${line%% *}" = "$tier" ]'
cgroup=false
case $line in *"no cgroup limits"*) ;; *) cgroup=true ;; esac
if [ "$mode" = ns-root ]; then
	chk "real cgroup2 limits are in force" '[ "$cgroup" = true ]'
fi

install_grants
if [ "$mode" = ns-user ] && [ "$(sysctl -n net.ipv4.ping_group_range | tr -s '[:space:]' ' ')" = "1 0 " ]; then
	note "ping is refused with a hint while ping_group_range excludes the daemon"
	for _ in $(seq 1 40); do
		grep -aq 'does not allow unprivileged ping; set net.ipv4.ping_group_range' "$work/daemon.log" && break
		sleep 3
	done
	chk "ping refusal names the sysctl" 'grep -aq "does not allow unprivileged ping; set net.ipv4.ping_group_range" "$work/daemon.log"'
	sudo sysctl -w net.ipv4.ping_group_range="0 2147483647"
fi
skip=
[ "$cgroup" = true ] || skip=mem_raised

series() {
	t dump --metric "plugin.$1.check_$2" --since 30m --format csv 2>/dev/null | tail -n 1 | cut -d, -f2
}

collect() {
	for n in $("$work/verify" -probe "$2" -skip "$skip" -names); do
		v=$(series "$1" "$n")
		echo "$n ${v:-}"
	done
}

note "wait for results"
for _ in $(seq 1 60); do
	missing=$( (collect sandboxprobe base; collect sandboxgrants grants; collect sandboxnet net) | awk 'NF<2' | wc -l)
	[ "$missing" = 0 ] && break
	sleep 3
done
for _ in $(seq 1 40); do
	[ "$(series sandboxgrants log_granted)" = 1 ] && break
	sleep 3
done
sleep 6

note "rotate the granted log"
sudo mv "$logdir/a.log" "$logdir/a.log.1"
printf '%s\n' "$rotated" | sudo tee "$logdir/a.log" >/dev/null
sudo chmod 644 "$logdir/a.log"
for _ in $(seq 1 40); do
	[ "$(series sandboxgrants log_rotated)" = 1 ] && break
	sleep 3
done

note "verify"
cg=
[ "$cgroup" = true ] && cg=-cgroup
collect sandboxprobe base | "$work/verify" -probe base -tier "$tier" $cg || fail=1
collect sandboxgrants grants | "$work/verify" -probe grants -tier "$tier" -skip "$skip" $cg || fail=1
case $mode in
systemd | ns-root)
	chk "bind filter in force" '! echo "$line" | grep -q "bind restriction"'
	;;
ns-user)
	chk "tier line admits open UDP binds" 'echo "$line" | grep -q "no UDP bind restriction"'
	;;
esac
if [ "$mode" = systemd ]; then
	dropin=/etc/systemd/system/trinetra-plugin@sandboxnet.service.d/50-trinetra.conf
	sudo cat "$dropin"
	chk "sandboxnet starts the bind filter before ExecStart" 'sudo grep -qxF "ExecStartPre=+/usr/local/bin/trinetra plugin-exec --bind-filter" "$dropin"'
	chk "sandboxnet no longer relies on SocketBindDeny" '! sudo grep -q SocketBindDeny "$dropin"'
fi
collect sandboxnet net | "$work/verify" -probe net -tier "$tier" $cg || { fail=1; sudo journalctl -u 'trinetra-plugin@sandboxnet.service' --no-pager | tail -n 20; }
t plugin status sandboxprobe
t plugin status sandboxgrants

if [ "$mode" = weak ]; then
	note "weak mode drops to the trinetra-plugin user"
	pid=$(pgrep -f trinetra-plugin-sandboxprobe | head -n 1)
	u=$(ps -o user= -p "$pid" | tr -d ' ')
	echo "probe runs as: $u"
	chk "plugin runs as trinetra-plugin" '[ "$u" = trinetra-plugin ]'
	chk "not root" '[ "$(ps -o uid= -p "$pid" | tr -d " ")" != 0 ]'
	chk "daemon flagged the opt-in" 't plugin status sandboxprobe | grep -qi "isolation: none"'
fi

if [ "$mode" = systemd ]; then
	note "restarting the daemon with a SIGTERM-ignoring plugin installed keeps every plugin enabled"
	chk "systemctl restart trinetra" 'sudo systemctl restart trinetra'
	sleep 20
	for p in sandboxprobe sandboxgrants sandboxnet probedummy; do
		st=$(t plugin status $p 2>&1)
		echo "$st" | head -n 8
		chk "$p not failed after daemon restart" '! echo "$st" | grep -q "^state: *failed"'
		chk "$p still enabled after daemon restart" 'echo "$st" | grep -q "^state: *enabled"'
	done
fi

note "plugins do not outlive the daemon"
if [ "$mode" = systemd ]; then
	chk "systemctl stop trinetra succeeds first time" 'sudo systemctl stop trinetra'
else
	pat='trinetra daemon'
	sudo pkill -TERM -f "$pat" || true
fi
for _ in $(seq 1 30); do
	pgrep -f 'trinetra daemon' >/dev/null || break
	sleep 1
done
sleep 5
left=$(pgrep -af 'sandboxprobe-orphan|sandboxprobe-idle|trinetra-plugin-(sandbox|probedummy)' || true)
echo "left over: ${left:-none}"
if [ "$mode" = weak ]; then
	echo "weak mode: leftovers are reported only"
else
	chk "no probe process outlives the daemon" '[ -z "$left" ]'
fi
exit $fail
