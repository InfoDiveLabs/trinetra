package pluginhost

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestHostRefusesNotifyBelowMin(t *testing.T) {
	r := newNotifyRig(t)
	r.enable(t, "old", plugin.PermNotifySend, plugin.PermAlertsRead)
	p, _ := r.inv.Get("old")
	p.Manifest.HostAPI = "^1.0"
	r.inv.add(p)
	err := r.h.NotifyChannels("old", plugin.NotifyRequest{Title: "t", Body: "b", Severity: "info"})
	if !errors.Is(err, plugin.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs host_api ^1.1") {
		t.Fatalf("notify: %v", err)
	}
	if _, err := r.h.AlertHistory("old", plugin.AlertHistoryRequest{}); !errors.Is(err, plugin.ErrPermissionDenied) {
		t.Fatalf("history: %v", err)
	}
}
