package pluginrt

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func (e *env) addScopedPackage(id, version string, mut func(*manifest.Manifest)) {
	e.t.Helper()
	m := testManifest(id, func(m *manifest.Manifest) {
		m.Version = version
		m.HostAPI = "^1.2"
		mut(m)
	})
	url := "https://reg.example/" + id + "-" + version + ".tgz"
	e.pkgs[url] = buildPackage(e.t, packageFiles(e.t, m, true))
	if cur, ok := e.reg.latest[id]; !ok || cmpVersion(version, cur) > 0 {
		e.reg.latest[id] = version
	}
}

func logsManifest(patterns ...string) func(*manifest.Manifest) {
	return func(m *manifest.Manifest) {
		m.Permissions = []manifest.Permission{manifest.PermMetricsRead, manifest.PermLogsFiles}
		m.LogFiles = patterns
	}
}

func (e *env) installScoped(id string, mut func(*manifest.Manifest)) {
	e.t.Helper()
	e.addScopedPackage(id, "1.0.0", mut)
	res, err := e.m.Install(plugin.InstallRequest{Ref: id, Actor: "root", Via: "cli"})
	if err != nil {
		e.t.Fatal(err)
	}
	rec, _ := e.store.Load(id)
	req := plugin.EnableRequest{ID: id, Actor: "root", Via: "cli", Accepted: res.Permissions, ConsentDigest: plugin.ConsentDigest(rec.Manifest, rec.Manifest.Permissions, rec.PackageSHA256)}
	if err := e.m.Enable(req); err != nil {
		e.t.Fatal(err)
	}
}

