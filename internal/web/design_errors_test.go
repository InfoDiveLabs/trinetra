package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

func repeatedPluginErrors(n int) *fakeErrorsAPI {
	now := time.Now().UTC()
	var gs []core.ErrorGroup
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%012x", i+1)
		gs = append(gs, core.ErrorGroup{ErrID: id, Component: fmt.Sprintf("plugin:p%d", i), Level: "WARN", Msg: fmt.Sprintf("plugin p%d: running without cgroup limits (rlimits only)", i), Hosts: []string{"alpha"}, Count: 1, First: now.Add(-time.Hour), Last: now.Add(-time.Duration(i) * time.Minute)})
	}
	gs = append(gs, core.ErrorGroup{ErrID: "ffffffffffff", Component: "plugin:gpu", Level: "WARN", Msg: "host rejected series gpu.0.mem_pct", Hosts: []string{"alpha"}, Count: 7, First: now.Add(-time.Hour), Last: now})
	return &fakeErrorsAPI{groups: gs}
}

func TestErrorsPageCollapsesTheSameMessageFromManyPlugins(t *testing.T) {
	h, users, sessions := errorsTestServer(t, repeatedPluginErrors(16))
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String()
	i := strings.Index(body, `<table id="err-groups"`)
	tbl := body[i : i+strings.Index(body[i:], "</table>")]
	if n := strings.Count(tbl, "<tr"); n != 3 {
		t.Errorf("rows = %d, want the header, one collapsed row and the series error", n)
	}
	if !strings.Contains(tbl, "16 plugins: running without cgroup limits (rlimits only)") {
		t.Errorf("no collapsed message:\n%s", tbl)
	}
	for _, id := range []string{"/errors/000000000001", "/errors/000000000010"} {
		if !strings.Contains(tbl, id) {
			t.Errorf("member %s is not reachable from the collapsed row", id)
		}
	}
	if !strings.Contains(tbl, "host rejected series gpu.0.mem_pct") {
		t.Error("the one actionable error vanished")
	}
}

func TestErrorsPageKeepsASingleMatchAlone(t *testing.T) {
	h, users, sessions := errorsTestServer(t, repeatedPluginErrors(1))
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String()
	if strings.Contains(body, "1 plugins") || !strings.Contains(body, "plugin p0: running without cgroup limits") {
		t.Error("a lone message should be shown as it is")
	}
}
