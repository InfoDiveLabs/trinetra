package web

import (
	"fmt"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
)

func navShape(items []NavItem) map[string][]string {
	out := map[string][]string{}
	var order []string
	cur := ""
	for _, it := range items {
		if it.Heading != "" {
			cur = it.Heading
			order = append(order, cur)
			continue
		}
		out[cur] = append(out[cur], it.Label)
	}
	out["#order"] = order
	return out
}

// TestNavFleetAdminToolsLiveUnderSettings pins the operator-first order: Monitor, Fleet, Status page, Settings.
func TestNavFleetAdminToolsLiveUnderSettings(t *testing.T) {
	s := navShape(navForRole("admin", NavCounts{}, nodeScope{Self: true}, config.RoleMaster))
	if got := fmt.Sprint(s["#order"]); got != "[Monitor Fleet Status page Settings]" {
		t.Errorf("headings = %s", got)
	}
	if got := fmt.Sprint(s["Fleet"]); got != "[Fleet Incidents Fleet updates Silences]" {
		t.Errorf("Fleet = %s", got)
	}
	want := "[Server settings Notifications Users Integrations Updates Errors Alerting Fleet admin Managed config Audit]"
	if got := fmt.Sprint(s["Settings"]); got != want {
		t.Errorf("Settings = %s, want %s", got, want)
	}
}

func TestNavViewerOnMasterSeesNoAdminTools(t *testing.T) {
	s := navShape(navForRole("viewer", NavCounts{}, nodeScope{Self: true}, config.RoleMaster))
	if got := fmt.Sprint(s["#order"]); got != "[Monitor Fleet]" {
		t.Errorf("headings = %s", got)
	}
}
