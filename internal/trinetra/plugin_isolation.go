package trinetra

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/icmpecho"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const (
	pluginTierForceEnv    = "TRINETRA_PLUGIN_TIER_FORCE"
	isolationWeakenedKey  = "plugins.isolation.weakened"
	isolationRecordName   = "isolation.json"
	hintInstallSystemd    = "install systemd"
	hintRunAsRoot         = "run as root"
	hintAppArmorUserNS    = "AppArmor restricts unprivileged user namespaces: run `sudo trinetra apparmor-install`"
	hintEnableUserNS      = "enable unprivileged user namespaces / AppArmor profile: run `sudo trinetra install`"
	hintJailMount         = "user namespaces work, but the plugin jail could not mount a system directory; a mount below /usr, /lib, /bin or /sbin (such as the init `docker run --init` adds) may be locked: run the daemon as root, or report this with `trinetra doctor` output"
	hintDelegateCgroup    = "the daemon enables the cgroup v2 controllers (memory, cpu, pids) at start on hosts without a systemd init; check that cgroup v2 is mounted read-write and the daemon runs as root"
	systemdProbeTimeout   = 30 * time.Second
	systemdProbeUnitStem  = "trinetra-plugin-probe-"
	pluginAuditUnisolated = "plugin.unisolated"
)

// isolationInfo is the outcome of the isolation probe for this daemon run.
type isolationInfo struct {
	Tier     pluginrt.Tier
	NoCgroup bool
	// NoBindRestriction is set when nothing stops a plugin without net.listen from binding ports.
	NoBindRestriction bool
	// NoUDPBindRestriction is set when only TCP binds are denied (Landlock) and UDP binds stay open.
	NoUDPBindRestriction bool
	// BindFilter is set when the bpf(2) bind and protocol filter passed its dry run and is attached to plugin cgroups.
	BindFilter bool
	Reasons    string
}

// String renders the tier for status output, e.g. "namespaces-root (no cgroup limits)".
func (i isolationInfo) String() string {
	s := string(i.Tier)
	if i.Tier == "" {
		s = "unknown"
	}
	if i.Tier == pluginrt.TierNSRoot || i.Tier == pluginrt.TierNSUser || i.Tier == pluginrt.TierSystemd {
		var gaps []string
		if i.NoCgroup && i.Tier != pluginrt.TierSystemd {
			gaps = append(gaps, "no cgroup limits")
		}
		if i.NoBindRestriction {
			gaps = append(gaps, "no bind restriction")
		} else if i.NoUDPBindRestriction {
			gaps = append(gaps, "no UDP bind restriction")
		}
		if len(gaps) > 0 {
			s += " (" + strings.Join(gaps, ", ") + ")"
		}
	}
	return s
}

type isolationHolder struct {
	mu   sync.Mutex
	info isolationInfo
	set  bool
}

func (h *isolationHolder) get() (isolationInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.info, h.set
}

func (h *isolationHolder) put(i isolationInfo) {
	h.mu.Lock()
	h.info, h.set = i, true
	h.mu.Unlock()
}

// pluginIsolation is the tier chosen for this daemon run.
var pluginIsolation = &isolationHolder{}

var (
	isolationProbeNS      = pluginsandbox.Probe
	isolationProbeSystemd = probeSystemdUnit
	isolationCgroupLimits = pluginsandbox.CgroupLimitsAvailable
	isolationLandlockABI  = pluginsandbox.LandlockABI
	isolationBindEnforced = pluginsandbox.LandlockBindEnforced
	isolationSystemdBPF   = systemdHasBPFFramework

	isolationBindFilterNS      = pluginsandbox.BindFilterAvailable
	isolationBindFilterSystemd = probeSystemdBindFilter
	delegatePluginCgroupFn     = pluginsandbox.DelegateCgroup
	systemdIsPID1              = func() bool {
		b, err := os.ReadFile("/proc/1/comm")
		return err == nil && strings.TrimSpace(string(b)) == "systemd"
	}
	pluginAudit = func(plugin.AuditEntry) error { return nil }
)

