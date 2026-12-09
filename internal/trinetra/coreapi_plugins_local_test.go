package trinetra

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/core"
)

func localGuardAPI(cur *config.Config, applied *int) *inprocAPI {
	return &inprocAPI{
		getCfg: func() *config.Config { return cur },
		reload: func(*config.Config) error { *applied++; return nil },
	}
}

func useCfgPath(t *testing.T, c *config.Config) {
	t.Helper()
	old := cfgPath
	cfgPath = t.TempDir() + "/config.json"
	t.Cleanup(func() { cfgPath = old })
	if err := c.Save(cfgPath); err != nil {
		t.Fatal(err)
	}
}

func TestApplyConfigRefusesPluginChanges(t *testing.T) {
	vals := map[string]string{"allow_unverified": "false", "registry_url": "https://x.example/", "allow_unisolated": "true", "max_memory": "2G", "max_cpu": "300%", "max_tasks": "600", "log_roots": "/var/log/x", "control_deny": "db", "accept_pushed_control": "true", "unverified_max_risk": "critical"}
	typ := reflect.TypeOf(config.Default().Plugins)
	for i := 0; i < typ.NumField(); i++ {
		key := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		val, ok := vals[key]
		if !ok {
			t.Fatalf("no test value for plugins.%s", key)
		}
		cur, next := config.Default(), config.Default()
		useCfgPath(t, cur)
		if err := next.Set("plugins."+key, val); err != nil {
			t.Fatal(err)
		}
		n := 0
		err := localGuardAPI(cur, &n).ApplyConfig(next)
		if err == nil || !strings.Contains(err.Error(), "can only be changed on the host") {
			t.Fatalf("%s: err = %v", key, err)
		}
		if n != 0 {
			t.Fatalf("%s: reload ran", key)
		}
	}
}

func TestApplyConfigKeepsHandEditedPlugins(t *testing.T) {
	cur := config.Default()
	useCfgPath(t, cur)
	edited := config.Default()
	if err := edited.Set("plugins.control_deny", "db"); err != nil {
		t.Fatal(err)
	}
	if err := edited.Save(cfgPath); err != nil {
		t.Fatal(err)
	}
	next := config.Default()
	if err := next.Set("thresholds.cpu_pct", "71"); err != nil {
		t.Fatal(err)
	}
	api := &inprocAPI{getCfg: func() *config.Config { return cur }, reload: saveDaemonCfg}
	if err := api.ApplyConfig(next); err != nil {
		t.Fatal(err)
	}
	var got *config.Config
	if _, err := reloadOnHUP(cfgPath, func(c *config.Config) error { got = c; return nil }); err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.PluginsControlDeny()) != 1 {
		t.Fatalf("hand-edited plugins section lost: %+v", got)
	}
	if v, _ := got.Get("thresholds.cpu_pct"); v != "71" {
		t.Fatalf("cpu_pct = %s", v)
	}
}

func TestApplyConfigWithEmptyListsInFile(t *testing.T) {
	cur := config.Default()
	useCfgPath(t, cur)
	if err := os.WriteFile(cfgPath, []byte(`{"plugins":{"control_deny":[],"log_roots":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	next := config.Default()
	if err := next.Set("thresholds.cpu_pct", "72"); err != nil {
		t.Fatal(err)
	}
	n := 0
	if err := localGuardAPI(cur, &n).ApplyConfig(next); err != nil || n != 1 {
		t.Fatalf("err=%v applied=%d", err, n)
	}
}

func TestApplyConfigAllowsOtherChanges(t *testing.T) {
	cur, next := config.Default(), config.Default()
	useCfgPath(t, cur)
	if err := next.Set("thresholds.cpu_pct", "71"); err != nil {
		t.Fatal(err)
	}
	n := 0
	if err := localGuardAPI(cur, &n).ApplyConfig(next); err != nil || n != 1 {
		t.Fatalf("err=%v applied=%d", err, n)
	}
}

func TestSIGHUPAppliesPluginChanges(t *testing.T) {
	path := t.TempDir() + "/config.json"
	c := config.Default()
	if err := c.Set("plugins.control_deny", "db"); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	var got *config.Config
	if _, err := reloadOnHUP(path, func(c *config.Config) error { got = c; return nil }); err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.PluginsControlDeny()) != 1 {
		t.Fatalf("not applied: %v", got)
	}
}

func TestManagedKeysExcludePlugins(t *testing.T) {
	for _, k := range core.ManagedKeys {
		if strings.HasPrefix(k, "plugins.") {
			t.Fatalf("managed key %s", k)
		}
	}
}
