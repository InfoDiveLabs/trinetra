package trinetra

import (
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

func TestApplyConfigRefusesPluginChanges(t *testing.T) {
	for _, key := range []string{"allow_unverified", "log_roots", "control_deny", "accept_pushed_control", "unverified_max_risk"} {
		cur := config.Default()
		next := config.Default()
		val := map[string]string{"allow_unverified": "false", "log_roots": "/var/log/x", "control_deny": "db", "accept_pushed_control": "true", "unverified_max_risk": "critical"}[key]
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

func TestApplyConfigAllowsOtherChanges(t *testing.T) {
	cur, next := config.Default(), config.Default()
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
