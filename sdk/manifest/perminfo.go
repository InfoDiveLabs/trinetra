package manifest

import "fmt"

// Tier is the risk level of a permission.
type Tier int

const (
	TierLow Tier = iota + 1
	TierMedium
	TierHigh
	TierCritical
)

var tierNames = [...]string{"", "low", "medium", "high", "critical"}

// String is the tier's lowercase name.
func (t Tier) String() string {
	if t < TierLow || t > TierCritical {
		return ""
	}
	return tierNames[t]
}

// ParseTier parses a tier name.
func ParseTier(s string) (Tier, error) {
	for t := TierLow; t <= TierCritical; t++ {
		if tierNames[t] == s {
			return t, nil
		}
	}
	return 0, fmt.Errorf("unknown tier %q", s)
}

// Mode is how a permission may be exercised.
type Mode int

const (
	ModeRead Mode = iota + 1
	ModeInteractive
	ModeInteractiveOrUnattended
	ModeUnattended
)

// NameRule says what a permission's scope names mean.
type NameRule int

const (
	NamesNone NameRule = iota
	NamesUnits
	NamesCommands
	NamesCertPatterns
)

// PermInfo is the data row for one permission.
type PermInfo struct {
	Tier       Tier
	Mode       Mode
	Verbs      []string
	Flags      []string
	Names      NameRule
	Targets    string
	Selectors  []string
	MaxTargets int
}

// Ticketed reports whether calls need a click ticket.
func (i PermInfo) Ticketed() bool {
	return i.Mode == ModeInteractive || i.Mode == ModeInteractiveOrUnattended
}

func readRow(t Tier) PermInfo { return PermInfo{Tier: t, Mode: ModeRead} }

var permInfo = map[Permission]PermInfo{
	PermMetricsRead:    readRow(TierLow),
	PermMetricsPublish: readRow(TierLow),
	PermAlertsRead:     readRow(TierLow),
	PermDockerRead:     readRow(TierLow),
	PermFleetRead:      readRow(TierLow),
	PermHWGPU:          readRow(TierLow),
	PermNetICMP:        readRow(TierLow),
	PermAlertsRaise:    readRow(TierMedium),
	PermLogsRead:       readRow(TierMedium),
	PermNetOutbound:    readRow(TierMedium),
	PermNetListen:      readRow(TierMedium),
	PermAlertsDeliver:  readRow(TierMedium),
	PermNotifySend:     readRow(TierMedium),
	PermLogsFiles:      readRow(TierMedium),
	PermResourcesRaise: readRow(TierMedium),
	PermErrorsRead:     readRow(TierMedium),

	PermDockerControl:   {Tier: TierHigh, Mode: ModeInteractiveOrUnattended, Verbs: []string{"start", "stop", "restart", "pause", "unpause", "kill"}, Targets: "containers", Selectors: []string{"all", "label", "prefix"}, MaxTargets: 64},
	PermDockerPrune:     {Tier: TierHigh, Mode: ModeInteractiveOrUnattended, Verbs: []string{"dangling", "build-cache", "unused"}},
	PermDockerUpdate:    {Tier: TierHigh, Mode: ModeInteractiveOrUnattended, Verbs: []string{"update"}, Targets: "projects", Selectors: []string{"all", "prefix"}, MaxTargets: 64},
	PermSystemdRead:     readRow(TierLow),
	PermSystemdControl:  {Tier: TierHigh, Mode: ModeInteractiveOrUnattended, Verbs: []string{"start", "stop", "restart", "reload", "enable", "disable"}, Targets: "units", Selectors: []string{"none"}, MaxTargets: 64},
	PermLogsJournal:     {Tier: TierMedium, Mode: ModeRead, Flags: []string{"kernel"}, Names: NamesUnits},
	PermProcRead:        {Tier: TierMedium, Mode: ModeRead, Flags: []string{"cmdline"}},
	PermProcSignal:      {Tier: TierHigh, Mode: ModeInteractiveOrUnattended, Verbs: []string{"TERM", "KILL", "HUP"}, Targets: "processes", Selectors: []string{"none"}, MaxTargets: 32},
	PermCronRead:        {Tier: TierMedium, Mode: ModeRead, Flags: []string{"commands"}},
	PermHostInfo:        readRow(TierLow),
	PermHostPower:       {Tier: TierCritical, Mode: ModeInteractive, Verbs: []string{"reboot", "poweroff", "cancel"}},
	PermPackagesRead:    readRow(TierLow),
	PermPackagesUpgrade: {Tier: TierCritical, Mode: ModeInteractive, Verbs: []string{"refresh", "security", "all"}},
	PermCommandsRun:     {Tier: TierCritical, Mode: ModeInteractiveOrUnattended, Verbs: []string{"run"}, Names: NamesCommands},
	PermHWSmart:         readRow(TierLow),
	PermHWSensors:       readRow(TierLow),
	PermStorageRead:     readRow(TierLow),
	PermStorageMaintain: {Tier: TierMedium, Mode: ModeInteractiveOrUnattended, Verbs: []string{"smart-short", "smart-long", "zfs-scrub", "btrfs-scrub", "raid-check", "trim"}},
	PermFilesUsage:      {Tier: TierMedium, Mode: ModeRead, Targets: "folders", Selectors: []string{"none"}, MaxTargets: 8},
	PermNetInfo:         readRow(TierLow),
	PermFirewallRead:    readRow(TierMedium),
	PermCertsRead:       {Tier: TierLow, Mode: ModeRead, Names: NamesCertPatterns},
	PermAuthRead:        readRow(TierMedium),
	PermGuestsRead:      readRow(TierLow),
	PermGuestsControl:   {Tier: TierHigh, Mode: ModeInteractiveOrUnattended, Verbs: []string{"start", "shutdown", "reboot", "force-stop"}, Targets: "guests", Selectors: []string{"all", "prefix"}, MaxTargets: 64},
	PermAlertsManage:    {Tier: TierMedium, Mode: ModeUnattended},
	PermStatusManage:    {Tier: TierMedium, Mode: ModeUnattended},
}

// InfoOf returns the table row for p, or the zero value for an unknown name.
func InfoOf(p Permission) PermInfo { return permInfo[p] }

// MaxTier is the highest tier among ps, or 0 for none.
func MaxTier(ps []Permission) Tier {
	var t Tier
	for _, p := range ps {
		t = max(t, InfoOf(p).Tier)
	}
	return t
}