// selectTier picks the strongest tier the host offers and says why each stronger one was skipped. systemd must already include a successful transient-unit probe. A root daemon never falls through to the user-namespace tier.
func selectTier(root, systemd bool, probe func(userNS bool) error) (pluginrt.Tier, string) {
	if systemd {
		return pluginrt.TierSystemd, ""
	}
	var why []string
	if root {
		why = append(why, "systemd: unavailable ("+hintInstallSystemd+")")
		err := probe(false)
		if err == nil {
			return pluginrt.TierNSRoot, strings.Join(why, "; ")
		}
		why = append(why, "namespaces-root: "+err.Error())
		return pluginrt.TierNone, strings.Join(why, "; ")
	}
	why = append(why, "systemd, namespaces-root: not running as root ("+hintRunAsRoot+")")
	err := probe(true)
	if err == nil {
		return pluginrt.TierNSUser, strings.Join(why, "; ")
	}
	hint := hintEnableUserNS
	switch {
	case isJailMountErr(err):
		hint = hintJailMount
	case apparmorRestrictsUserNS():
		hint = hintAppArmorUserNS
	}
	why = append(why, "namespaces-user: "+err.Error()+" ("+hint+")")
	return pluginrt.TierNone, strings.Join(why, "; ")
}

// isJailMountErr reports whether a probe got past namespace creation and failed binding or remounting a path into the jail.
func isJailMountErr(err error) bool {
	m := err.Error()
	return strings.Contains(m, "bind /") || strings.Contains(m, "remount /") || strings.Contains(m, "not read-only, nosuid and nodev")
}

// forcedProbe makes probes fail above the forced tier.
func forcedProbe(force pluginrt.Tier, probe func(bool) error) func(bool) error {
	return func(userNS bool) error {
		switch {
		case force == pluginrt.TierNone:
			return fmt.Errorf("capped by %s=%s", pluginTierForceEnv, force)
		case force == pluginrt.TierNSUser && !userNS:
			return fmt.Errorf("capped by %s=%s", pluginTierForceEnv, force)
		}
		return probe(userNS)
	}
}

