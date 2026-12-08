package pluginrt

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestEffectiveLimits(t *testing.T) {
	sc := plugin.Scope{Resources: &plugin.Resources{Memory: "1G"}}
	if got := EffectiveLimits(nil, plugin.Scope{}); got != DefaultLimits {
		t.Fatalf("no permission: %+v", got)
	}
	if got := EffectiveLimits([]plugin.Permission{plugin.PermResourcesRaise}, sc); got != (Limits{MemoryMax: "1G", CPUQuota: "50%", TasksMax: 64}) {
		t.Fatalf("raise: %+v", got)
	}
	if got := EffectiveLimits([]plugin.Permission{plugin.PermMetricsRead}, sc); got != DefaultLimits {
		t.Fatalf("scope without permission: %+v", got)
	}
	all := plugin.Scope{Resources: &plugin.Resources{Memory: "512M", CPU: "200%", Tasks: 128}}
	if got := EffectiveLimits([]plugin.Permission{plugin.PermResourcesRaise}, all); got != (Limits{MemoryMax: "512M", CPUQuota: "200%", TasksMax: 128}) {
		t.Fatalf("all: %+v", got)
	}
}

func TestDefaultLimitsComeFromDefaultResources(t *testing.T) {
	d := plugin.DefaultResources
	if DefaultLimits != (Limits{MemoryMax: d.Memory, CPUQuota: d.CPU, TasksMax: d.Tasks}) {
		t.Fatalf("%+v", DefaultLimits)
	}
}

func TestCheckHostPolicyCeilingsAreInclusive(t *testing.T) {
	p := DefaultHostPolicy
	at := plugin.Scope{Resources: &plugin.Resources{Memory: "1G", CPU: "200%", Tasks: 512}}
	if err := CheckHostPolicy(at, p); err != nil {
		t.Fatal(err)
	}
	for _, r := range []plugin.Resources{{Memory: "1025M"}, {CPU: "201%"}, {Tasks: 513}, {Memory: "lots"}} {
		r := r
		if err := CheckHostPolicy(plugin.Scope{Resources: &r}, p); !errors.Is(err, ErrHostPolicy) {
			t.Fatalf("%+v: err = %v", r, err)
		}
	}
	if err := CheckHostPolicy(plugin.Scope{}, HostPolicy{}); err != nil {
		t.Fatalf("empty policy: %v", err)
	}
	if err := CheckHostPolicy(plugin.Scope{Resources: &plugin.Resources{Memory: "2G"}}, HostPolicy{}); err == nil {
		t.Fatal("empty policy must fall back to the default ceilings")
	}
}

func TestConfigDefaultsMatchPluginDefaults(t *testing.T) {
	var c config.Config
	if c.PluginsMaxMemory() != plugin.DefaultCeiling.Memory || c.PluginsMaxCPU() != plugin.DefaultCeiling.CPU || c.PluginsMaxTasks() != plugin.DefaultCeiling.Tasks ||
		c.PluginsLogRoots()[0] != plugin.DefaultLogRoot {
		t.Fatalf("config defaults drifted from plugin defaults: %+v", c.Plugins)
	}
}

func TestCheckHostPolicyLogRoots(t *testing.T) {
	logs := func(p ...string) plugin.Scope { return plugin.Scope{LogFiles: p} }
	if err := CheckHostPolicy(logs("/var/log/nginx/*.log"), HostPolicy{}); err != nil {
		t.Fatalf("default root: %v", err)
	}
	err := CheckHostPolicy(logs("/srv/app/logs/*.log"), HostPolicy{})
	if !errors.Is(err, ErrHostPolicy) || !strings.Contains(err.Error(), "plugins.log_roots") {
		t.Fatalf("outside: %v", err)
	}
	if err := CheckHostPolicy(logs("/srv/app/logs/*.log"), HostPolicy{LogRoots: []string{"/srv/app/logs"}}); err != nil {
		t.Fatalf("added root: %v", err)
	}
	if err := CheckHostPolicy(logs("/var/log/nginx/*.log"), HostPolicy{LogRoots: []string{"/srv/app/logs"}}); !errors.Is(err, ErrHostPolicy) {
		t.Fatalf("root removed: %v", err)
	}
	err = CheckHostPolicy(logs("/var/log/audit/*.log"), HostPolicy{})
	if !errors.Is(err, ErrHostPolicy) || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("denied dir: %v", err)
	}
	both := plugin.Scope{LogFiles: []string{"/srv/x/*.log"}, Resources: &plugin.Resources{Memory: "2G"}}
	if err := CheckHostPolicy(both, HostPolicy{}); !errors.Is(err, ErrHostPolicy) {
		t.Fatalf("both: %v", err)
	}
}

func TestCheckHostPolicyRefusesRootsOverlappingDaemonDirs(t *testing.T) {
	logs := plugin.Scope{LogFiles: []string{"/srv/app/logs/*.log"}}
	for _, root := range []string{"/srv/app/logs", "/srv/app", "/srv/app/logs/deep"} {
		p := HostPolicy{LogRoots: []string{root}, ProtectedDirs: []string{"/srv/app/logs", "", "/other/dir"}}
		if root == "/srv/app/logs/deep" {
			logs = plugin.Scope{LogFiles: []string{"/srv/app/logs/deep/*.log"}}
		}
		err := CheckHostPolicy(logs, p)
		if !errors.Is(err, ErrHostPolicy) || !strings.Contains(err.Error(), "plugins.log_roots") {
			t.Errorf("%s: %v", root, err)
		}
	}
	ok := HostPolicy{LogRoots: []string{"/srv/app/logs"}, ProtectedDirs: []string{"/srv/application", "/var/lib/trinetra"}}
	if err := CheckHostPolicy(plugin.Scope{LogFiles: []string{"/srv/app/logs/*.log"}}, ok); err != nil {
		t.Fatal(err)
	}
	if err := CheckHostPolicy(plugin.Scope{}, HostPolicy{LogRoots: []string{"/srv/app/logs"}, ProtectedDirs: []string{"/srv/app/logs"}}); err != nil {
		t.Fatalf("a plugin without log files is not affected: %v", err)
	}
}
