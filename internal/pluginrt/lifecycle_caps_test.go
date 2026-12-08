package pluginrt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestEnableWithoutRequiresIgnoresUnreadableBindings(t *testing.T) {
	e := newEnv(t)
	e.installCap("plain", capSpec{signed: true})
	p := filepath.Join(e.store.root(), "bindings.json")
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(e.m.d)
	if err := m2.Enable(plugin.EnableRequest{ID: "plain", Actor: "root", Via: "cli", Accepted: testManifest("plain").Permissions, AcknowledgedRisk: true}); err != nil {
		t.Fatal(err)
	}
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if err := m2.Enable(plugin.EnableRequest{ID: "slo", Actor: "root", Via: "cli", Accepted: testManifest("slo").Permissions, AcknowledgedRisk: true}); err == nil {
		t.Fatal("plugin with requires enabled over unreadable bindings")
	}
}

func TestQuarantinedBindingsAreAudited(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.store.root(), "bindings.json")
	if err := os.WriteFile(p, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	NewManager(e.m.d)
	var found bool
	for _, a := range e.auditDetails("plugin.unbind") {
		found = found || strings.Contains(a, "bindings.json.corrupt-")
	}
	if !found {
		t.Fatal(e.auditActions())
	}
}
