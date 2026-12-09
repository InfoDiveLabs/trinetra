package trinetra

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakePluginMgr struct {
	plugin.Manager
	status   plugin.Status
	enabled  []plugin.EnableRequest
	installs []plugin.InstallRequest
	configs  []plugin.SetConfigRequest
	updates  []plugin.UpdateResult
	list     []plugin.Status
	devSess  plugin.DevSession
	devReqs  []plugin.DevRequest
	detached []string
	plan     plugin.InstallPlan
	disabled []string
	forced   []string
	targets  []plugin.SetTargetsRequest
}

func (f *fakePluginMgr) Plan(ref string) (plugin.InstallPlan, error) {
	if len(f.plan.Steps) > 0 {
		return f.plan, nil
	}
	return plugin.InstallPlan{Steps: []plugin.PlanStep{{ID: "demo"}}}, nil
}
func (f *fakePluginMgr) Disable(id, _, _ string) error {
	f.disabled = append(f.disabled, id)
	return nil
}
func (f *fakePluginMgr) RemoveForce(id, _, _ string) ([]string, error) {
	f.forced = append(f.forced, id)
	return []string{"slo"}, nil
}

func (f *fakePluginMgr) Get(string) (plugin.Status, error) { return f.status, nil }
func (f *fakePluginMgr) SetTargets(r plugin.SetTargetsRequest) error {
	f.targets = append(f.targets, r)
	return nil
}

func (f *fakePluginMgr) Enable(r plugin.EnableRequest) error {
	f.enabled = append(f.enabled, r)
	return nil
}

func (f *fakePluginMgr) Install(r plugin.InstallRequest) (plugin.InstallResult, error) {
	f.installs = append(f.installs, r)
	return plugin.InstallResult{ID: "demo", Version: "1.0.0", Trust: plugin.TrustVerified,
		Permissions: []manifest.Permission{manifest.PermMetricsRead}}, nil
}

func (f *fakePluginMgr) SetConfig(r plugin.SetConfigRequest) error {
	f.configs = append(f.configs, r)
	return nil
}
func (f *fakePluginMgr) Update(plugin.UpdateRequest) ([]plugin.UpdateResult, error) {
	return f.updates, nil
}
func (f *fakePluginMgr) List() ([]plugin.Status, error) { return f.list, nil }
func (f *fakePluginMgr) DevAttach(r plugin.DevRequest) (plugin.DevSession, error) {
	f.devReqs = append(f.devReqs, r)
	return f.devSess, nil
}

func (f *fakePluginMgr) DevDetach(id string) error {
	f.detached = append(f.detached, id)
	return nil
}

func runPluginCmd(t *testing.T, mgr plugin.Manager, stdin string, sub string, args ...string) (code int, out, errOut string) {
	t.Helper()
	prevW, prevO, prevE, prevIn := pluginWithClient, stdout, stderr, pluginStdin
	var ob, eb bytes.Buffer
	stdout, stderr = &ob, &eb
	pluginStdin = strings.NewReader(stdin)
	pluginWithClient = func(f func(plugin.Manager) error) error { return f(mgr) }
	t.Cleanup(func() { pluginWithClient, stdout, stderr, pluginStdin = prevW, prevO, prevE, prevIn })
	code = cmdPluginRuntime(sub, args)
	return code, ob.String(), eb.String()
}

func statusWith(trust plugin.Trust, perms ...manifest.Permission) plugin.Status {
	return plugin.Status{Installed: plugin.Installed{ID: "demo", Version: "1.0.0", Trust: trust,
		Manifest: manifest.Manifest{ID: "demo", Name: "Demo", Version: "1.0.0", Publisher: "Acme", Permissions: perms}}}
}

