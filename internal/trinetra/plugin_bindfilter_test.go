package trinetra

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestTierLineBindFilter(t *testing.T) {
	filterErr := errors.New("bpf prog load (bind4): operation not permitted")
	for _, c := range []struct {
		name       string
		root, sd   bool
		sdFilter   error
		nsFilter   error
		bpfFW      bool
		abi        int
		enforced   bool
		want       string
		wantReason string
		seams      [2]int
	}{
		{name: "systemd, filter ok", root: true, sd: true, want: "systemd", seams: [2]int{1, 0}},
		{name: "systemd, filter error, no BPF_FRAMEWORK", root: true, sd: true, sdFilter: filterErr, want: "systemd (no bind restriction)", wantReason: "bind filter unavailable", seams: [2]int{1, 0}},
		{name: "systemd, filter error, BPF_FRAMEWORK", root: true, sd: true, sdFilter: filterErr, bpfFW: true, want: "systemd", wantReason: "bind filter unavailable", seams: [2]int{1, 0}},
		{name: "ns-root, filter ok, no landlock", root: true, abi: 0, want: "namespaces-root", seams: [2]int{0, 1}},
		{name: "ns-root, filter error, landlock", root: true, nsFilter: filterErr, abi: 8, enforced: true, want: "namespaces-root (no UDP bind restriction)", wantReason: "bind filter unavailable", seams: [2]int{0, 1}},
		{name: "ns-root, filter error, no landlock", root: true, nsFilter: filterErr, abi: 0, want: "namespaces-root (no bind restriction)", wantReason: "bind filter unavailable", seams: [2]int{0, 1}},
		{name: "ns-root, filter error, landlock not enforced", root: true, nsFilter: filterErr, abi: 8, want: "namespaces-root (no bind restriction)", seams: [2]int{0, 1}},
		{name: "ns-user, landlock", abi: 8, enforced: true, want: "namespaces-user (no UDP bind restriction)", seams: [2]int{0, 0}},
		{name: "ns-user, no landlock", abi: 0, want: "namespaces-user (no bind restriction)", seams: [2]int{0, 0}},
	} {
		t.Run(c.name, func(t *testing.T) {
			stubIsolationHost(t)
			prevSD, prevNS, prevBPF := isolationBindFilterSystemd, isolationBindFilterNS, isolationSystemdBPF
			t.Cleanup(func() {
				isolationBindFilterSystemd, isolationBindFilterNS, isolationSystemdBPF = prevSD, prevNS, prevBPF
			})
			var calls [2]int
			isolationBindFilterSystemd = func(Exec, []string) error { calls[0]++; return c.sdFilter }
			isolationBindFilterNS = func(string) error { calls[1]++; return c.nsFilter }
			isolationSystemdBPF = func(Exec) bool { return c.bpfFW }
			pluginIsRoot = func() bool { return c.root }
			hasSystemd = func() bool { return c.sd }
			isolationProbeSystemd = func(Exec) ([]string, error) { return nil, nil }
			isolationProbeNS = func(bool) error { return nil }
			isolationCgroupLimits = func() bool { return true }
			isolationLandlockABI = func() int { return c.abi }
			isolationBindEnforced = func() bool { return c.enforced }
			i := detectIsolation(nil, false, false)
			if i.String() != c.want || calls != c.seams {
				t.Fatalf("line %q (want %q), seam calls %v (want %v), reasons %q", i.String(), c.want, calls, c.seams, i.Reasons)
			}
			if c.wantReason != "" && !strings.Contains(i.Reasons, c.wantReason) {
				t.Fatalf("reasons %q lack %q", i.Reasons, c.wantReason)
			}
			if wantFilter := c.root && c.sdFilter == nil && c.nsFilter == nil; i.BindFilter != wantFilter {
				t.Fatalf("BindFilter = %v", i.BindFilter)
			}
		})
	}
}

func TestSpecRequiresBindFilter(t *testing.T) {
	out := []manifest.Permission{manifest.PermNetOutbound}
	listen := []manifest.Permission{manifest.PermNetListen}
	for _, c := range []struct {
		info    isolationInfo
		userNS  bool
		granted []manifest.Permission
		want    bool
	}{
		{isolationInfo{Tier: pluginrt.TierNSRoot, BindFilter: true}, false, out, true},
		{isolationInfo{Tier: pluginrt.TierNSRoot, BindFilter: true}, false, nil, true},
		{isolationInfo{Tier: pluginrt.TierNSRoot, BindFilter: true}, false, listen, false},
		{isolationInfo{Tier: pluginrt.TierNSRoot}, false, out, false},
		{isolationInfo{Tier: pluginrt.TierNSUser, BindFilter: true}, true, out, false},
	} {
		if got := requireBindFilter(c.info, c.userNS, c.granted); got != c.want {
			t.Errorf("%+v userNS %v %v: %v", c.info, c.userNS, c.granted, got)
		}
	}
}

func TestSpecRequiresCgroup(t *testing.T) {
	raised := pluginrt.Limits{MemoryMax: "512M", CPUQuota: pluginrt.DefaultLimits.CPUQuota, TasksMax: pluginrt.DefaultLimits.TasksMax}
	for _, c := range []struct {
		info isolationInfo
		lim  pluginrt.Limits
		want bool
	}{
		{isolationInfo{Tier: pluginrt.TierNSRoot}, pluginrt.DefaultLimits, true},
		{isolationInfo{Tier: pluginrt.TierNSRoot, NoCgroup: true}, pluginrt.DefaultLimits, false},
		{isolationInfo{Tier: pluginrt.TierNSRoot, NoCgroup: true}, raised, true},
		{isolationInfo{Tier: pluginrt.TierNSUser}, pluginrt.DefaultLimits, true},
		{isolationInfo{Tier: pluginrt.TierNSUser, NoCgroup: true}, pluginrt.DefaultLimits, false},
		{isolationInfo{Tier: pluginrt.TierNone}, pluginrt.DefaultLimits, false},
		{isolationInfo{Tier: pluginrt.TierNone}, raised, true},
	} {
		if got := requireCgroup(c.info, c.lim); got != c.want {
			t.Errorf("%+v %+v: %v", c.info, c.lim, got)
		}
	}
}

