package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestConfigPluginLimits(t *testing.T) {
	var c Config
	for key, want := range map[string]string{"plugins.max_memory": "1G", "plugins.max_cpu": "200%", "plugins.max_tasks": "512", "plugins.log_roots": "/var/log"} {
		if got, ok := c.Get(key); !ok || got != want {
			t.Errorf("%s = %q %v, want %q", key, got, ok, want)
		}
	}
	if !reflect.DeepEqual(c.PluginsLogRoots(), []string{"/var/log"}) {
		t.Fatalf("roots = %v", c.PluginsLogRoots())
	}
	for key, val := range map[string]string{"plugins.max_memory": "4G", "plugins.max_cpu": "400%", "plugins.max_tasks": "1024", "plugins.log_roots": "/var/log, /srv/app/logs"} {
		if err := c.Set(key, val); err != nil {
			t.Fatalf("%s=%s: %v", key, val, err)
		}
	}
	if !reflect.DeepEqual(c.PluginsLogRoots(), []string{"/var/log", "/srv/app/logs"}) || c.PluginsMaxMemory() != "4G" || c.PluginsMaxCPU() != "400%" || c.PluginsMaxTasks() != 1024 {
		t.Fatalf("%+v", c.Plugins)
	}
	if err := c.Set("plugins.max_memory", ""); err != nil || c.PluginsMaxMemory() != "1G" {
		t.Fatalf("reset: %v %q", err, c.PluginsMaxMemory())
	}
	if err := c.Set("plugins.log_roots", ""); err != nil || !reflect.DeepEqual(c.PluginsLogRoots(), []string{"/var/log"}) {
		t.Fatalf("reset roots: %v %v", err, c.PluginsLogRoots())
	}
}

func TestConfigPluginLimitsRefused(t *testing.T) {
	rows := []struct{ key, val, want string }{
		{"plugins.max_memory", "128M", "below the default plugin limit 256M"},
		{"plugins.max_memory", "1T", "plugins.max_memory"},
		{"plugins.max_memory", "G", "plugins.max_memory"},
		{"plugins.max_cpu", "25%", "below the default plugin limit 50%"},
		{"plugins.max_cpu", "2", "plugins.max_cpu"},
		{"plugins.max_tasks", "32", "below the default plugin limit 64"},
		{"plugins.max_tasks", "-1", "plugins.max_tasks"},
		{"plugins.log_roots", "/", "plugins.log_roots"},
		{"plugins.log_roots", "var/log", "plugins.log_roots"},
		{"plugins.log_roots", "/etc", "plugins.log_roots"},
		{"plugins.log_roots", "/usr/lib", "plugins.log_roots"},
		{"plugins.log_roots", "/srv", "plugins.log_roots"},
		{"plugins.log_roots", "/var/log,/", "plugins.log_roots"},
		{"plugins.log_roots", "/var/log/", "plugins.log_roots"},
		{"plugins.log_roots", "/var/*/log", "plugins.log_roots"},
		{"plugins.log_roots", "/var/log,,/srv/a", "plugins.log_roots"},
		{"plugins.log_roots", "/srv/my logs", "plugins.log_roots"},
		{"plugins.log_roots", "/srv/a\tb", "plugins.log_roots"},
		{"plugins.log_roots", "/srv/a\"b", "plugins.log_roots"},
		{"plugins.log_roots", "/srv/a'b", "plugins.log_roots"},
		{"plugins.log_roots", "/srv/a\x01b", "plugins.log_roots"},
		{"plugins.log_roots", "/srv/a\x7fb", "plugins.log_roots"},
		{"plugins.log_roots", "/var/lib/trinetra/x", "plugins.log_roots"},
		{"plugins.log_roots", "/var/lib/trinetra", "plugins.log_roots"},
		{"plugins.log_roots", "/var/lib/trinetra-plugins", "plugins.log_roots"},
		{"plugins.log_roots", "/var/lib/trinetra-plugins/x", "plugins.log_roots"},
		{"plugins.log_roots", "/var/lib", "plugins.log_roots"},
		{"plugins.log_roots", "/var/lib/private/x", "plugins.log_roots"},
		{"plugins.log_roots", "/run/trinetra", "plugins.log_roots"},
		{"plugins.log_roots", "/run/trinetra-plugin/x", "plugins.log_roots"},
		{"plugins.log_roots", "/run/trinetra/plugins", "plugins.log_roots"},
		{"plugins.log_roots", "/usr/local/lib/trinetra/plugins", "plugins.log_roots"},
		{"plugins.log_roots", "/usr/local/bin", "plugins.log_roots"},
	}
	for _, r := range rows {
		var c Config
		err := c.Set(r.key, r.val)
		if err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%s=%q: err = %v, want %q", r.key, r.val, err, r.want)
		}
		if got, _ := c.Get(r.key); got == r.val {
			t.Errorf("%s=%q was stored", r.key, r.val)
		}
	}
}

func TestConfigPluginLimitsRefuseNonCanonical(t *testing.T) {
	for key, vals := range map[string][]string{
		"plugins.max_memory": {"0999M", "+2G", " 2G", "2 G"},
		"plugins.max_cpu":    {"0400%", "+300%"},
		"plugins.max_tasks":  {"0512", "+600", "-5"},
	} {
		for _, v := range vals {
			var c Config
			if err := c.Set(key, v); err == nil {
				t.Errorf("%s=%q accepted", key, v)
			}
		}
	}
}

func TestConfigValidateRejectsBadPluginCeilings(t *testing.T) {
	for _, c := range []Config{
		func() Config { var c Config; c.Plugins.MaxTasks = -1; return c }(),
		func() Config { var c Config; c.Plugins.MaxMemory = "0999M"; return c }(),
		func() Config { var c Config; c.Plugins.MaxCPU = "x"; return c }(),
		func() Config { var c Config; c.Plugins.LogRoots = []string{"/"}; return c }(),
	} {
		if err := c.ValidatePlugins(); err == nil || !strings.Contains(err.Error(), "plugins.") {
			t.Errorf("%+v: err = %v", c.Plugins, err)
		}
	}
}