func TestPluginCmdEnableGroupsConsentByTier(t *testing.T) {
	f := &fakePluginMgr{status: statusWith(plugin.TrustVerified, manifest.PermMetricsRead, manifest.PermHostPower, manifest.PermDockerControl)}
	_, out, _ := runPluginCmd(t, f, "n\n", "enable", "demo")
	crit, high, low := strings.Index(out, "Critical:"), strings.Index(out, "High:"), strings.Index(out, "Low:")
	if crit < 0 || high < crit || low < high {
		t.Fatalf("tier headers missing or out of order: %q", out)
	}
	if i := strings.Index(out, "    - host.power:"); i < crit || i > high {
		t.Fatalf("host.power is not under Critical: %q", out)
	}
}

func TestPluginCmdEnableVerifiedSinglePrompt(t *testing.T) {
	f := &fakePluginMgr{status: statusWith(plugin.TrustVerified, manifest.PermMetricsRead, manifest.PermNetOutbound)}
	code, out, errOut := runPluginCmd(t, f, "y\n", "enable", "demo")
	if code != 0 {
		t.Fatalf("code %d %s", code, errOut)
	}
	if strings.Count(out, "[y/N]") != 1 || !strings.Contains(out, "    - metrics.read: "+manifest.Describe(manifest.PermMetricsRead)) {
		t.Fatalf("out = %q", out)
	}
	if len(f.enabled) != 1 || len(f.enabled[0].Accepted) != 2 || f.enabled[0].AcknowledgedRisk || f.enabled[0].Via != "cli" {
		t.Fatalf("enabled = %+v", f.enabled)
	}
	f.enabled = nil
	code, _, _ = runPluginCmd(t, f, "n\n", "enable", "demo")
	if code == 0 || len(f.enabled) != 0 {
		t.Fatalf("declined prompt enabled: %d %v", code, f.enabled)
	}
}

func TestPluginCmdEnableUnverifiedPerPermission(t *testing.T) {
	f := &fakePluginMgr{status: statusWith(plugin.TrustUnverified, manifest.PermMetricsRead, manifest.PermNetOutbound)}
	code, out, errOut := runPluginCmd(t, f, "yes\ny\ny\n", "enable", "demo")
	if code != 0 {
		t.Fatalf("code %d %s", code, errOut)
	}
	if !strings.Contains(out, "UNVERIFIED") || !strings.Contains(out, `Type "yes" to continue:`) ||
		!strings.Contains(out, "Allow metrics.read (") || !strings.Contains(out, "Allow net.outbound (") {
		t.Fatalf("out = %q", out)
	}
	if len(f.enabled) != 1 || !f.enabled[0].AcknowledgedRisk || len(f.enabled[0].Accepted) != 2 {
		t.Fatalf("enabled = %+v", f.enabled)
	}
}

func TestPluginCmdEnableUnverifiedAbortOnAnyNo(t *testing.T) {
	for _, in := range []string{"no\n", "yes\ny\nn\n", "yes\nn\n", ""} {
		f := &fakePluginMgr{status: statusWith(plugin.TrustUnverified, manifest.PermMetricsRead, manifest.PermNetOutbound)}
		code, _, errOut := runPluginCmd(t, f, in, "enable", "demo")
		if code == 0 || len(f.enabled) != 0 || !strings.Contains(errOut, "nothing granted") {
			t.Errorf("input %q: code %d enabled %v err %q", in, code, f.enabled, errOut)
		}
	}
}