// detectIsolation probes the host once. systemd is a real transient-unit launch, the namespace tiers a dry-run spawn. With delegate set, a root daemon on a host whose init is not systemd enables the cgroup v2 controllers before checking for limits.
func detectIsolation(x Exec, allowUnisolated, delegate bool) isolationInfo {
	root := pluginIsRoot()
	var notes []string
	systemd := false
	var dropped []string
	if root && hasSystemd() {
		var err error
		dropped, err = isolationProbeSystemd(x)
		if err != nil {
			notes = append(notes, "systemd: transient unit probe failed: "+err.Error())
		} else {
			systemd = true
			if len(dropped) > 0 {
				notes = append(notes, "systemd: this host's systemd does not know "+strings.Join(dropped, ", ")+"; probed without them")
			}
		}
	}
	probe := isolationProbeNS
	force := pluginrt.Tier(os.Getenv(pluginTierForceEnv))
	switch force {
	case pluginrt.TierSystemd, pluginrt.TierNSRoot:
	case pluginrt.TierNSUser:
		if root {
			notes = append(notes, pluginTierForceEnv+"=namespaces-user ignored: a root daemon does not use the user-namespace tier")
			force = ""
		}
	case pluginrt.TierNone:
		if !allowUnisolated {
			force = ""
		}
	default:
		force = ""
	}
	if force != "" {
		if systemd && force.Rank() < pluginrt.TierSystemd.Rank() {
			systemd = false
			notes = append(notes, "systemd: capped by "+pluginTierForceEnv+"="+string(force))
		}
		probe = forcedProbe(force, probe)
	}
	tier, why := selectTier(root, systemd, probe)
	if why != "" {
		notes = append(notes, why)
	}
	info := isolationInfo{Tier: tier}
	if tier == pluginrt.TierSystemd {
		if err := isolationBindFilterSystemd(x, dropped); err != nil {
			notes = append(notes, "bind filter unavailable: "+err.Error())
			if !isolationSystemdBPF(x) {
				info.NoBindRestriction = true
				notes = append(notes, "no bind restriction (this systemd is built without BPF_FRAMEWORK, so SocketBindDeny is not enforced)")
			}
		} else {
			info.BindFilter = true
		}
	}
	if tier == pluginrt.TierNSRoot || tier == pluginrt.TierNSUser {
		if delegate && tier == pluginrt.TierNSRoot && !systemdIsPID1() {
			if err := delegatePluginCgroupFn(); err != nil {
				notes = append(notes, "cgroup delegation: "+err.Error())
			}
		}
		info.NoCgroup = !isolationCgroupLimits()
		if tier == pluginrt.TierNSRoot {
			self, err := os.Executable()
			if err == nil {
				err = isolationBindFilterNS(self)
			}
			if err != nil {
				notes = append(notes, "bind filter unavailable: "+err.Error())
			} else {
				info.BindFilter = true
			}
		}
		abi := isolationLandlockABI()
		switch {
		case abi < 2:
			notes = append(notes, "landlock unavailable (ABI < 2); plugin files are restricted by mounts only")
		case abi < 4 && !info.BindFilter:
			notes = append(notes, "no bind restriction (landlock ABI < 4)")
		}
		if !info.BindFilter {
			tcpDenied := abi >= 4
			if tcpDenied && !isolationBindEnforced() {
				tcpDenied = false
				notes = append(notes, fmt.Sprintf("no bind restriction (landlock ABI %d, but TCP bind denial is not enforced by this kernel)", abi))
			}
			info.NoBindRestriction, info.NoUDPBindRestriction = !tcpDenied, tcpDenied
		}
	}
	info.Reasons = strings.Join(notes, "; ")
	return info
}

var unknownPropertyRe = regexp.MustCompile(`(?i)\bunknown (?:assignment|property)\b`)

// probeSystemdUnit starts a transient unit with the hardened template's properties and requires it to run to success. When this host's systemd rejects a property as unknown it retries without it and returns the dropped names; any other failure is an error.
func probeSystemdUnit(x Exec) ([]string, error) {
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	unit := systemdProbeUnitStem + hex.EncodeToString(rnd[:])
	prog, tail := "", []string(nil)
	for _, c := range []string{"/usr/bin/true", "/bin/true"} {
		if _, err := os.Stat(c); err == nil {
			prog = c
			break
		}
	}
	if prog == "" {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		prog, tail = self, []string{"plugin-exec", "--probe-noop"}
	}
	props := pluginrt.ProbeUnitProperties()
	props = append(props, fmt.Sprintf("RuntimeMaxSec=%d", int(systemdProbeTimeout/time.Second)))
	var dropped []string
	for {
		args := []string{"--unit", unit, "--wait", "--collect", "--quiet"}
		for _, p := range props {
			args = append(args, "-p", p)
		}
		args = append(args, prog)
		args = append(args, tail...)
		out, err := x.Run("systemd-run", args...)
		if err == nil {
			return dropped, nil
		}
		bad := ""
		if unknownPropertyRe.Match(out) {
			for _, p := range props {
				if k, _, _ := strings.Cut(p, "="); k != "RuntimeMaxSec" && strings.Contains(string(out), k) {
					bad = k
					break
				}
			}
		}
		if bad == "" {
			return nil, fmt.Errorf("systemd-run: %v: %s", err, strings.TrimSpace(string(out)))
		}
		kept := props[:0:0]
		for _, p := range props {
			if k, _, _ := strings.Cut(p, "="); k != bad {
				kept = append(kept, p)
			}
		}
		props = kept
		dropped = append(dropped, bad)
	}
}

