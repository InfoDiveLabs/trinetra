package pluginhost

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func startRig(t *testing.T) *ctlRig {
	t.Helper()
	ws := []protocol.Widget{{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "start"}}}
	r := protRig(t, ws)
	r.details = append(r.details, ContainerDetail{ID: cid("ua-stopped-db"), Name: "ua-stopped-db", Facts: ContainerFacts{ID: cid("ua-stopped-db")}})
	p, _ := r.inv.Get("ctl")
	p.Manifest.Contributes.Actions = append(p.Manifest.Contributes.Actions,
		manifest.ActionDecl{ID: "start", Label: "Start", MinRole: manifest.RoleAdmin, Permission: manifest.PermDockerControl, Mutating: true, Verb: "start"})
	r.inv.add(p)
	return r
}

func actionIDs(ws []protocol.Widget) []string {
	var out []string
	for _, w := range ws {
		if w.Action != nil {
			out = append(out, w.Action.Action)
		}
	}
	return out
}

func TestStartOfferedWhenNotProtected(t *testing.T) {
	r := startRig(t)
	if got := actionIDs(r.render(manifest.SlotContainerAction, "act", "ua-stopped-db")); len(got) != 0 {
		t.Fatalf("a never-started container under a containerised Trinetra: %v", got)
	}
	r.own = Own{}
	if got := actionIDs(r.render(manifest.SlotContainerAction, "act", "ua-stopped-db")); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("Trinetra not containerised: %v", got)
	}
}

func (r *ctlRig) refusal(action, container string) (plugin.ActionRefusalResult, error) {
	return r.s.UI.ActionRefusal(plugin.ActionRefusalRequest{PluginID: "ctl", Action: action, Container: container})
}

func TestActionRefusalReason(t *testing.T) {
	r := startRig(t)
	got, err := r.refusal("start", "ua-stopped-db")
	if err != nil || !got.NeverStarted || !strings.Contains(got.Reason, "cannot rule out that it shares Trinetra's network") {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := r.refusal("start", "web-1"); err != nil || got != (plugin.ActionRefusalResult{}) {
		t.Fatalf("unrelated container: %+v %v", got, err)
	}
	got, err = r.refusal("start", "db")
	if err != nil || got.NeverStarted || !strings.Contains(got.Reason, "plugins.control_deny") {
		t.Fatalf("denied container: %+v %v", got, err)
	}
	if got, _ := r.refusal("start", "web-2"); got.NeverStarted || got.Reason == "" {
		t.Fatalf("own container: %+v", got)
	}
	if got, err := r.refusal("refresh", "web-2"); err != nil || got.Reason != "" {
		t.Fatalf("unticketed action: %+v %v", got, err)
	}
	if _, err := r.refusal("nope", "web-1"); err == nil {
		t.Fatal("unknown action must error")
	}
	if _, err := r.refusal("start", "created-just-now"); !errors.Is(err, protocol.ErrNotFound) {
		t.Fatalf("a container missing from the cache must fall through to Begin: %v", err)
	}
	r.own = Own{}
	if got, _ := r.refusal("start", "ua-stopped-db"); got.Reason != "" {
		t.Fatalf("not containerised: %+v", got)
	}
}
