package config

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestPluginControlDefaults(t *testing.T) {
	c := Default()
	if len(c.PluginsControlDeny()) != 0 || c.PluginsAcceptPushedControl() || c.PluginsUnverifiedMaxRisk() != "high" {
		t.Fatalf("defaults wrong: %v %v %q", c.PluginsControlDeny(), c.PluginsAcceptPushedControl(), c.PluginsUnverifiedMaxRisk())
	}
	for k, want := range map[string]string{"plugins.control_deny": "", "plugins.accept_pushed_control": "false", "plugins.unverified_max_risk": "high"} {
		if got, ok := c.Get(k); !ok || got != want {
			t.Fatalf("Get(%s) = %q,%v want %q", k, got, ok, want)
		}
	}
}

func TestPluginControlDenySet(t *testing.T) {
	c := Default()
	if err := c.Set("plugins.control_deny", "db,web-*"); err != nil {
		t.Fatal(err)
	}
	if got := c.PluginsControlDeny(); !reflect.DeepEqual(got, []string{"db", "web-*"}) {
		t.Fatalf("got %v", got)
	}
	if v, _ := c.Get("plugins.control_deny"); v != "db,web-*" {
		t.Fatalf("Get = %q", v)
	}
	for _, good := range []string{"nginx.service", "user@1000.service", "getty@*", "Web_1"} {
		if err := c.Set("plugins.control_deny", good); err != nil {
			t.Fatalf("%q refused: %v", good, err)
		}
	}
	if err := c.Set("plugins.control_deny", "db,web-*"); err != nil {
		t.Fatal(err)
	}
	var many []string
	for i := 0; i < 65; i++ {
		many = append(many, "p"+strconv.Itoa(i))
	}
	for _, bad := range []string{"a b", "*", "-x", "a,,b", "a*b", strings.Join(many, ","), "x" + strings.Repeat("a", 200)} {
		err := c.Set("plugins.control_deny", bad)
		if err == nil || !strings.Contains(err.Error(), "plugins.control_deny") {
			t.Fatalf("%.20q: err = %v", bad, err)
		}
	}
	if got := c.PluginsControlDeny(); !reflect.DeepEqual(got, []string{"db", "web-*"}) {
		t.Fatalf("refused value changed state: %v", got)
	}
	if err := c.Set("plugins.control_deny", ""); err != nil || len(c.PluginsControlDeny()) != 0 {
		t.Fatalf("clear: %v %v", err, c.PluginsControlDeny())
	}
}

func TestAcceptPushedControlSet(t *testing.T) {
	c := Default()
	if err := c.Set("plugins.accept_pushed_control", "true"); err != nil || !c.PluginsAcceptPushedControl() {
		t.Fatalf("accept_pushed_control=true: err=%v value=%v", err, c.PluginsAcceptPushedControl())
	}
	if err := c.Set("plugins.accept_pushed_control", "maybe"); err == nil {
		t.Fatal("bad bool accepted")
	}
}

func TestUnverifiedMaxRiskSet(t *testing.T) {
	c := Default()
	for _, v := range []string{"low", "medium", "high", "critical"} {
		if err := c.Set("plugins.unverified_max_risk", v); err != nil || c.PluginsUnverifiedMaxRisk() != v {
			t.Fatalf("%s: %v", v, err)
		}
	}
	if err := c.Set("plugins.unverified_max_risk", "root"); err == nil || !strings.Contains(err.Error(), "plugins.unverified_max_risk") {
		t.Fatalf("err = %v", err)
	}
	if c.PluginsUnverifiedMaxRisk() != "critical" {
		t.Fatal("refused value changed state")
	}
}

func TestValidatePluginsFailsClosed(t *testing.T) {
	c := Default()
	c.Plugins.UnverifiedMaxRisk = "root"
	if c.ValidatePlugins() == nil {
		t.Fatal("bad risk passed validation")
	}
	c = Default()
	c.Plugins.ControlDeny = []string{"a b"}
	if c.ValidatePlugins() == nil {
		t.Fatal("bad deny passed validation")
	}
	c = Default()
	c.Plugins.UnverifiedMaxRisk = "root"
	if got := c.PluginsUnverifiedMaxRisk(); got != "low" {
		t.Fatalf("invalid stored risk resolves to %q, want low", got)
	}
}

func TestSamePlugins(t *testing.T) {
	a, b := Default(), Default()
	if !SamePlugins(a, b) {
		t.Fatal("defaults differ")
	}
	b.Plugins.ControlDeny = []string{"x"}
	if SamePlugins(a, b) {
		t.Fatal("difference missed")
	}
	c, d := Default(), Default()
	c.Plugins.ControlDeny, c.Plugins.LogRoots = []string{}, []string{}
	if !SamePlugins(c, d) {
		t.Fatal("empty and nil sections differ")
	}
}