type isolationRecord struct {
	Tier     pluginrt.Tier `json:"tier"`
	NoCgroup bool          `json:"no_cgroup,omitempty"`
	At       int64         `json:"at"`
}

func isolationRecordPath(stateDir string) string {
	return filepath.Join(stateDir, "plugins", isolationRecordName)
}

// recordIsolation stores the tier and, when it is weaker than the one recorded earlier, raises the info alert and audits it.
func recordIsolation(d *pluginDeps, info isolationInfo) {
	path := isolationRecordPath(d.stateDir)
	var prev isolationRecord
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &prev)
	}
	now := time.Now
	if d.now != nil {
		now = d.now
	}
	lostLimits := info.Tier.Rank() == prev.Tier.Rank() && info.NoCgroup && !prev.NoCgroup
	if prev.Tier != "" && (info.Tier.Rank() < prev.Tier.Rank() || lostLimits) {
		body := fmt.Sprintf("Plugins now run under %s; the previous start used %s.", info, prev.Tier)
		if lostLimits {
			body = fmt.Sprintf("Plugins still run under %s but the cgroup limits are gone; only rlimits apply.", info.Tier)
		}
		if info.Reasons != "" {
			body += " " + info.Reasons
		}
		if d.deliverAlert != nil {
			d.deliverAlert(Alert{Key: isolationWeakenedKey, Severity: SevInfo, Kind: "fire", Source: "plugin",
				Title: "Plugin isolation weakened: " + info.String(), Body: body, Time: now().Unix()})
		}
		detail := string(prev.Tier) + " -> " + string(info.Tier)
		if lostLimits {
			detail = string(info.Tier) + ": cgroup limits lost"
		}
		if err := pluginAudit(plugin.AuditEntry{TS: now().Unix(), Actor: "daemon", Via: "startup", Action: "plugin.isolation.weakened", Detail: detail}); err != nil && d.logf != nil {
			d.logf("plugins: audit isolation change: %v", err)
		}
	}
	b, err := json.Marshal(isolationRecord{Tier: info.Tier, NoCgroup: info.NoCgroup, At: now().Unix()})
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		if err := update.WriteFileAtomic(path, b, 0o600); err != nil && d.logf != nil {
			d.logf("plugins: record isolation tier: %v", err)
		}
	}
}

// pluginsAllowUnisolated reads the admin opt-in from the live config.
func pluginsAllowUnisolated(d *pluginDeps) bool {
	return d != nil && d.getCfg != nil && d.getCfg().Plugins.AllowUnisolated
}

// currentIsolation returns the chosen tier, probing on first use when the runtime was not wired.
func currentIsolation(d *pluginDeps) isolationInfo {
	if i, ok := pluginIsolation.get(); ok {
		return i
	}
	i := detectIsolation(pluginExecutor, pluginsAllowUnisolated(d), false)
	pluginIsolation.put(i)
	return i
}

// describeIsolation is the status string for the plugin list, doctor and web page.
func describeIsolation(d *pluginDeps) string {
	info := currentIsolation(d)
	s := info.String()
	if info.Tier == pluginrt.TierNone && pluginsAllowUnisolated(d) {
		s += " (opted in: plugins run unisolated)"
	}
	return s
}

// pluginsUnisolated reports whether plugins currently run with no isolation by the admin's choice.
func pluginsUnisolated(d *pluginDeps) bool {
	return currentIsolation(d).Tier == pluginrt.TierNone && pluginsAllowUnisolated(d)
}

// noIsolationReason is the plugin's Reason when it was refused for lack of isolation.
func noIsolationReason(d *pluginDeps) string {
	r := pluginrt.ErrNoIsolation.Error()
	if why := currentIsolation(d).Reasons; why != "" {
		r += " (" + why + ")"
	}
	return r + "; set plugins.allow_unisolated=true or fix isolation, then restart trinetra"
}

