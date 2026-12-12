package protocol

import (
	"fmt"
	"slices"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const (
	HostAPIMajor = 1
	HostAPIMinor = 5
)

// HostAPICompatible returns nil when rng is served by this core.
func HostAPICompatible(rng string) error {
	major, minor, err := manifest.ParseHostAPI(rng)
	if err != nil {
		return err
	}
	switch {
	case major == HostAPIMajor && minor <= HostAPIMinor:
		return nil
	case HostAPIMajor > 1 && major == HostAPIMajor-1:
		return nil
	}
	return fmt.Errorf("%w: plugin wants %s, this core serves %s", ErrIncompatible, rng, HostAPIString())
}

// HostAPIString is "MAJOR.MINOR".
func HostAPIString() string { return fmt.Sprintf("%d.%d", HostAPIMajor, HostAPIMinor) }

// MethodMinHostAPI lists the host_api minimum of methods added after 1.0; a missing method means 1.0.
var MethodMinHostAPI = map[string]string{MethodAlertHistory: "1.1", MethodNotify: "1.1", MethodCapSeries: "1.2", MethodCallCapability: "1.2", MethodPing: "1.2", MethodLogFiles: "1.2", MethodReadLogFile: "1.2", MethodJobStatus: "1.3", MethodProbe: "1.3", MethodContainerAction: "1.3", MethodDockerPrune: "1.3", MethodComposeUpdate: "1.3", MethodReportError: "1.4", MethodErrors: "1.4", MethodError: "1.4"}

// PermissionMinHostAPI lists the host_api minimum of permissions added after 1.0; a missing permission means 1.0.
var PermissionMinHostAPI = map[manifest.Permission]string{manifest.PermLogsFiles: "1.2", manifest.PermNetICMP: "1.2", manifest.PermResourcesRaise: "1.2", manifest.PermDockerControl: "1.3", manifest.PermDockerPrune: "1.3", manifest.PermDockerUpdate: "1.3", manifest.PermErrorsRead: "1.4", manifest.PermSystemdRead: "1.5", manifest.PermProcRead: "1.5"}

// MethodAllowedFor returns ErrPermissionDenied when a plugin declaring host_api declared may not call method.
func MethodAllowedFor(method, declared string) error {
	min, ok := MethodMinHostAPI[method]
	if !ok {
		return nil
	}
	wantMaj, wantMin, err := manifest.ParseHostAPI(min)
	if err != nil {
		return err
	}
	maj, mn, err := manifest.HostAPIFloor(declared)
	if err != nil || maj < wantMaj || (maj == wantMaj && mn < wantMin) {
		return fmt.Errorf("%w: %s needs host_api ^%s; plugin declares %s", ErrPermissionDenied, method, min, declared)
	}
	return nil
}

// ManifestMinAPIErrors reports declarations that need a newer host_api than the manifest declares.
func ManifestMinAPIErrors(m manifest.Manifest) []error {
	var errs []error
	if len(m.Contributes.Channels) > 0 {
		if maj, mn, err := manifest.HostAPIFloor(m.HostAPI); err != nil || maj < 1 || (maj == 1 && mn < 1) {
			errs = append(errs, fmt.Errorf("manifest: contributes.channels needs host_api ^1.1; plugin declares %s", m.HostAPI))
		}
	}
	if maj, mn, err := manifest.HostAPIFloor(m.HostAPI); err != nil || maj < 1 || (maj == 1 && mn < 3) {
		if len(m.PermScopes) > 0 {
			errs = append(errs, fmt.Errorf("manifest: scope needs host_api ^1.3; plugin declares %s", m.HostAPI))
		}
		for _, a := range m.Contributes.Actions {
			if a.Verb != "" {
				errs = append(errs, fmt.Errorf("manifest: action %q verb needs host_api ^1.3; plugin declares %s", a.ID, m.HostAPI))
			}
		}
	}
	if err := manifest.CapsMinAPIError(m); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, slotsMinAPIErrors(m)...)
	return append(errs, PermsMinAPIErrors(m)...)
}

var slots15 = []manifest.Slot{manifest.SlotNodeAction, manifest.SlotAlertAction, manifest.SlotErrorAction,
	manifest.SlotContainerColumn, manifest.SlotServiceColumn, manifest.SlotProcessColumn, manifest.SlotNodeColumn,
	manifest.SlotAlertColumn, manifest.SlotErrorColumn, manifest.SlotAlertSection, manifest.SlotDashboardStat}

func slotsMinAPIErrors(m manifest.Manifest) []error {
	if maj, mn, err := manifest.HostAPIFloor(m.HostAPI); err == nil && (maj > 1 || (maj == 1 && mn >= 5)) {
		return nil
	}
	var errs []error
	for _, s := range m.Contributes.Slots {
		k := string(s.Slot) + "/" + s.ID
		if slices.Contains(slots15, s.Slot) {
			errs = append(errs, fmt.Errorf("manifest: slot %s needs host_api ^1.5; plugin declares %s", k, m.HostAPI))
		}
		for _, f := range []struct {
			name string
			set  bool
		}{{"order", s.Order != 0}, {"section", s.Section != ""}, {"icon", s.Icon != ""}, {"action", s.Action != ""}, {"states", len(s.States) > 0}, {"align", s.Align != ""}} {
			if f.set {
				errs = append(errs, fmt.Errorf("manifest: slot %s %s needs host_api ^1.5; plugin declares %s", k, f.name, m.HostAPI))
			}
		}
	}
	return errs
}

// PermsMinAPIErrors reports declared permissions that need a newer host_api than the manifest declares.
func PermsMinAPIErrors(m manifest.Manifest) []error {
	var errs []error
	for _, p := range m.Permissions {
		min, ok := PermissionMinHostAPI[p]
		if !ok {
			continue
		}
		wantMaj, wantMin, _ := manifest.ParseHostAPI(min)
		if maj, mn, err := manifest.HostAPIFloor(m.HostAPI); err != nil || maj < wantMaj || (maj == wantMaj && mn < wantMin) {
			errs = append(errs, fmt.Errorf("%s needs host_api ^%s; plugin declares %s", p, min, m.HostAPI))
		}
	}
	return errs
}
