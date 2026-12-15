package trinetra

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func dockerStatus(trust plugin.Trust) plugin.Status {
	st := statusWith(trust, manifest.PermMetricsRead, manifest.PermDockerControl)
	st.Manifest.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}}}
	return st
}

func TestEnableContainersFlag(t *testing.T) {
	f := &fakePluginMgr{status: dockerStatus(plugin.TrustVerified)}
	code, _, errOut := runPluginCmd(t, f, "y\n", "enable", "demo", "--containers", "db,web-*")
	if code != 0 {
		t.Fatalf("code %d %s", code, errOut)
	}
	got := f.enabled[0].Targets
	if len(got) != 1 || strings.Join(got[manifest.PermDockerControl], " ") != "db web-*" {
		t.Errorf("targets = %v", got)
	}
}

func TestEnableFlagForMissingKindIsError(t *testing.T) {
	f := &fakePluginMgr{status: dockerStatus(plugin.TrustVerified)}
	code, _, errOut := runPluginCmd(t, f, "y\n", "enable", "demo", "--units=sshd")
	if code == 0 || !strings.Contains(errOut, "units") || len(f.enabled) != 0 {
		t.Errorf("code %d err %q enabled %v", code, errOut, f.enabled)
	}
}

func TestEnableConfirmID(t *testing.T) {
	f := &fakePluginMgr{status: dockerStatus(plugin.TrustUnverified)}
	mf := f.status.Manifest
	code, _, errOut := runPluginCmd(t, f, "", "enable", "demo", "--accept=metrics.read,docker.control", "--i-understand-the-risk", "--confirm-id", "demo", "--consent="+plugin.ConsentDigest(mf, mf.Permissions, ""))
	if code != 0 || f.enabled[0].TypedID != "demo" {
		t.Fatalf("code %d %s enabled %+v", code, errOut, f.enabled)
	}
}

func TestEnableUnverifiedPromptsForID(t *testing.T) {
	f := &fakePluginMgr{status: dockerStatus(plugin.TrustUnverified)}
	code, out, errOut := runPluginCmd(t, f, "yes\ny\ny\ndemo\n", "enable", "demo")
	if code != 0 || !strings.Contains(out, "Type the plugin id to confirm") || f.enabled[0].TypedID != "demo" {
		t.Fatalf("code %d %s out %s enabled %+v", code, errOut, out, f.enabled)
	}
}

func TestScopeCommandShowsAndSets(t *testing.T) {
	st := dockerStatus(plugin.TrustVerified)
	st.Granted = st.Manifest.Permissions
	st.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"web-*"}}}}
	f := &fakePluginMgr{status: st}
	code, out, errOut := runPluginCmd(t, f, "", "scope", "demo")
	if code != 0 || !strings.Contains(out, "docker.control") || !strings.Contains(out, "restart") || !strings.Contains(out, "web-*") || len(f.targets) != 0 {
		t.Fatalf("show: code %d %s out %q", code, errOut, out)
	}
	code, _, errOut = runPluginCmd(t, f, "", "scope", "demo", "--containers=db")
	if code != 0 || len(f.targets) != 1 || f.targets[0].Via != "cli" || strings.Join(f.targets[0].Targets[manifest.PermDockerControl], "") != "db" {
		t.Fatalf("set: code %d %s targets %+v", code, errOut, f.targets)
	}
	if code, _, _ = runPluginCmd(t, f, "", "scope", "demo", "--guests=a"); code == 0 {
		t.Error("flag for a kind no permission has accepted")
	}
}

