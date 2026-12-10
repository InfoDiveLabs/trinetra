package protocol

import (
	"reflect"
	"sort"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestAllowedMethods(t *testing.T) {
	base := []string{MethodCapSeries, MethodCallCapability, MethodGetConfig, MethodHello, MethodLog, MethodProbe, MethodReportStatus, MethodWatchConfig, MethodJobStatus, MethodReportError}
	sort.Strings(base)
	if got := keys(AllowedMethods(nil)); !reflect.DeepEqual(got, base) {
		t.Fatalf("nil: %v", got)
	}
	got := AllowedMethods([]manifest.Permission{manifest.PermMetricsRead})
	if !got[MethodSnapshot] || !got[MethodSeries] || got[MethodContainers] || len(got) != len(base)+2 {
		t.Fatalf("metrics.read: %v", keys(got))
	}
	got = AllowedMethods([]manifest.Permission{manifest.PermDockerRead})
	if !got[MethodContainers] || got[MethodContainerLogs] {
		t.Fatalf("docker.read: %v", keys(got))
	}
	got = AllowedMethods([]manifest.Permission{manifest.PermDockerRead, manifest.PermLogsRead})
	if !got[MethodContainerLogs] {
		t.Fatal("docker.read+logs.read should allow ContainerLogs")
	}
}

func TestEveryHostMethodHasPermissionEntry(t *testing.T) {
	consts := []string{MethodHello, MethodGetConfig, MethodWatchConfig, MethodReportStatus, MethodLog, MethodPublishSeries,
		MethodRaiseAlert, MethodResolveAlert, MethodSnapshot, MethodSeries, MethodActiveAlerts, MethodContainers,
		MethodContainerLogs, MethodFleetNodes, MethodAlertHistory, MethodNotify, MethodCapSeries, MethodCallCapability, MethodPing, MethodLogFiles, MethodReadLogFile, MethodJobStatus, MethodProbe, MethodContainerAction, MethodDockerPrune, MethodComposeUpdate,
		MethodReportError, MethodErrors, MethodError}
	if len(consts) != 29 || len(MethodPermissions) != 29 {
		t.Fatalf("consts=%d map=%d", len(consts), len(MethodPermissions))
	}
	for _, c := range consts {
		if _, ok := MethodPermissions[c]; !ok {
			t.Fatalf("%s missing", c)
		}
	}
}

func TestHostRenderedSlots(t *testing.T) {
	for _, s := range manifest.V1Slots {
		want := s == manifest.SlotSettingsForm || s == manifest.SlotAlertRules
		if s.HostRendered() != want {
			t.Fatalf("%s HostRendered=%v", s, s.HostRendered())
		}
	}
}

func TestFieldErrorsMessageSorted(t *testing.T) {
	e := manifest.FieldErrors{"b": "bad", "a": "worse"}
	if e.Error() != "invalid config: a: worse; b: bad" {
		t.Fatal(e.Error())
	}
}
