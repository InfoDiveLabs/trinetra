package web

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

const monitoringGolden = "testdata/monitoring_noplugin.golden"

// monitoringCore is the part of the page the plugin hooks may touch: from the tab strip to the end of the last pane.
func monitoringCore(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `<div data-tabs>`)
	j := strings.Index(body, `<nav class="botnav"`)
	if i < 0 || j < i {
		t.Fatalf("monitoring markers not found in body")
	}
	return body[i:j]
}

func TestNoPluginBaselineUnchanged(t *testing.T) {
	d := monitoringTestDeps(t)
	e := &pluginEnv{t: t, d: d, h: newHandler(d), users: newUserStore(d.StateDir), sessions: newSessionStore(d.StateDir)}
	rr := e.get(RoleAdmin, "/monitoring")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
	got := monitoringCore(t, rr.Body.String())
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(monitoringGolden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(monitoringGolden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("monitoring page without plugins changed:\n%s", got)
	}
}
