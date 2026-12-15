package pluginhost

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestHostRefusesNotifyBelowMin(t *testing.T) {
	r := newNotifyRig(t)
	r.enable(t, "old", manifest.PermNotifySend, manifest.PermAlertsRead)
	p, _ := r.inv.Get("old")
	p.Manifest.HostAPI = "^1.0"
	r.inv.add(p)
	err := r.h.NotifyChannels("old", protocol.NotifyRequest{Title: "t", Body: "b", Severity: "info"})
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs host_api ^1.1") {
		t.Fatalf("notify: %v", err)
	}
	if _, err := r.h.AlertHistory("old", protocol.AlertHistoryRequest{}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("history: %v", err)
	}
}