func TestPlanUpdateIncludesWidenedScope(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", logsManifest("/var/log/nginx/*.log"))
	e.addScopedPackage("demo", "1.0.1", logsManifest("/var/log/nginx/*.log", "/var/log/mysql/*.log"))
	rec, _ := e.store.Load("demo")
	next := testManifest("demo", logsManifest("/var/log/nginx/*.log", "/var/log/mysql/*.log"))
	if got, _ := PlanUpdate(rec, next); !reflect.DeepEqual(got, []manifest.Permission{manifest.PermLogsFiles}) {
		t.Fatalf("PlanUpdate = %v", got)
	}
	if !needsConsent(rec, next, rec.Trust) {
		t.Fatal("needsConsent = false")
	}
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ = e.store.Load("demo")
	if rec.Version != "1.0.0" || rec.Pending == nil || !reflect.DeepEqual(rec.Pending.NewPermissions, []manifest.Permission{manifest.PermLogsFiles}) {
		t.Fatalf("rec = %+v", rec)
	}
	if !reflect.DeepEqual(rec.GrantedScope.LogFiles, []string{"/var/log/nginx/*.log"}) {
		t.Fatalf("granted scope changed: %+v", rec.GrantedScope)
	}
	if reg := e.sup.starts[len(e.sup.starts)-1]; !reflect.DeepEqual(reg.rec.GrantedScope.LogFiles, []string{"/var/log/nginx/*.log"}) {
		t.Fatalf("running scope = %+v", reg.rec.GrantedScope)
	}
}

func TestUpdateWithSameScopeNeedsNoConsent(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", logsManifest("/var/log/nginx/*.log"))
	e.addScopedPackage("demo", "1.0.1", logsManifest("/var/log/nginx/*.log"))
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.1" || rec.Pending != nil || !reflect.DeepEqual(rec.GrantedScope, manifest.Scope{LogFiles: []string{"/var/log/nginx/*.log"}}) {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestUpdateNarrowingScopeNarrowsGrant(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", logsManifest("/var/log/nginx/*.log", "/var/log/syslog"))
	e.addScopedPackage("demo", "1.0.1", logsManifest("/var/log/syslog"))
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.1" || !reflect.DeepEqual(rec.GrantedScope.LogFiles, []string{"/var/log/syslog"}) {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestEnableRecordsScope(t *testing.T) {
	want := manifest.Scope{LogFiles: []string{"/var/log/nginx/*.log"}, Resources: &manifest.Resources{Memory: "512M"}}
	mut := func(m *manifest.Manifest) {
		m.Permissions = []manifest.Permission{manifest.PermLogsFiles, manifest.PermResourcesRaise}
		m.LogFiles = want.LogFiles
		m.Resources = want.Resources
	}
	e := newEnv(t)
	e.installScoped("demo", mut)
	rec, _ := e.store.Load("demo")
	if !reflect.DeepEqual(rec.GrantedScope, want) || !reflect.DeepEqual(rec.Consents[len(rec.Consents)-1].Scope, want) {
		t.Fatalf("scope = %+v consent = %+v", rec.GrantedScope, rec.Consents)
	}

	pend := plugin.Installed{ID: "demo", Version: "1.0.0", Trust: plugin.TrustVerified,
		Manifest: testManifest("demo"),
		Pending:  &plugin.PendingUpdate{Version: "2.0.0", Trust: plugin.TrustVerified, Manifest: testManifest("demo", mut)}}
	c, err := CheckEnable(pend, plugin.EnableRequest{Pending: true, Accepted: []manifest.Permission{manifest.PermLogsFiles, manifest.PermResourcesRaise},
		ConsentDigest: plugin.ConsentDigest(pend.Pending.Manifest, pend.Pending.Manifest.Permissions, pend.Pending.PackageSHA256)}, testPolicy, 1)
	if err != nil || !reflect.DeepEqual(c.Scope, want) {
		t.Fatalf("pending consent = %+v %v", c, err)
	}
}

func TestEnablePendingRecordsPendingScope(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", logsManifest("/var/log/nginx/*.log"))
	e.addScopedPackage("demo", "1.0.1", logsManifest("/var/log/*.log"))
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec0, _ := e.store.Load("demo")
	dig := plugin.ConsentDigest(rec0.Pending.Manifest, rec0.Pending.Manifest.Permissions, rec0.Pending.PackageSHA256)
	if err := e.m.Enable(plugin.EnableRequest{ID: "demo", Pending: true, Accepted: []manifest.Permission{manifest.PermMetricsRead, manifest.PermLogsFiles}, ConsentDigest: dig}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.1" || !reflect.DeepEqual(rec.GrantedScope.LogFiles, []string{"/var/log/*.log"}) {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestUpdateDroppingPermissionDropsScope(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", logsManifest("/var/log/nginx/*.log"))
	e.addScopedPackage("demo", "1.0.1", func(m *manifest.Manifest) {})
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Version != "1.0.1" || len(rec.GrantedScope.LogFiles) != 0 {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestDisableClearsScope(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", logsManifest("/var/log/nginx/*.log"))
	if err := e.m.Disable("demo", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if !reflect.DeepEqual(rec.GrantedScope, manifest.Scope{}) {
		t.Fatalf("scope = %+v", rec.GrantedScope)
	}
}

func TestResourcesWidenedNeedsConsent(t *testing.T) {
	res := func(r manifest.Resources) func(*manifest.Manifest) {
		return func(m *manifest.Manifest) {
			m.Permissions = []manifest.Permission{manifest.PermResourcesRaise}
			m.Resources = &r
		}
	}
	e := newEnv(t)
	e.installScoped("demo", res(manifest.Resources{Memory: "512M"}))
	e.addScopedPackage("demo", "1.0.1", res(manifest.Resources{Memory: "1G"}))
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	if rec.Pending == nil || !reflect.DeepEqual(rec.Pending.NewPermissions, []manifest.Permission{manifest.PermResourcesRaise}) ||
		rec.GrantedScope.Resources.Memory != "512M" {
		t.Fatalf("rec = %+v", rec)
	}
}

func TestInstallRefusedAboveCeiling(t *testing.T) {
	rows := []struct {
		res  manifest.Resources
		want string
	}{
		{manifest.Resources{Memory: "2G"}, "plugin wants memory 2G; this host allows at most 1G (plugins.max_memory)"},
		{manifest.Resources{CPU: "400%"}, "plugin wants cpu 400%; this host allows at most 200% (plugins.max_cpu)"},
		{manifest.Resources{Tasks: 1024}, "plugin wants tasks 1024; this host allows at most 512 (plugins.max_tasks)"},
	}
	for _, r := range rows {
		e := newEnv(t)
		e.addScopedPackage("demo", "1.0.0", func(m *manifest.Manifest) {
			m.Permissions = []manifest.Permission{manifest.PermResourcesRaise}
			rr := r.res
			m.Resources = &rr
		})
		_, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"})
		if err == nil || !strings.Contains(err.Error(), r.want) {
			t.Fatalf("%+v: err = %v", r.res, err)
		}
		if _, err := e.store.Load("demo"); err == nil {
			t.Fatal("refused install was stored")
		}
	}
}

func TestInstallUsesConfiguredCeiling(t *testing.T) {
	e := newEnv(t)
	e.m.d.HostPolicy = func() HostPolicy {
		return HostPolicy{Ceiling: Limits{MemoryMax: "4G", CPUQuota: "200%", TasksMax: 512}}
	}
	e.addScopedPackage("demo", "1.0.0", func(m *manifest.Manifest) {
		m.Permissions = []manifest.Permission{manifest.PermResourcesRaise}
		m.Resources = &manifest.Resources{Memory: "2G"}
	})
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
}

func TestStartRefusedWhenCeilingLowered(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", func(m *manifest.Manifest) {
		m.Permissions = []manifest.Permission{manifest.PermResourcesRaise}
		m.Resources = &manifest.Resources{Memory: "1G"}
	})
	startsBefore := len(e.sup.starts)
	e.m.d.HostPolicy = func() HostPolicy {
		return HostPolicy{Ceiling: Limits{MemoryMax: "512M", CPUQuota: "200%", TasksMax: 512}}
	}
	e.m.StartEnabled()
	rec, _ := e.store.Load("demo")
	if rec.State != plugin.StateFailed || !strings.Contains(rec.Reason, "plugins.max_memory") {
		t.Fatalf("rec = %s %q", rec.State, rec.Reason)
	}
	if len(e.sup.starts) != startsBefore {
		t.Fatal("a process was started")
	}
	err := CheckHostPolicy(rec.GrantedScope, e.m.hostPolicy())
	if !errors.Is(err, ErrHostPolicy) {
		t.Fatalf("err = %v", err)
	}
}

func TestEnableBindsConsentToScopeShown(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", logsManifest("/var/log/nginx/*.log"))
	e.addScopedPackage("demo", "1.0.1", logsManifest("/var/log/*.log"))
	if _, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("demo")
	accepted := []manifest.Permission{manifest.PermMetricsRead, manifest.PermLogsFiles}
	req := plugin.EnableRequest{ID: "demo", Pending: true, Accepted: accepted}
	if err := e.m.Enable(req); !errors.Is(err, protocol.ErrConsentRequired) || !strings.Contains(err.Error(), "review") {
		t.Fatalf("by name only: %v", err)
	}
	req.ConsentDigest = plugin.ConsentDigest(rec.Manifest, rec.Manifest.Permissions, rec.PackageSHA256)
	if err := e.m.Enable(req); !errors.Is(err, protocol.ErrConsentRequired) {
		t.Fatalf("digest of the running manifest: %v", err)
	}
	// the same version cannot be staged again with other content after the digest was shown
	shown := plugin.ConsentDigest(rec.Pending.Manifest, rec.Pending.Manifest.Permissions, rec.Pending.PackageSHA256)
	e.addScopedPackage("demo", "1.0.1", logsManifest("/var/log/*.log", "/var/log/mysql/*.log"))
	if res, err := e.m.Update(plugin.UpdateRequest{ID: "demo"}); err != nil || len(res) != 1 || !strings.Contains(res[0].Error, "different content") {
		t.Fatalf("re-stage: %+v %v", res, err)
	}
	rec, _ = e.store.Load("demo")
	if rec.Version != "1.0.0" || rec.Pending == nil || plugin.ConsentDigest(rec.Pending.Manifest, rec.Pending.Manifest.Permissions, rec.Pending.PackageSHA256) != shown {
		t.Fatalf("the reviewed pending update was replaced: %+v", rec.Pending)
	}
	req.ConsentDigest = shown
	if err := e.m.Enable(req); err != nil {
		t.Fatalf("matching digest: %v", err)
	}
}

func TestEnableWithoutScopeNeedsNoDigest(t *testing.T) {
	rec := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	if _, err := CheckEnable(rec, plugin.EnableRequest{Accepted: rec.Manifest.Permissions}, testPolicy, 1); err != nil {
		t.Fatal(err)
	}
}

func TestStartEnabledRetriesAfterCeilingRaised(t *testing.T) {
	e := newEnv(t)
	e.installScoped("demo", func(m *manifest.Manifest) {
		m.Permissions = []manifest.Permission{manifest.PermResourcesRaise}
		m.Resources = &manifest.Resources{Memory: "1G"}
	})
	e.m.d.HostPolicy = func() HostPolicy {
		return HostPolicy{Ceiling: Limits{MemoryMax: "512M", CPUQuota: "200%", TasksMax: 512}}
	}
	e.m.StartEnabled()
	if rec, _ := e.store.Load("demo"); rec.State != plugin.StateFailed || !strings.HasPrefix(rec.Reason, PolicyReasonPrefix) {
		t.Fatalf("rec = %s %q", rec.State, rec.Reason)
	}
	e.m.d.HostPolicy = nil
	before := len(e.sup.starts)
	e.m.StartEnabled()
	rec, _ := e.store.Load("demo")
	if rec.State != plugin.StateEnabled || len(e.sup.starts) != before+1 {
		t.Fatalf("not retried: %s %q starts %d", rec.State, rec.Reason, len(e.sup.starts)-before)
	}
}

func TestInstallRefusedOutsideLogRoots(t *testing.T) {
	e := newEnv(t)
	e.addScopedPackage("demo", "1.0.0", logsManifest("/srv/app/logs/*.log"))
	_, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"})
	if !errors.Is(err, ErrHostPolicy) || !strings.Contains(err.Error(), "plugins.log_roots") {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.store.Load("demo"); err == nil {
		t.Fatal("refused install was stored")
	}
	e.m.d.HostPolicy = func() HostPolicy { return HostPolicy{LogRoots: []string{"/srv/app/logs"}} }
	if _, err := e.m.Install(plugin.InstallRequest{Ref: "demo", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
}

func TestStartRefusedWhenLogRootRemoved(t *testing.T) {
	e := newEnv(t)
	e.m.d.HostPolicy = func() HostPolicy { return HostPolicy{LogRoots: []string{"/srv/app/logs"}} }
	e.installScoped("demo", logsManifest("/srv/app/logs/*.log"))
	e.m.d.HostPolicy = nil
	startsBefore := len(e.sup.starts)
	e.m.StartEnabled()
	rec, _ := e.store.Load("demo")
	if rec.State != plugin.StateFailed || !strings.HasPrefix(rec.Reason, PolicyReasonPrefix) || !strings.Contains(rec.Reason, "plugins.log_roots") {
		t.Fatalf("rec = %s %q", rec.State, rec.Reason)
	}
	if len(e.sup.starts) != startsBefore {
		t.Fatal("a process was started")
	}
	e.m.d.HostPolicy = func() HostPolicy { return HostPolicy{LogRoots: []string{"/srv/app/logs"}} }
	e.m.StartEnabled()
	if rec, _ := e.store.Load("demo"); rec.State != plugin.StateEnabled || len(e.sup.starts) != startsBefore+1 {
		t.Fatalf("not retried: %s %q", rec.State, rec.Reason)
	}
}