// startUnisolated runs the plugin with no isolation (the admin's opt-in); every start is audited and a start that cannot be audited does not happen.
func startUnisolated(rec plugin.Installed, binPath, hostSock, tokenPath string) (supervisedProc, error) {
	err := pluginAudit(plugin.AuditEntry{TS: time.Now().Unix(), Actor: "daemon", Via: "supervisor", Action: pluginAuditUnisolated, Plugin: rec.ID,
		Version: rec.Version, Detail: "started unisolated: allow_unisolated is set and this host cannot isolate plugins"})
	if err != nil {
		return nil, fmt.Errorf("not started: cannot audit the unisolated start: %w", err)
	}
	if !pluginIsRoot() {
		if err := makeNotDumpable(); err != nil {
			return nil, fmt.Errorf("not started: %w", err)
		}
	}
	return startProc(rec, binPath, hostSock, tokenPath, procUnisolated)
}

// doctorIsolationFn reports the tier plugins run under: the daemon's cached result when this process is the daemon, else a labelled fresh probe.
var doctorIsolationFn = doctorIsolation

func doctorIsolation(x Exec, c *config.Config) (string, []string) {
	info, cached := pluginIsolation.get()
	if !cached {
		info = detectIsolation(x, c.Plugins.AllowUnisolated, false)
	}
	line := info.String()
	if info.Tier == pluginrt.TierNone && c.Plugins.AllowUnisolated {
		line += " (opted in: plugins run unisolated)"
	}
	if !cached {
		line += " [fresh probe, not the running daemon's result]"
	}
	var notes []string
	if info.Reasons != "" {
		notes = append(notes, strings.Split(info.Reasons, "; ")...)
	}
	if info.NoUDPBindRestriction {
		if info.Tier == pluginrt.TierNSUser {
			notes = append(notes, "no UDP bind restriction: the bind filter needs a root daemon; run trinetra as root or under systemd")
		} else {
			notes = append(notes, "no UDP bind restriction: plugins with net.outbound can bind UDP ports; TCP binds are denied by Landlock")
		}
	}
	if info.NoCgroup {
		notes = append(notes, "cgroup limits unavailable, plugins are limited by rlimits only: "+cgroupHint(info))
	}
	if info.Tier == pluginrt.TierNone && !c.Plugins.AllowUnisolated {
		notes = append(notes, "plugins will not start; set plugins.allow_unisolated=true to run them without isolation")
	}
	return line, notes
}

// doctorPingFn describes how the daemon sends plugin pings; it is empty where ping is unsupported.
var doctorPingFn = doctorPing

func doctorPing() string {
	mode, err := icmpecho.Probe()
	switch {
	case errors.Is(err, icmpecho.ErrUnsupported):
		return ""
	case err != nil:
		return "unavailable: " + err.Error()
	}
	return mode
}

// doctorLogRoots names the logs.files roots and what keeps plugins from reading them directly; it is empty while the isolation tier is unknown.
func doctorLogRoots(c *config.Config, isolation string) string {
	if isolation == "" {
		return ""
	}
	roots := strings.Join(c.PluginsLogRoots(), ", ")
	if strings.HasPrefix(isolation, string(pluginrt.TierSystemd)) {
		return roots + " (hidden from plugins by the unit's InaccessiblePaths; read through logs.files)"
	}
	if strings.HasPrefix(isolation, string(pluginrt.TierNone)) {
		return roots + " (plugins run unisolated: not hidden from them)"
	}
	return roots + " (not mounted into the plugin jail; read through logs.files)"
}

// systemdHasBPFFramework reports whether systemd was built with BPF support, which SocketBindDeny needs; builds without it accept the property and enforce nothing.
func systemdHasBPFFramework(x Exec) bool {
	if x == nil {
		return true
	}
	out, err := x.Run("systemctl", "--version")
	return err == nil && strings.Contains(string(out), "+BPF_FRAMEWORK")
}

