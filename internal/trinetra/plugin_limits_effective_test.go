package trinetra

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func raisedRecord(t *testing.T) (plugin.Installed, string) {
	rec, bin := pluginTestRecord(t, "binary")
	rec.Granted = []manifest.Permission{manifest.PermResourcesRaise}
	rec.GrantedScope = manifest.Scope{Resources: &manifest.Resources{Memory: "512M", Tasks: 128}}
	return rec, bin
}

func TestDropInUsesEffectiveLimits(t *testing.T) {
	dir := t.TempDir()
	prevT, prevD := pluginTemplateUnitPath, pluginDropInPath
	t.Cleanup(func() { pluginTemplateUnitPath, pluginDropInPath = prevT, prevD })
	pluginTemplateUnitPath = filepath.Join(dir, "trinetra-plugin@.service")
	pluginDropInPath = func(id string) string { return filepath.Join(dir, id+".d", "50-trinetra.conf") }
	rec, bin := raisedRecord(t)
	if err := writePluginUnit(&recExec{}, rec, bin, "/run/h/host.sock", "/var/lib/t/token"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(pluginDropInPath("demo"))
	for _, want := range []string{"MemoryMax=512M\n", "TasksMax=128\n", "CPUQuota=50%\n"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("drop-in lacks %q:\n%s", want, b)
		}
	}
}

func TestSandboxSpecUsesEffectiveLimits(t *testing.T) {
	d := isolationDeps(t, true)
	prevRoot, prevIDs := pluginIsRoot, pluginUserIDs
	t.Cleanup(func() { pluginIsRoot, pluginUserIDs = prevRoot, prevIDs })
	pluginIsRoot = func() bool { return true }
	pluginUserIDs = func() (int, int, error) { return 990, 991, nil }
	rec, bin := raisedRecord(t)
	spec, err := unisolatedSpec(rec, bin, filepath.Join(d.hostDir, "host.sock"), filepath.Join(d.stateDir, "token"))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Limits != (pluginrt.Limits{MemoryMax: "512M", CPUQuota: "50%", TasksMax: 128}) {
		t.Fatalf("limits = %+v", spec.Limits)
	}
}

func TestStartProcRefusedAboveCeiling(t *testing.T) {
	d := isolationDeps(t, true)
	cfg := &config.Config{}
	cfg.Plugins.MaxMemory = "256M"
	d.getCfg = func() *config.Config { return cfg }
	prev := currentPluginDeps
	t.Cleanup(func() { currentPluginDeps = prev })
	currentPluginDeps = d
	rec, bin := raisedRecord(t)
	_, err := defaultPluginStartProc(rec, bin, "tok")
	if !errors.Is(err, pluginrt.ErrHostPolicy) || !strings.Contains(err.Error(), "plugins.max_memory") {
		t.Fatalf("err = %v", err)
	}
}

func TestHostPolicyFromConfig(t *testing.T) {
	d := &pluginDeps{}
	if got := pluginHostPolicy(d); got.Ceiling != pluginrt.DefaultHostPolicy.Ceiling {
		t.Fatalf("nil config: %+v", got)
	}
	cfg := &config.Config{}
	_ = cfg.Set("plugins.max_memory", "2G")
	_ = cfg.Set("plugins.log_roots", "/srv/app/logs")
	d.getCfg = func() *config.Config { return cfg }
	got := pluginHostPolicy(d)
	if got.Ceiling != (pluginrt.Limits{MemoryMax: "2G", CPUQuota: "200%", TasksMax: 512}) || len(got.LogRoots) != 1 || got.LogRoots[0] != "/srv/app/logs" {
		t.Fatalf("%+v", got)
	}
}

func TestHostPolicyProtectsDaemonDirs(t *testing.T) {
	d := &pluginDeps{stateDir: "/s/state", libDir: "/s/lib", hostDir: "/s/host"}
	for _, got := range []pluginrt.HostPolicy{pluginHostPolicy(d), pluginHostPolicy(&pluginDeps{stateDir: "/s/state", libDir: "/s/lib", hostDir: "/s/host", getCfg: func() *config.Config { return &config.Config{} }})} {
		if len(got.ProtectedDirs) != 3 || got.ProtectedDirs[0] != "/s/state" || got.ProtectedDirs[1] != "/s/lib" || got.ProtectedDirs[2] != "/s/host" {
			t.Fatalf("%+v", got.ProtectedDirs)
		}
	}
}
