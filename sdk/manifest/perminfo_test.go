package manifest

import (
	"reflect"
	"strings"
	"testing"
)

func TestTierOrderAndNames(t *testing.T) {
	if !(TierLow < TierMedium && TierMedium < TierHigh && TierHigh < TierCritical) {
		t.Fatal("tier order")
	}
	for s, want := range map[string]Tier{"low": TierLow, "medium": TierMedium, "high": TierHigh, "critical": TierCritical} {
		got, err := ParseTier(s)
		if err != nil || got != want || got.String() != s {
			t.Fatalf("%s: %v %v", s, got, err)
		}
	}
	if _, err := ParseTier("root"); err == nil {
		t.Fatal("root parsed")
	}
}

func TestPermInfoTable(t *testing.T) {
	type row struct {
		p     Permission
		tier  Tier
		mode  Mode
		verbs []string
		flags []string
		names NameRule
		tgt   string
		sels  []string
		max   int
	}
	rows := []row{
		{PermDockerControl, TierHigh, ModeInteractiveOrUnattended, []string{"start", "stop", "restart", "pause", "unpause", "kill"}, nil, NamesNone, "containers", []string{"all", "label", "prefix"}, 64},
		{PermDockerPrune, TierHigh, ModeInteractiveOrUnattended, []string{"dangling", "build-cache", "unused"}, nil, NamesNone, "", nil, 0},
		{PermDockerUpdate, TierHigh, ModeInteractiveOrUnattended, []string{"update"}, nil, NamesNone, "projects", []string{"all", "prefix"}, 64},
		{PermSystemdRead, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermSystemdControl, TierHigh, ModeInteractiveOrUnattended, []string{"start", "stop", "restart", "reload", "enable", "disable"}, nil, NamesNone, "units", []string{"none"}, 64},
		{PermLogsJournal, TierMedium, ModeRead, nil, []string{"kernel"}, NamesUnits, "", nil, 0},
		{PermProcRead, TierMedium, ModeRead, nil, []string{"cmdline"}, NamesNone, "", nil, 0},
		{PermProcSignal, TierHigh, ModeInteractiveOrUnattended, []string{"TERM", "KILL", "HUP"}, nil, NamesNone, "processes", []string{"none"}, 32},
		{PermCronRead, TierMedium, ModeRead, nil, []string{"commands"}, NamesNone, "", nil, 0},
		{PermHostInfo, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermHostPower, TierCritical, ModeInteractive, []string{"reboot", "poweroff", "cancel"}, nil, NamesNone, "", nil, 0},
		{PermPackagesRead, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermPackagesUpgrade, TierCritical, ModeInteractive, []string{"refresh", "security", "all"}, nil, NamesNone, "", nil, 0},
		{PermCommandsRun, TierCritical, ModeInteractiveOrUnattended, []string{"run"}, nil, NamesCommands, "", nil, 0},
		{PermHWSmart, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermHWSensors, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermStorageRead, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermNetInfo, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermGuestsRead, TierLow, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermStorageMaintain, TierMedium, ModeInteractiveOrUnattended, []string{"smart-short", "smart-long", "zfs-scrub", "btrfs-scrub", "raid-check", "trim"}, nil, NamesNone, "", nil, 0},
		{PermFilesUsage, TierMedium, ModeRead, nil, nil, NamesNone, "folders", []string{"none"}, 8},
		{PermFirewallRead, TierMedium, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermAuthRead, TierMedium, ModeRead, nil, nil, NamesNone, "", nil, 0},
		{PermCertsRead, TierLow, ModeRead, nil, nil, NamesCertPatterns, "", nil, 0},
		{PermGuestsControl, TierHigh, ModeInteractiveOrUnattended, []string{"start", "shutdown", "reboot", "force-stop"}, nil, NamesNone, "guests", []string{"all", "prefix"}, 64},
		{PermAlertsManage, TierMedium, ModeUnattended, nil, nil, NamesNone, "", nil, 0},
		{PermStatusManage, TierMedium, ModeUnattended, nil, nil, NamesNone, "", nil, 0},
	}
	for _, r := range rows {
		i := InfoOf(r.p)
		if i.Tier != r.tier || i.Mode != r.mode || i.Names != r.names || i.Targets != r.tgt || i.MaxTargets != r.max ||
			!reflect.DeepEqual(i.Verbs, r.verbs) || !reflect.DeepEqual(i.Flags, r.flags) || !reflect.DeepEqual(i.Selectors, r.sels) {
			t.Errorf("%s: got %+v", r.p, i)
		}
	}
	low := []Permission{PermMetricsRead, PermMetricsPublish, PermAlertsRead, PermDockerRead, PermFleetRead, PermHWGPU, PermNetICMP}
	med := []Permission{PermAlertsRaise, PermLogsRead, PermNetOutbound, PermNetListen, PermAlertsDeliver, PermNotifySend, PermLogsFiles, PermResourcesRaise}
	for _, p := range low {
		if i := InfoOf(p); i.Tier != TierLow || i.Mode != ModeRead {
			t.Errorf("%s: %+v", p, i)
		}
	}
	for _, p := range med {
		if i := InfoOf(p); i.Tier != TierMedium || i.Mode != ModeRead {
			t.Errorf("%s: %+v", p, i)
		}
	}
	if InfoOf("nope").Tier != 0 {
		t.Fatal("unknown not zero")
	}
}