func TestPluginCmdEnableAcceptFlagMustMatch(t *testing.T) {
	f := &fakePluginMgr{status: statusWith(plugin.TrustVerified, manifest.PermMetricsRead, manifest.PermNetOutbound)}
	if code, _, errOut := runPluginCmd(t, f, "", "enable", "demo", "--accept=metrics.read"); code != 1 || !strings.Contains(errOut, "exactly") {
		t.Fatalf("partial accept: %d %q", code, errOut)
	}
	if code, _, _ := runPluginCmd(t, f, "", "enable", "demo", "--accept=metrics.read,net.outbound,exec"); code != 1 {
		t.Fatalf("extra accept: %d", code)
	}
	if code, _, errOut := runPluginCmd(t, f, "", "enable", "demo", "--accept=net.outbound,metrics.read"); code != 0 {
		t.Fatalf("exact accept: %d %q", code, errOut)
	}
	if len(f.enabled) != 1 {
		t.Fatalf("enabled = %+v", f.enabled)
	}
	u := &fakePluginMgr{status: statusWith(plugin.TrustUnverified, manifest.PermMetricsRead)}
	if code, _, errOut := runPluginCmd(t, u, "", "enable", "demo", "--accept=metrics.read"); code != 1 || !strings.Contains(errOut, "--i-understand-the-risk") {
		t.Fatalf("unverified without risk flag: %d %q", code, errOut)
	}
	if code, _, _ := runPluginCmd(t, u, "", "enable", "demo", "--accept=metrics.read", "--i-understand-the-risk"); code != 0 || !u.enabled[0].AcknowledgedRisk {
		t.Fatalf("unverified with flag: %d %+v", code, u.enabled)
	}
}

func TestPluginCmdEnablePendingUsesStagedPermissions(t *testing.T) {
	st := statusWith(plugin.TrustVerified, manifest.PermMetricsRead)
	st.Pending = &plugin.PendingUpdate{Version: "2.0.0", Trust: plugin.TrustVerified,
		Manifest: manifest.Manifest{Name: "Demo", Publisher: "Acme", Permissions: []manifest.Permission{manifest.PermMetricsRead, manifest.PermAlertsRaise}}}
	f := &fakePluginMgr{status: st}
	code, out, _ := runPluginCmd(t, f, "y\n", "enable", "demo")
	if code != 0 || !strings.Contains(out, "alerts.raise") || !f.enabled[0].Pending || len(f.enabled[0].Accepted) != 2 {
		t.Fatalf("%d %q %+v", code, out, f.enabled)
	}
}