func TestInfoShowsTier(t *testing.T) {
	f := &fakePluginMgr{status: dockerStatus(plugin.TrustVerified)}
	code, out, errOut := runPluginCmd(t, f, "", "info", "demo")
	if code != 0 {
		t.Fatalf("code %d %s", code, errOut)
	}
	for _, want := range []string{"docker.control", "high", "metrics.read", "low"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
}

type pushMgr struct {
	*fakePluginMgr
	pushes []plugin.PushRequest
}

func (p *pushMgr) Push(r plugin.PushRequest) (plugin.PushResult, error) {
	if !r.Preview {
		p.pushes = append(p.pushes, r)
	}
	return plugin.PushResult{}, nil
}

func runPush(t *testing.T, m plugin.Manager, stdin string, args ...string) (int, string) {
	t.Helper()
	prevW, prevO, prevE, prevIn := pluginWithClient, stdout, stderr, pushStdin
	var ob, eb strings.Builder
	stdout, stderr, pushStdin = &ob, &eb, strings.NewReader(stdin)
	pluginWithClient = func(f func(plugin.Manager) error) error { return f(m) }
	t.Cleanup(func() { pluginWithClient, stdout, stderr, pushStdin = prevW, prevO, prevE, prevIn })
	return cmdPluginPush(args), eb.String()
}

func TestPushTargetFlagsAndConfirmID(t *testing.T) {
	m := &pushMgr{fakePluginMgr: &fakePluginMgr{status: dockerStatus(plugin.TrustUnverified)}}
	code, errOut := runPush(t, m, "", "demo", "--nodes", "n1", "--containers", "db", "--accept=metrics.read,docker.control", "--i-understand-the-risk", "--confirm-id", "demo", "--yes")
	if code != 0 || len(m.pushes) != 1 {
		t.Fatalf("code %d %s", code, errOut)
	}
	if p := m.pushes[0]; p.TypedID != "demo" || strings.Join(p.Targets[manifest.PermDockerControl], "") != "db" {
		t.Errorf("push = %+v", p)
	}
	if code, _ := runPush(t, m, "y\n", "demo", "--nodes", "n1", "--guests", "a"); code == 0 {
		t.Error("flag for a missing kind accepted")
	}
}

func TestInstallConfirmIDAndTrailingFlag(t *testing.T) {
	f := &fakePluginMgr{status: dockerStatus(plugin.TrustVerified)}
	if code, _, errOut := runPluginCmd(t, f, "", "install", "demo", "--confirm-id", "demo"); code != 0 || f.installs[0].TypedID != "demo" {
		t.Fatalf("code %d %s %+v", code, errOut, f.installs)
	}
	if code, _, _ := runPluginCmd(t, f, "y\n", "enable", "demo", "--containers"); code != 2 {
		t.Errorf("trailing flag code %d, want 2", code)
	}
}

func TestScopeNoneClearsTargets(t *testing.T) {
	st := dockerStatus(plugin.TrustVerified)
	st.Granted = st.Manifest.Permissions
	f := &fakePluginMgr{status: st}
	if code, _, e := runPluginCmd(t, f, "", "scope", "demo", "--containers", "none"); code != 0 || len(f.targets) != 1 {
		t.Fatalf("code %d %s", code, e)
	}
	if got, ok := f.targets[0].Targets[manifest.PermDockerControl]; !ok || len(got) != 0 {
		t.Errorf("targets = %v", f.targets[0].Targets)
	}
}

func TestScopeCommandShowsOnlyKnownVerbs(t *testing.T) {
	st := dockerStatus(plugin.TrustVerified)
	st.Granted = st.Manifest.Permissions
	st.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart", "wipe-host"}}}}
	code, out, _ := runPluginCmd(t, &fakePluginMgr{status: st}, "", "scope", "demo")
	if code != 0 || !strings.Contains(out, "verbs:   restart\n") || strings.Contains(out, "wipe-host") {
		t.Fatalf("code %d out %q", code, out)
	}
}

func TestInfoShowsGrantedScope(t *testing.T) {
	st := dockerStatus(plugin.TrustVerified)
	st.State = plugin.StateEnabled
	st.GrantedScope = manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart", "stop"}, Targets: []string{"web-*", "db"}}}}
	f := &fakePluginMgr{status: st}
	code, out, errOut := runPluginCmd(t, f, "", "info", "demo")
	if code != 0 {
		t.Fatalf("code %d %s", code, errOut)
	}
	if !strings.Contains(out, "granted docker.control: verbs restart, stop; targets web-*, db") {
		t.Errorf("no granted scope in %q", out)
	}
	st.GrantedScope.Perms[manifest.PermDockerControl] = manifest.PermScope{Verbs: []string{"restart"}}
	_, out, _ = runPluginCmd(t, f, "", "info", "demo")
	if !strings.Contains(out, "granted docker.control: verbs restart; targets none") {
		t.Errorf("empty targets not shown as none in %q", out)
	}
}