// daemonBindGap is the daemon's HostBindGap: the gap of the tier it runs plugins under, "all" while that is unknown.
func daemonBindGap() string {
	i, ok := pluginIsolation.get()
	switch {
	case !ok || i.Tier == pluginrt.TierNone || i.NoBindRestriction:
		return "all"
	case i.NoUDPBindRestriction:
		return "udp"
	}
	return ""
}

// requireBindFilter reports whether a jailed start must fail unless the bind filter attaches: the tier line claims it and the grant lacks net.listen.
func requireBindFilter(info isolationInfo, userNS bool, granted []manifest.Permission) bool {
	return info.BindFilter && !userNS && !slices.Contains(granted, manifest.PermNetListen)
}

// cgroupHint says how to get cgroup limits back; under a systemd init the daemon never delegates, so the way is the systemd tier.
func cgroupHint(info isolationInfo) string {
	if info.Tier == pluginrt.TierNSRoot && systemdIsPID1() {
		return "systemd owns this host's cgroup tree, so plugins get limits in the systemd tier: fix the systemd probe failure above"
	}
	return hintDelegateCgroup
}

// requireCgroup reports whether a start must fail without the plugin cgroup: raised limits need it, and so does a namespace tier whose status promises cgroup limits.
func requireCgroup(info isolationInfo, lim pluginrt.Limits) bool {
	ns := info.Tier == pluginrt.TierNSRoot || info.Tier == pluginrt.TierNSUser
	return lim != pluginrt.DefaultLimits || (ns && !info.NoCgroup)
}

// probeSystemdBindFilter runs the dry-run check in a transient unit with the template's hardening and the same privileged ExecStartPre the plugin units use.
func probeSystemdBindFilter(x Exec, dropped []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	pre, ok := pluginrt.BindFilterExecStartPre(self, true)
	if !ok {
		return fmt.Errorf("the executable path %q cannot be used in a unit file", self)
	}
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	args := []string{"--unit", systemdProbeUnitStem + hex.EncodeToString(rnd[:]), "--wait", "--collect", "--quiet"}
	for _, p := range pluginrt.ProbeUnitProperties() {
		if k, _, _ := strings.Cut(p, "="); !slices.Contains(dropped, k) {
			args = append(args, "-p", p)
		}
	}
	args = append(args, "-p", fmt.Sprintf("RuntimeMaxSec=%d", int(systemdProbeTimeout/time.Second)), "-p", "ExecStartPre="+pre, self, "plugin-exec", "--bind-verify")
	if out, err := x.Run("systemd-run", args...); err != nil {
		return fmt.Errorf("systemd-run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// doctorPluginsFn lists the installed plugin records for the doctor.
var doctorPluginsFn = func() []plugin.Installed {
	recs, _ := pluginrt.ListRecords(stateDir)
	return recs
}

// pluginControlLines reports the plugin control policy and the plugins granted above the unverified cap.
func pluginControlLines(c *config.Config, recs []plugin.Installed, daemonUser string) []string {
	cap, err := manifest.ParseTier(c.PluginsUnverifiedMaxRisk())
	if err != nil {
		cap = manifest.TierLow
	}
	pushed, deny := "refused", "none"
	if c.PluginsAcceptPushedControl() {
		pushed = "accepted"
	}
	if d := c.PluginsControlDeny(); len(d) > 0 {
		deny = strings.Join(d, ", ")
	}
	out := []string{fmt.Sprintf("unverified plugins up to %s; pushed control %s; deny list: %s; daemon %s", cap, pushed, deny, daemonUser)}
	for _, r := range recs {
		if r.Trust != plugin.TrustUnverified {
			continue
		}
		var top manifest.Permission
		for _, p := range r.Granted {
			if manifest.InfoOf(p).Tier > cap && (top == "" || manifest.InfoOf(p).Tier > manifest.InfoOf(top).Tier) {
				top = p
			}
		}
		if top != "" {
			out = append(out, fmt.Sprintf("%s holds %s (%s), above the unverified cap (%s)", r.ID, top, manifest.InfoOf(top).Tier, cap))
		}
	}
	return out
}
