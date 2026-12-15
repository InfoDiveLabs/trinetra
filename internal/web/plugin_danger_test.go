package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func ctlWithStart() plugin.Status {
	st := ctlStatus()
	st.Manifest.Contributes.Actions = append(st.Manifest.Contributes.Actions,
		manifest.ActionDecl{ID: "start", Label: "Start", MinRole: manifest.RoleAdmin, Mutating: true, Permission: manifest.PermDockerControl, Verb: "start"})
	return st
}

func TestDisruptiveVerbsLookDestructive(t *testing.T) {
	e, m := confirmEnv(t, ctlWithStart())
	a := e.as(RoleAdmin)
	stop := a.hx(http.MethodGet, stopURL, nil).Body.String()
	mustContain(t, stop, `<button class="btn danger" type="submit">Stop ua-api-gateway</button>`)
	mustNotContain(t, stop, `btn primary`)
	start := a.hx(http.MethodGet, strings.Replace(stopURL, "action=stop", "action=start", 1), nil).Body.String()
	mustContain(t, start, `<button class="btn primary" type="submit">Start ua-api-gateway</button>`)

	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true}, nil
	}
	res := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, stop)).Body.String()
	mustContain(t, res, "Stopped <b>ua-api-gateway</b> on <b>audit-host</b>.")
	mustNotContain(t, res, "Trinetra ran")
}

func TestDrawerButtonsAreDangerRowButtonsStayNeutral(t *testing.T) {
	st := ctlWithStart()
	m := newFakeManager(st)
	m.hooksFn = func(r plugin.RowHooksRequest) (plugin.RowHooksResult, error) {
		return plugin.RowHooksResult{Actions: map[string][]plugin.RowAction{"ua-api-gateway": {
			hookAction("containers", "Container control", "stop", "Stop"), hookAction("containers", "Container control", "start", "Start")}}}, nil
	}
	e := newPluginEnv(t, m)
	b := e.get(RoleAdmin, "/plugins/slot?slot=container.action&container=ua-api-gateway&state=running").Body.String()
	if !strings.Contains(b, `class="btn danger pw-open"`) || strings.Count(b, `class="btn ghost pw-open"`) != 1 {
		t.Errorf("drawer buttons:\n%s", b)
	}
}
