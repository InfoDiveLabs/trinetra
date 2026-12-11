package manifest

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Permission is one grantable plugin ability.
type Permission string

const (
	PermMetricsRead    Permission = "metrics.read"
	PermMetricsPublish Permission = "metrics.publish"
	PermAlertsRead     Permission = "alerts.read"
	PermAlertsRaise    Permission = "alerts.raise"
	PermDockerRead     Permission = "docker.read"
	PermLogsRead       Permission = "logs.read"
	PermFleetRead      Permission = "fleet.read"
	PermNetOutbound    Permission = "net.outbound"
	PermNetListen      Permission = "net.listen"
	PermHWGPU          Permission = "hw.gpu"
	PermAlertsDeliver  Permission = "alerts.deliver"
	PermNotifySend     Permission = "notify.send"
	PermLogsFiles      Permission = "logs.files"
	PermNetICMP        Permission = "net.icmp"
	PermResourcesRaise Permission = "resources.raise"

	PermDockerControl   Permission = "docker.control"
	PermDockerPrune     Permission = "docker.prune"
	PermDockerUpdate    Permission = "docker.update"
	PermSystemdRead     Permission = "systemd.read"
	PermSystemdControl  Permission = "systemd.control"
	PermLogsJournal     Permission = "logs.journal"
	PermProcRead        Permission = "proc.read"
	PermProcSignal      Permission = "proc.signal"
	PermCronRead        Permission = "cron.read"
	PermHostInfo        Permission = "host.info"
	PermHostPower       Permission = "host.power"
	PermPackagesRead    Permission = "packages.read"
	PermPackagesUpgrade Permission = "packages.upgrade"
	PermCommandsRun     Permission = "commands.run"
	PermHWSmart         Permission = "hw.smart"
	PermHWSensors       Permission = "hw.sensors"
	PermStorageRead     Permission = "storage.read"
	PermStorageMaintain Permission = "storage.maintain"
	PermFilesUsage      Permission = "files.usage"
	PermNetInfo         Permission = "net.info"
	PermFirewallRead    Permission = "firewall.read"
	PermCertsRead       Permission = "certs.read"
	PermAuthRead        Permission = "auth.read"
	PermGuestsRead      Permission = "guests.read"
	PermGuestsControl   Permission = "guests.control"
	PermAlertsManage    Permission = "alerts.manage"
	PermStatusManage    Permission = "status.manage"

	PermErrorsRead Permission = "errors.read"
)

// Permissions is the grantable vocabulary.
var Permissions = []Permission{PermMetricsRead, PermMetricsPublish, PermAlertsRead, PermAlertsRaise,
	PermDockerRead, PermLogsRead, PermFleetRead, PermNetOutbound, PermNetListen, PermHWGPU, PermAlertsDeliver, PermNotifySend,
	PermLogsFiles, PermNetICMP, PermResourcesRaise, PermDockerControl, PermDockerPrune, PermDockerUpdate, PermErrorsRead, PermSystemdRead, PermProcRead}

// RefusedPermissions are names no plugin may hold, with the reason shown to the author.
var RefusedPermissions = map[Permission]string{
	"exec":           "exec is not available to plugins; see commands.run",
	"docker.socket":  "the Docker socket is not available to plugins; see docker.control",
	"files.read":     "general file reads are not available to plugins; see logs.files, logs.journal, certs.read, cron.read, auth.read and files.usage",
	"files.write":    "plugins cannot write host files",
	"net.unix":       "plugins cannot open host unix sockets; use TCP on localhost with net.outbound",
	"fleet.control":  "a plugin acts only on the node it runs on",
	"config.write":   "plugins cannot change Trinetra's configuration",
	"plugins.manage": "plugins cannot manage plugins",
}

// Known reports whether p is in Permissions.
func (p Permission) Known() bool { return containsPerm(Permissions, p) }

func containsPerm(list []Permission, p Permission) bool {
	for _, q := range list {
		if q == p {
			return true
		}
	}
	return false
}

var permDescriptions = map[Permission]string{
	PermMetricsRead:    "can read this host's metrics and history",
	PermMetricsPublish: "can add its own metrics to Trinetra's charts and history",
	PermAlertsRead:     "can see active and past alerts",
	PermAlertsRaise:    "can raise and resolve its own alerts through your notification channels",
	PermDockerRead:     "can see your Docker containers, their images, health and resource use",
	PermLogsRead:       "can read container logs, which may contain secrets",
	PermFleetRead:      "can see the fleet's nodes and their status",
	PermNetOutbound:    "can make outbound network connections",
	PermNetListen:      "can open a network port on this host",
	PermHWGPU:          "can read your graphics cards (GPU) for utilisation, memory and temperature",
	PermAlertsDeliver:  "can receive the alerts sent to its channels, including their full text",
	PermNotifySend:     "can send messages through your notification channels",
	PermLogsFiles:      "can read these log files on this host, which may contain secrets",
	PermNetICMP:        "can send ping (ICMP echo) requests to any address and look up host names",
	PermResourcesRaise: "can use more memory, CPU or tasks than the default plugin limits",
	PermDockerControl:  "can {verbs} these Docker containers when an admin asks",
	PermDockerPrune:    "can delete unused Docker images and build cache to free disk space",
	PermDockerUpdate:   "can download new images and recreate these Docker Compose projects",
	PermSystemdRead:    "can see this host's systemd services and whether they are running",
	PermProcRead:       "can see the processes running on this host: their IDs, names, state and start times",
	PermErrorsRead:     "can read Trinetra's error reports from all components and fleet nodes, which may include host names and file paths; secrets are redacted on a best-effort basis",
}

// Describe returns the plain-language consent line for p, naming every verb p has.
func Describe(p Permission) string { return DescribeVerbs(p, nil) }

// DescribeVerbs returns the consent line for p naming those of verbs that p has, or every verb p has when none of verbs is one.
func DescribeVerbs(p Permission, verbs []string) string {
	d, ok := permDescriptions[p]
	if !ok {
		return "unknown permission"
	}
	if verbs = known(verbs, InfoOf(p).Verbs); len(verbs) == 0 {
		verbs = InfoOf(p).Verbs
	}
	list := strings.Join(verbs, ", ")
	if n := len(verbs); n > 1 {
		list = strings.Join(verbs[:n-1], ", ") + " and " + verbs[n-1]
	}
	return strings.ReplaceAll(d, "{verbs}", list)
}

// Missing returns requested minus granted, deduplicated and sorted.
func Missing(granted, requested []Permission) []Permission {
	have := map[Permission]bool{}
	for _, p := range granted {
		have[p] = true
	}
	var out []Permission
	for _, p := range requested {
		if !have[p] {
			have[p] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// RiskWarning is the unverified-plugin warning shown by the CLI and web.
func RiskWarning(name, version, publisher string) string {
	return RiskWarningOn(name, version, publisher, "this host")
}

// RiskWarningOn is RiskWarning naming where the plugin will run.
func RiskWarningOn(name, version, publisher, where string) string {
	return fmt.Sprintf("WARNING: %s %s is an UNVERIFIED community plugin.\n"+
		"It was not reviewed or signed by the Trinetra registry. It will run on %s\n"+
		"with the permissions you grant below. Only continue if you trust its publisher\n"+
		"(%s).", name, version, where, publisher)
}

// known returns the entries of got that are in vocab, without duplicates, in got's order.
func known(got, vocab []string) []string {
	var out []string
	for _, v := range got {
		if slices.Contains(vocab, v) && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