func TestEveryGrantablePermissionHasInfo(t *testing.T) {
	for _, p := range Permissions {
		if d := Describe(p); d == "" || d == "unknown permission" {
			t.Errorf("%s: no description", p)
		}
		if InfoOf(p).Tier == 0 {
			t.Errorf("%s: no tier", p)
		}
	}
}

func TestTicketedPermissionsAreNeverReadMode(t *testing.T) {
	for p, i := range permInfo {
		if i.Tier >= TierHigh && !i.Ticketed() {
			t.Errorf("%s: high tier but not ticketed", p)
		}
		if i.Ticketed() && i.Mode == ModeRead {
			t.Errorf("%s: ticketed read", p)
		}
	}
	for _, p := range []Permission{PermHostPower, PermPackagesUpgrade} {
		if InfoOf(p).Mode != ModeInteractive {
			t.Errorf("%s not interactive", p)
		}
	}
}

func TestRefusedPermissionMessage(t *testing.T) {
	for p, reason := range RefusedPermissions {
		m := validManifest()
		m.Permissions = []Permission{p}
		err := m.Validate()
		want := "permission \"" + string(p) + "\": " + reason
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", p, err)
		}
	}
	if len(RefusedPermissions) != 8 {
		t.Fatal("refused count")
	}
}

func TestNewNamesAreNotGrantableYet(t *testing.T) {
	for _, p := range []Permission{PermSystemdControl, PermProcSignal} {
		m := validManifest()
		m.Permissions = []Permission{p}
		err := m.Validate()
		if err == nil || !strings.Contains(err.Error(), `unknown permission "`+string(p)+`"`) {
			t.Fatalf("%s: got %v", p, err)
		}
	}
}

func TestReadGatesAreGrantable(t *testing.T) {
	rows := []struct {
		p    Permission
		tier Tier
		desc string
	}{
		{PermSystemdRead, TierLow, "can see this host's systemd services and whether they are running"},
		{PermProcRead, TierMedium, "can see the processes running on this host: their IDs, names, state and start times"},
	}
	for _, r := range rows {
		m := validManifest()
		m.Permissions = []Permission{r.p}
		if err := m.Validate(); err != nil {
			t.Fatalf("%s: %v", r.p, err)
		}
		i := InfoOf(r.p)
		if !r.p.Known() || i.Tier != r.tier || i.Mode != ModeRead || i.Ticketed() {
			t.Fatalf("%s: %+v", r.p, i)
		}
		if got := Describe(r.p); got != r.desc {
			t.Fatalf("%s: %q", r.p, got)
		}
	}
}

func TestMaxTier(t *testing.T) {
	if got := MaxTier([]Permission{PermMetricsRead, PermLogsRead}); got != TierMedium {
		t.Fatal(got)
	}
	if MaxTier(nil) != 0 {
		t.Fatal("empty")
	}
}

func TestDescribeHasNoPlaceholder(t *testing.T) {
	for _, p := range Permissions {
		if d := Describe(p); strings.Contains(d, "{") || d == "unknown permission" {
			t.Errorf("%s: %q", p, d)
		}
	}
	if got := Describe(PermDockerControl); got != "can start, stop, restart, pause, unpause and kill these Docker containers when an admin asks" {
		t.Fatalf("%q", got)
	}
}

func TestErrorsReadIsGrantableMediumRead(t *testing.T) {
	if !PermErrorsRead.Known() || string(PermErrorsRead) != "errors.read" {
		t.Fatal("errors.read not grantable")
	}
	i := InfoOf(PermErrorsRead)
	if i.Tier != TierMedium || i.Tier.String() != "medium" || i.Mode != ModeRead || i.Ticketed() {
		t.Fatalf("%+v", i)
	}
	if got := Describe(PermErrorsRead); got != "can read Trinetra's error reports from all components and fleet nodes, which may include host names and file paths; secrets are redacted on a best-effort basis" {
		t.Fatalf("%q", got)
	}
}

func TestReadGatesTakeNoScope(t *testing.T) {
	for _, c := range []struct {
		p  Permission
		sc PermScope
	}{
		{PermProcRead, PermScope{Flags: []string{"cmdline"}}},
		{PermProcRead, PermScope{}},
		{PermSystemdRead, PermScope{}},
	} {
		m := validManifest()
		m.HostAPI = "^1.5"
		m.Permissions = []Permission{c.p}
		m.PermScopes = map[Permission]PermScope{c.p: c.sc}
		err := m.Validate()
		if err == nil || !strings.Contains(err.Error(), "manifest: scope: "+string(c.p)+" takes no scope") {
			t.Fatalf("%s %+v: got %v", c.p, c.sc, err)
		}
	}
}
