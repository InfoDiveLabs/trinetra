package web

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestConfirmDialogNamesVerbTargetAndNodeButNotThePermission(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermDockerControl, "restart")
	body := e.as(RoleAdmin).get(actURL)
	mustContain(t, body, "<b>restart</b> on <b>web-1</b> (node <b>attic-pi</b>)")
	mustNotContain(t, body, "docker.control", "<code>")
}

func TestStopResultKeepsTheVerbAndSaysWhenTheListCatchesUp(t *testing.T) {
	e, _ := actionSlotEnv(t, manifest.PermDockerControl, "stop")
	a := e.as(RoleAdmin)
	n := nonceFrom(t, a.get(actURL))
	rr := a.post("/plugins/action", map[string][]string{"plugin": {"demo"}, "action": {"act"}, "confirmed": {"1"}, "container": {"web-1"}, "nonce": {n}})
	body := rr.Body.String()
	mustContain(t, body, "Stopped <b>web-1</b> on <b>attic-pi</b>.", "The container list updates within a minute.")
	if strings.Contains(body, "Trinetra ran") {
		t.Error("the result narrates instead of naming the action")
	}
}