func TestPluginCmdInstallPrintsTrustAndNextStep(t *testing.T) {
	f := &fakePluginMgr{}
	code, out, errOut := runPluginCmd(t, f, "", "install", "demo@1.0.0")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	for _, want := range []string{"installed demo 1.0.0 (verified)", "metrics.read", "trinetra plugin enable demo"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if f.installs[0].Ref != "demo@1.0.0" || f.installs[0].Via != "cli" {
		t.Fatalf("install req = %+v", f.installs[0])
	}
	runPluginCmd(t, f, "", "install", "./pkg/demo.tar.gz")
	if !filepath.IsAbs(f.installs[1].Ref) {
		t.Fatalf("file ref not absolute: %s", f.installs[1].Ref)
	}
	runPluginCmd(t, f, "", "install", "https://x.example/p.tgz", "--sha256", "abc")
	if f.installs[2].Ref != "https://x.example/p.tgz" || f.installs[2].ExpectSHA256 != "abc" {
		t.Fatalf("url req = %+v", f.installs[2])
	}
}

func TestPluginCmdSetParsesPairs(t *testing.T) {
	f := &fakePluginMgr{}
	code, _, errOut := runPluginCmd(t, f, "s3cret value\n", "set", "demo", "url=http://a/?x=1&y=2", "token=-", "name=")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	got := f.configs[0]
	if got.ID != "demo" || got.Values["url"] != "http://a/?x=1&y=2" || got.Values["token"] != "s3cret value" || got.Values["name"] != "" {
		t.Fatalf("config = %+v", got)
	}
	if code, _, _ := runPluginCmd(t, f, "", "set", "demo", "bogus"); code != 2 {
		t.Fatalf("bad pair exit %d", code)
	}
	if code, _, _ := runPluginCmd(t, f, "", "set", "demo"); code != 2 {
		t.Fatalf("no pairs exit %d", code)
	}
}

func TestPluginCmdListTable(t *testing.T) {
	f := &fakePluginMgr{list: []plugin.Status{
		{Installed: plugin.Installed{ID: "alpha", Version: "1.0.0", Trust: plugin.TrustVerified, State: plugin.StateEnabled}, UpdateAvailable: "1.1.0", Isolation: "namespaces-root (no cgroup limits)"},
		{Installed: plugin.Installed{ID: "beta", Version: "0.2.0", Trust: plugin.TrustUnverified, State: plugin.StateInstalled}},
	}}
	_, out, _ := runPluginCmd(t, f, "", "list")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || strings.Fields(lines[0])[0] != "ID" || strings.Join(strings.Fields(lines[0]), " ") != "ID VERSION TRUST STATE UPDATE ISOLATION" {
		t.Fatalf("out = %q", out)
	}
	if strings.Join(strings.Fields(lines[1]), " ") != "alpha 1.0.0 verified enabled 1.1.0 namespaces-root (no cgroup limits)" || strings.Join(strings.Fields(lines[2]), " ") != "beta 0.2.0 unverified installed - -" {
		t.Fatalf("rows = %q", lines)
	}
}

func TestPluginCmdUpdateShowsReconsent(t *testing.T) {
	f := &fakePluginMgr{updates: []plugin.UpdateResult{
		{ID: "a", From: "1.0.0", To: "1.1.0"},
		{ID: "b", From: "1.0.0", To: "2.0.0", NeedsConsent: []manifest.Permission{manifest.PermNetOutbound}},
	}}
	code, out, _ := runPluginCmd(t, f, "", "update", "--all")
	if code != 0 || !strings.Contains(out, "a 1.0.0 -> 1.1.0") ||
		!strings.Contains(out, "run: trinetra plugin enable b (new permissions: net.outbound)") {
		t.Fatalf("%d %q", code, out)
	}
	f.updates = []plugin.UpdateResult{{ID: "c", Error: "boom"}}
	if code, _, _ := runPluginCmd(t, f, "", "update", "c"); code != 1 {
		t.Fatalf("failed update exit %d", code)
	}
}

func writeDevManifest(t *testing.T, dir string, perms ...manifest.Permission) {
	t.Helper()
	b, err := json.Marshal(manifest.Manifest{Schema: 1, ID: "devplug", Name: "Dev", Version: "1.0.0", Publisher: "tester", Description: "d", HostAPI: "^1.0", Permissions: perms,
		Binaries: []manifest.Binary{{OS: "linux", Arch: "amd64", SHA256: strings.Repeat("a", 64), Size: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func devTTY(t *testing.T, v bool) {
	t.Helper()
	prev := pluginStdinIsTTY
	pluginStdinIsTTY = func() bool { return v }
	t.Cleanup(func() { pluginStdinIsTTY = prev })
}

func TestPluginCmdDevPromptsPerPermission(t *testing.T) {
	dir := t.TempDir()
	writeDevManifest(t, dir, manifest.PermMetricsRead, manifest.PermNetOutbound)
	bin := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := &fakePluginMgr{devSess: plugin.DevSession{ID: "devplug", Token: "tok"}}
	devTTY(t, true)
	code, out, errOut := runPluginCmd(t, f, "y\ny\n", "dev", dir, "--bin", bin)
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if strings.Count(out, "[y/N]") != 2 {
		t.Fatalf("want one prompt per permission: %q", out)
	}
	if len(f.devReqs) != 1 || len(f.devReqs[0].Accepted) != 2 {
		t.Fatalf("accepted = %+v", f.devReqs)
	}
}

func TestPluginCmdDevRefusesWithoutTTY(t *testing.T) {
	dir := t.TempDir()
	writeDevManifest(t, dir, manifest.PermMetricsRead)
	f := &fakePluginMgr{devSess: plugin.DevSession{ID: "devplug", Token: "tok"}}
	devTTY(t, false)
	code, _, errOut := runPluginCmd(t, f, "y\n", "dev", dir)
	if code == 0 || !strings.Contains(errOut, "terminal") {
		t.Fatalf("code %d err %q", code, errOut)
	}
	if len(f.devReqs) != 0 {
		t.Fatalf("attached without a terminal: %+v", f.devReqs)
	}
}

func TestPluginCmdDevAbortGrantsNothing(t *testing.T) {
	dir := t.TempDir()
	writeDevManifest(t, dir, manifest.PermMetricsRead)
	f := &fakePluginMgr{devSess: plugin.DevSession{ID: "devplug", Token: "tok"}}
	devTTY(t, true)
	code, _, _ := runPluginCmd(t, f, "n\n", "dev", dir)
	if code == 0 || len(f.devReqs) != 0 {
		t.Fatalf("code %d reqs %+v", code, f.devReqs)
	}
}

func TestPluginCmdDevPrintsBanner(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "run.sh")
	script := "#!/bin/sh\ntest \"$TRINETRA_PLUGIN_ID\" = devplug && test -r \"$TRINETRA_PLUGIN_TOKEN_FILE\" && test \"$TRINETRA_PLUGIN_DEV\" = 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	writeDevManifest(t, dir, manifest.PermMetricsRead)
	f := &fakePluginMgr{devSess: plugin.DevSession{ID: "devplug", Token: "tok", HostSocket: "/h.sock", PluginSocket: "/p.sock"}}
	devTTY(t, true)
	code, out, errOut := runPluginCmd(t, f, "y\n", "dev", dir, "--bin", bin)
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	if !strings.Contains(out, "DEV MODE: devplug is unsigned and NOT sandboxed. Do not use on production hosts.") {
		t.Fatalf("out = %q", out)
	}
	if strings.Contains(out, "plugin exited") {
		t.Fatalf("plugin env check failed: %q", out)
	}
	if len(f.detached) != 1 || f.detached[0] != "devplug" {
		t.Fatalf("detached = %v", f.detached)
	}
}

func TestPluginCmdStatusAndDaemonDown(t *testing.T) {
	st := statusWith(plugin.TrustVerified, manifest.PermMetricsRead)
	st.Running, st.Restarts, st.State = true, 2, plugin.StateEnabled
	st.Consents = []plugin.ConsentRecord{{Actor: "root", Via: "cli", Version: "1.0.0", Permissions: st.Manifest.Permissions}}
	st.Health = plugin.Health{Connected: true, Status: protocol.StatusReport{State: "ok"}, RecentLogs: []protocol.LogEntry{{Level: "info", Message: "hello"}}}
	f := &fakePluginMgr{status: st}
	code, out, _ := runPluginCmd(t, f, "", "status", "demo")
	for _, want := range []string{"running:  true (restarts 2)", "health:   ok", "root via cli", "[info] hello"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
	prev := pluginWithClient
	t.Cleanup(func() { pluginWithClient = prev })
	pluginWithClient = func(func(plugin.Manager) error) error { return errDaemonDown }
	var eb bytes.Buffer
	prevE := stderr
	stderr = &eb
	t.Cleanup(func() { stderr = prevE })
	if code := cmdPluginRuntime("list", nil); code != 1 || !errors.Is(errDaemonDown, errDaemonDown) || !strings.Contains(eb.String(), "not reachable") {
		t.Fatalf("daemon down: %d %q", code, eb.String())
	}
}

func TestPluginCmdBind(t *testing.T) {
	f := &bindFake{}
	code, out, errOut := runPluginCmd(t, f, "", "bind", "slo", "checks@1", "uptime")
	if code != 0 || !strings.Contains(out, "slo now uses uptime for checks@1") {
		t.Fatalf("code %d out %q err %q", code, out, errOut)
	}
	r := f.reqs[0]
	if r.Consumer != "slo" || r.Capability != "checks@1" || r.Provider != "uptime" || r.Via != "cli" || r.Actor == "" {
		t.Fatalf("%+v", r)
	}
	if code, _, _ := runPluginCmd(t, f, "", "bind", "slo", "checks@1"); code != 2 {
		t.Fatalf("code %d", code)
	}
}

func TestPluginStatusShowsBindings(t *testing.T) {
	st := statusWith(plugin.TrustVerified)
	st.Requires = []plugin.RequirementStatus{{Capability: "checks@1", Provider: "comm", Unverified: true, State: plugin.ReqBound}}
	st.Provides = []plugin.ProvideStatus{{Capability: "slo@1", Minor: 1, Consumers: []string{"a", "b"}}}
	_, out, _ := runPluginCmd(t, &fakePluginMgr{status: st}, "", "status", "demo")
	for _, want := range []string{"requires: checks@1: bound (comm, unverified)", "provides: slo@1.1, used by a, b"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
}

type bindFake struct {
	plugin.Manager
	reqs []plugin.BindRequest
}

func (b *bindFake) Bind(r plugin.BindRequest) error { b.reqs = append(b.reqs, r); return nil }

func TestInstallPrintsPlan(t *testing.T) {
	f := &fakePluginMgr{plan: plugin.InstallPlan{Steps: []plugin.PlanStep{
		{ID: "up", Name: "Uptime", Version: "0.3.0", Trust: plugin.TrustVerified, Provides: []string{"checks@1"}, Permissions: []manifest.Permission{manifest.PermMetricsRead}, For: "demo", SHA256: "aa", Details: []string{"logs.files: /var/log/x\x1b[31m"}},
		{ID: "demo", Name: "Demo", Version: "1.0.0", SHA256: "bb"}}, Notes: []string{"choose a provider: trinetra plugin bind demo checks@1 comm"}}}
	code, out, errOut := runPluginCmd(t, f, "y\n", "install", "demo")
	if code != 0 || !strings.Contains(out, "also installs: Uptime 0.3.0 (provides checks@1) — asks for: metrics.read") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if len(f.installs) != 2 || f.installs[0].Ref != "up@0.3.0" || !f.installs[0].RequireVerified || f.installs[0].ExpectSHA256 != "aa" ||
		f.installs[1].Ref != "demo" || f.installs[1].ExpectSHA256 != "bb" {
		t.Fatalf("%+v", f.installs)
	}
	if !strings.Contains(out, "note: choose a provider: trinetra plugin bind demo checks@1 comm") || strings.Contains(out, "\x1b") || !strings.Contains(out, "logs.files: /var/log/x") {
		t.Fatalf("%q", out)
	}
	f.installs = nil
	if code, _, _ := runPluginCmd(t, f, "n\n", "install", "demo"); code == 0 || len(f.installs) != 0 {
		t.Fatalf("declined plan installed %+v", f.installs)
	}
}

func TestDisableWarnsAffectedConsumers(t *testing.T) {
	f := &fakePluginMgr{status: plugin.Status{Provides: []plugin.ProvideStatus{{Capability: "checks@1", Consumers: []string{"slo", "digest"}}}}}
	code, out, _ := runPluginCmd(t, f, "", "disable", "up")
	if code != 0 || !strings.Contains(out, "warning: up provides checks@1 to slo, digest") || len(f.disabled) != 1 {
		t.Fatalf("%d %q", code, out)
	}
}

func TestRemoveForceFlag(t *testing.T) {
	f := &fakePluginMgr{}
	code, out, _ := runPluginCmd(t, f, "", "remove", "up", "--force")
	if code != 0 || len(f.forced) != 1 || !strings.Contains(out, "disabled slo") {
		t.Fatalf("%d %q %v", code, out, f.forced)
	}
	if code, _, _ := runPluginCmd(t, f, "", "disable", "up", "--force"); code != 2 {
		t.Fatalf("disable --force: %d", code)
	}
}

func TestPluginLintCatalogFlag(t *testing.T) {
	root := t.TempDir()
	plug := filepath.Join(root, "plugins", "hello")
	if err := os.MkdirAll(plug, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "capabilities"), 0o755); err != nil {
		t.Fatal(err)
	}
	mf := `{"schema":1,"id":"hello","name":"Hello","version":"1.0.0","publisher":"InfoDive","description":"Says hello",
 "host_api":"^1.2","permissions":[],"binaries":[],"requires":[{"capability":"checks@1"}],"contributes":{}}`
	if err := os.WriteFile(filepath.Join(plug, "plugin.json"), []byte(mf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plug, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, errOut := runPluginCmd(t, &fakePluginMgr{}, "", "lint", "--catalog", filepath.Join(root, "capabilities"), plug)
	if !strings.Contains(errOut, "cap-unknown") {
		t.Fatalf("with catalog: %q", errOut)
	}
	_, _, errOut = runPluginCmd(t, &fakePluginMgr{}, "", "lint", plug)
	if strings.Contains(errOut, "cap-unknown") {
		t.Fatalf("without catalog: %q", errOut)
	}
}

func TestInstallPlanMarksUpdatedProviders(t *testing.T) {
	f := &fakePluginMgr{plan: plugin.InstallPlan{Steps: []plugin.PlanStep{
		{ID: "up", Name: "Uptime", Version: "0.3.0", Installed: true, Provides: []string{"checks@1"}}, {ID: "demo", Name: "Demo", Version: "1.0.0"}}}}
	_, out, _ := runPluginCmd(t, f, "y\n", "install", "demo")
	if !strings.Contains(out, "also updates: Uptime 0.3.0") {
		t.Fatalf("%q", out)
	}
}

func TestEnablePendingPrintsCapabilityChanges(t *testing.T) {
	st := statusWith(plugin.TrustVerified, manifest.PermMetricsRead)
	st.Pending = &plugin.PendingUpdate{Version: "2.0.0", Trust: plugin.TrustVerified, Manifest: st.Manifest,
		NewRequires: []string{"checks@1"}, NewProvides: []string{"inv@1"}, RemovedProvides: []string{"old@1"}, Affected: []string{"slo"}}
	st.ConsentNotes = []string{"Uses Checks from Uptime\x1b[31m: reads check results"}
	f := &fakePluginMgr{status: st}
	code, out, errOut := runPluginCmd(t, f, "y\n", "enable", "demo")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	for _, want := range []string{"adds requirement: checks@1", "adds provided capability: inv@1", "removes provided capability: old@1 (used by: slo)", "Uses Checks from Uptime"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %q", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Fatal("unsanitised note")
	}
}

func TestEnablePendingPrintsRebinds(t *testing.T) {
	st := statusWith(plugin.TrustUnverified, manifest.PermMetricsRead)
	st.Pending = &plugin.PendingUpdate{Version: "2.0.0", Trust: plugin.TrustUnverified, Manifest: st.Manifest, Rebind: []string{"slo"}}
	f := &fakePluginMgr{status: st}
	_, out, _ := runPluginCmd(t, f, "y\ny\ny\n", "enable", "demo")
	if !strings.Contains(out, "needs a new bind after this update: slo") {
		t.Fatalf("%q", out)
	}
}

func TestUpdatePrintsEnableToStart(t *testing.T) {
	f := &fakePluginMgr{updates: []plugin.UpdateResult{{ID: "demo", From: "1.0.0", To: "1.1.0", NeedsEnable: true}}}
	_, out, _ := runPluginCmd(t, f, "", "update", "demo")
	if !strings.Contains(out, "demo 1.0.0 -> 1.1.0: updated; enable to start: trinetra plugin enable demo") {
		t.Fatalf("%q", out)
	}
}

func TestPluginStatusProvidesWithoutConsumers(t *testing.T) {
	st := statusWith(plugin.TrustVerified)
	st.Provides = []plugin.ProvideStatus{{Capability: "checks@1", Minor: 0}}
	_, out, _ := runPluginCmd(t, &fakePluginMgr{status: st}, "", "status", "demo")
	if !strings.Contains(out, "provides: checks@1.0\n") || strings.Contains(out, "used by") {
		t.Fatalf("%q", out)
	}
}
