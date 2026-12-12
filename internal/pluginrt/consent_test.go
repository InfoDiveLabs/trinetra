package pluginrt

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func recWith(trust plugin.Trust, perms ...manifest.Permission) plugin.Installed {
	return plugin.Installed{ID: "demo", Version: "1.0.0", Trust: trust,
		Manifest: testManifest("demo", func(m *manifest.Manifest) { m.Permissions = perms })}
}

func TestEnableRegistryNeedsAllPermissions(t *testing.T) {
	rec := recWith(plugin.TrustVerified, manifest.PermMetricsRead, manifest.PermNetOutbound)
	_, err := CheckEnable(rec, plugin.EnableRequest{Accepted: []manifest.Permission{manifest.PermMetricsRead}}, testPolicy, 1)
	if !errors.Is(err, protocol.ErrConsentRequired) || !strings.Contains(err.Error(), "net.outbound") {
		t.Fatalf("err = %v", err)
	}
	if _, err := CheckEnable(rec, plugin.EnableRequest{Accepted: []manifest.Permission{manifest.PermMetricsRead, manifest.PermNetOutbound}}, testPolicy, 1); err != nil {
		t.Fatal(err)
	}
}

func TestEnableUnverifiedNeedsRiskAck(t *testing.T) {
	rec := recWith(plugin.TrustUnverified, manifest.PermMetricsRead)
	req := plugin.EnableRequest{Accepted: []manifest.Permission{manifest.PermMetricsRead}}
	if _, err := CheckEnable(rec, req, testPolicy, 1); !errors.Is(err, protocol.ErrConsentRequired) {
		t.Fatalf("err = %v", err)
	}
	req.AcknowledgedRisk = true
	c, err := CheckEnable(rec, req, testPolicy, 1)
	if err != nil || !c.Unverified {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestEnableUnverifiedRefusedWhenDisallowed(t *testing.T) {
	rec := recWith(plugin.TrustUnverified, manifest.PermMetricsRead)
	req := plugin.EnableRequest{Accepted: rec.Manifest.Permissions, AcknowledgedRisk: true}
	if _, err := CheckEnable(rec, req, EnablePolicy{UnverifiedMaxRisk: manifest.TierHigh}, 1); !errors.Is(err, protocol.ErrUnverifiedDisallowed) {
		t.Fatalf("err = %v", err)
	}
}

func TestEnableRecordsConsentFields(t *testing.T) {
	rec := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	c, err := CheckEnable(rec, plugin.EnableRequest{Actor: "root", Via: "cli", Accepted: rec.Manifest.Permissions}, testPolicy, 42)
	if err != nil {
		t.Fatal(err)
	}
	want := plugin.ConsentRecord{Time: 42, Actor: "root", Via: "cli", Version: "1.0.0", Permissions: []manifest.Permission{manifest.PermMetricsRead}}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("%+v", c)
	}
}

func TestEnablePendingUsesStagedManifest(t *testing.T) {
	rec := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	next := testManifest("demo", func(m *manifest.Manifest) {
		m.Version = "2.0.0"
		m.Permissions = []manifest.Permission{manifest.PermMetricsRead, manifest.PermAlertsRaise}
	})
	rec.Pending = &plugin.PendingUpdate{Version: "2.0.0", Manifest: next, Trust: plugin.TrustVerified}
	req := plugin.EnableRequest{Pending: true, Accepted: []manifest.Permission{manifest.PermMetricsRead}}
	if _, err := CheckEnable(rec, req, testPolicy, 1); !errors.Is(err, protocol.ErrConsentRequired) {
		t.Fatalf("err = %v", err)
	}
	req.Accepted = next.Permissions
	c, err := CheckEnable(rec, req, testPolicy, 1)
	if err != nil || c.Version != "2.0.0" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestPlanUpdateNoNewPermissions(t *testing.T) {
	cur := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	cur.Granted = cur.Manifest.Permissions
	if got, _ := PlanUpdate(cur, cur.Manifest); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestPlanUpdateNewPermissions(t *testing.T) {
	cur := recWith(plugin.TrustVerified, manifest.PermMetricsRead)
	cur.Granted = cur.Manifest.Permissions
	next := testManifest("demo", func(m *manifest.Manifest) {
		m.Permissions = []manifest.Permission{manifest.PermMetricsRead, manifest.PermNetOutbound, manifest.PermAlertsRaise}
	})
	got, _ := PlanUpdate(cur, next)
	if !reflect.DeepEqual(got, []manifest.Permission{manifest.PermAlertsRaise, manifest.PermNetOutbound}) {
		t.Fatalf("got %v", got)
	}
}

func TestErrorsReadConsentLine(t *testing.T) {
	rec := recWith(plugin.TrustVerified, manifest.PermErrorsRead)
	ls := plugin.ConsentLines(rec.Manifest, rec.Manifest.Permissions)
	want := "can read Trinetra's error reports from all components and fleet nodes, which may include host names and file paths; secrets are redacted on a best-effort basis"
	if len(ls) != 1 || ls[0].Name != "errors.read" || ls[0].Tier != "medium" || ls[0].Desc != want {
		t.Fatalf("%+v", ls)
	}
	if _, err := CheckEnable(rec, plugin.EnableRequest{Accepted: rec.Manifest.Permissions}, testPolicy, 1); err != nil {
		t.Fatal(err)
	}
}
