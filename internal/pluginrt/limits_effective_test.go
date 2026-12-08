package pluginrt

import (
	"errors"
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