func TestDaemonUnitStoppingMatchesRestartJobs(t *testing.T) {
	for line, want := range map[string]bool{
		"123 trinetra.service restart waiting":          true,
		"123 trinetra.service try-restart running":      true,
		"123 trinetra.service stop running":             true,
		"123 trinetra.service start running":            false,
		"123 other.service restart waiting":             false,
		"123 trinetra-plugin@x.service restart waiting": false,
	} {
		var calls []string
		if got := daemonUnitStopping(recordingExec(map[string]string{"systemctl list-jobs": line + "\n"}, &calls)); got != want {
			t.Errorf("%q: %v, want %v", line, got, want)
		}
	}
}

func TestProbeSystemdBindFilterRunsTheHelperInsideTheHardenedUnit(t *testing.T) {
	var got []string
	x := fakeExec{fn: func(name string, args ...string) ([]byte, error) {
		got = append([]string{name}, args...)
		return nil, nil
	}}
	if err := probeSystemdBindFilter(x, []string{"ProtectProc"}); err != nil {
		t.Fatal(err)
	}
	line := strings.Join(got, " ")
	self, _ := os.Executable()
	for _, want := range []string{"systemd-run --unit trinetra-plugin-probe-", "--wait --collect --quiet", "-p DynamicUser=yes", "-p RuntimeMaxSec=30",
		"-p ExecStartPre=+" + self + " plugin-exec --bind-filter", self + " plugin-exec --bind-verify"} {
		if !strings.Contains(line, want) {
			t.Errorf("command lacks %q:\n%s", want, line)
		}
	}
	if strings.Contains(line, "ProtectProc") {
		t.Errorf("dropped property passed: %s", line)
	}
	x = fakeExec{fn: func(string, ...string) ([]byte, error) { return []byte("Failed: boom"), errors.New("exit status 1") }}
	if err := probeSystemdBindFilter(x, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

func TestPluginExecBindFilterFlagsFailClosed(t *testing.T) {
	var errb strings.Builder
	prevErr := stderr
	stderr = &errb
	t.Cleanup(func() { stderr = prevErr })
	for _, flag := range []string{"--bind-filter", "--sock-filter"} {
		errb.Reset()
		if code := cmdPluginExec([]string{flag}); code != 1 || errb.Len() == 0 {
			t.Errorf("%s: code %d stderr %q", flag, code, errb.String())
		}
	}
}

func TestDaemonBindGapFollowsTheIsolationResult(t *testing.T) {
	clearIsolationForTest(t)
	m := manifest.Manifest{ID: "x", Version: "1.0.0", Permissions: []manifest.Permission{manifest.PermNetOutbound}}
	prev := plugin.HostBindGap
	t.Cleanup(func() { plugin.HostBindGap = prev })
	plugin.HostBindGap = daemonBindGap
	for info, want := range map[isolationInfo]string{
		{Tier: pluginrt.TierNSRoot, NoBindRestriction: true}:    "may also receive connections",
		{Tier: pluginrt.TierNSUser, NoUDPBindRestriction: true}: "UDP traffic on a port it chooses",
		{Tier: pluginrt.TierNSRoot, BindFilter: true}:           "",
	} {
		pluginIsolation.put(info)
		d := plugin.ConsentLines(m, m.Permissions)[0].Desc
		if want == "" && strings.Contains(d, "receive") || want != "" && !strings.Contains(d, want) {
			t.Errorf("%+v: %q", info, d)
		}
	}
}

func TestCLIConsentUsesDaemonTier(t *testing.T) {
	prev := plugin.HostBindGap
	t.Cleanup(func() { plugin.HostBindGap = prev })
	prevNS, prevSD, prevPS, prevABI := isolationProbeNS, isolationProbeSystemd, isolationBindFilterNS, isolationLandlockABI
	t.Cleanup(func() {
		isolationProbeNS, isolationProbeSystemd, isolationBindFilterNS, isolationLandlockABI = prevNS, prevSD, prevPS, prevABI
	})
	probes := 0
	isolationProbeNS = func(bool) error { probes++; return nil }
	isolationProbeSystemd = func(Exec) ([]string, error) { probes++; return nil, nil }
	isolationBindFilterNS = func(string) error { probes++; return nil }
	isolationLandlockABI = func() int { probes++; return 8 }
	for line, wantNote := range map[string]bool{"systemd": false, "systemd (no bind restriction)": true} {
		st := statusWith(plugin.TrustVerified, manifest.PermNetOutbound)
		f := &fakePluginMgr{status: st, list: []plugin.Status{{Installed: st.Installed, Isolation: line}}}
		_, out, errOut := runPluginCmd(t, f, "y\n", "enable", "demo")
		if got := strings.Contains(out, "may also receive connections"); got != wantNote {
			t.Errorf("tier line %q: note shown = %v\n%s%s", line, got, out, errOut)
		}
	}
	if probes != 0 {
		t.Fatalf("the CLI probed the host %d times", probes)
	}
}
