package trinetra

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/internal/pluginsandbox"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

const (
	pluginTierForceEnv    = "TRINETRA_PLUGIN_TIER_FORCE"
	isolationWeakenedKey  = "plugins.isolation.weakened"
	isolationRecordName   = "isolation.json"
	hintInstallSystemd    = "install systemd"
	hintRunAsRoot         = "run as root"
	hintEnableUserNS      = "enable unprivileged user namespaces / AppArmor profile: run `sudo trinetra install`"
	hintDelegateCgroup    = "run `sudo trinetra install` to delegate cgroup v2 controllers (memory, cpu, pids)"
	systemdProbeTimeout   = 30 * time.Second
	systemdProbeUnitStem  = "trinetra-plugin-probe-"
	pluginAuditUnisolated = "plugin.unisolated"
)

// isolationInfo is the outcome of the isolation probe for this daemon run.
type isolationInfo struct {
	Tier     pluginrt.Tier
	NoCgroup bool
	Reasons  string
}

// String renders the tier for status output, e.g. "namespaces-root (no cgroup limits)".
func (i isolationInfo) String() string {
	s := string(i.Tier)
	if i.Tier == "" {
		s = "unknown"
	}
	if i.NoCgroup && (i.Tier == pluginrt.TierNSRoot || i.Tier == pluginrt.TierNSUser) {
		s += " (no cgroup limits)"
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
	isolationProbeNS       = pluginsandbox.Probe
	isolationProbeSystemd  = probeSystemdUnit
	isolationCgroupLimits  = pluginsandbox.CgroupLimitsAvailable
	delegatePluginCgroupFn = pluginsandbox.DelegateCgroup
	pluginAudit            = func(plugin.AuditEntry) {}
)

// selectTier picks the strongest tier the host offers and says why each stronger one was skipped. systemd must already include a successful transient-unit probe.
func selectTier(root, systemd bool, probe func(userNS bool) error) (pluginrt.Tier, string) {
	var why []string
	if systemd {
		return pluginrt.TierSystemd, ""
	}
	if root {
		why = append(why, "systemd: unavailable ("+hintInstallSystemd+")")
		if err := probe(false); err == nil {
			return pluginrt.TierNSRoot, strings.Join(why, "; ")
		} else {
			why = append(why, "namespaces-root: "+err.Error())
		}
	} else {
		why = append(why, "systemd, namespaces-root: not running as root ("+hintRunAsRoot+")")
	}
	if err := probe(true); err == nil {
		return pluginrt.TierNSUser, strings.Join(why, "; ")
	} else {
		why = append(why, "namespaces-user: "+err.Error()+" ("+hintEnableUserNS+")")
	}
	return pluginrt.TierNone, strings.Join(why, "; ")
}

// capProbe makes probes fail above the forced tier.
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

// detectIsolation probes the host once. systemd is a real transient-unit launch, the namespace tiers a dry-run spawn.
func detectIsolation(x Exec, allowUnisolated bool) isolationInfo {
	root := pluginIsRoot()
	var pre []string
	systemd := false
	if root && hasSystemd() {
		if err := isolationProbeSystemd(x); err != nil {
			pre = append(pre, "systemd: transient unit probe failed: "+err.Error())
		} else {
			systemd = true
		}
	}
	probe := isolationProbeNS
	force := pluginrt.Tier(os.Getenv(pluginTierForceEnv))
	switch force {
	case pluginrt.TierSystemd, pluginrt.TierNSRoot, pluginrt.TierNSUser:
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
			pre = append(pre, "systemd: capped by "+pluginTierForceEnv+"="+string(force))
		}
		probe = forcedProbe(force, probe)
	}
	tier, why := selectTier(root, systemd, probe)
	if len(pre) > 0 {
		why = strings.Join(pre, "; ") + "; " + why
	}
	info := isolationInfo{Tier: tier, Reasons: strings.Trim(why, "; ")}
	if tier == pluginrt.TierNSRoot || tier == pluginrt.TierNSUser {
		info.NoCgroup = !isolationCgroupLimits()
	}
	return info
}

// probeSystemdUnit starts a transient unit with the hardened template's properties and requires it to run to success.
func probeSystemdUnit(x Exec) error {
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	args := []string{"--unit", systemdProbeUnitStem + hex.EncodeToString(rnd[:]), "--wait", "--collect", "--quiet"}
	for _, p := range pluginrt.ProbeUnitProperties() {
		args = append(args, "-p", p)
	}
	noop := []string{"plugin-exec", "--probe-noop"}
	prog := ""
	for _, c := range []string{"/usr/bin/true", "/bin/true"} {
		if _, err := os.Stat(c); err == nil {
			prog, noop = c, nil
			break
		}
	}
	if prog == "" {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		prog = self
	}
	args = append(args, prog)
	args = append(args, noop...)
	out, err := x.Run("systemd-run", args...)
	if err != nil {
		return fmt.Errorf("systemd-run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

type isolationRecord struct {
	Tier pluginrt.Tier `json:"tier"`
	At   int64         `json:"at"`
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
	if prev.Tier != "" && info.Tier.Rank() < prev.Tier.Rank() {
		body := fmt.Sprintf("Plugins now run under %s; the previous start used %s.", info, prev.Tier)
		if info.Reasons != "" {
			body += " " + info.Reasons
		}
		if d.deliverAlert != nil {
			d.deliverAlert(Alert{Key: isolationWeakenedKey, Severity: SevInfo, Kind: "fire", Source: "plugin",
				Title: "Plugin isolation weakened: " + info.String(), Body: body, Time: now().Unix()})
		}
		pluginAudit(plugin.AuditEntry{TS: now().Unix(), Actor: "daemon", Via: "startup", Action: "plugin.isolation.weakened",
			Detail: string(prev.Tier) + " -> " + string(info.Tier)})
	}
	b, err := json.Marshal(isolationRecord{Tier: info.Tier, At: now().Unix()})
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
	i := detectIsolation(pluginExecutor, pluginsAllowUnisolated(d))
	pluginIsolation.put(i)
	return i
}

// describeIsolation is the status string for the plugin list, doctor and web page.
func describeIsolation(d *pluginDeps) string {
	s := currentIsolation(d).String()
	if currentIsolation(d).Tier == pluginrt.TierNone && pluginsAllowUnisolated(d) {
		s += " (opted in: plugins run unisolated)"
	}
	return s
}

// noIsolationReason is the plugin's Reason when it was refused for lack of isolation.
func noIsolationReason(d *pluginDeps) string {
	r := pluginrt.ErrNoIsolation.Error()
	if why := currentIsolation(d).Reasons; why != "" {
		r += " (" + why + ")"
	}
	return r + "; set plugins.allow_unisolated=true to run plugins without isolation"
}

// startUnisolated runs the plugin with no isolation (the admin's opt-in) and audits every start.
func startUnisolated(rec plugin.Installed, binPath, hostSock, tokenPath string) (supervisedProc, error) {
	pluginAudit(plugin.AuditEntry{TS: time.Now().Unix(), Actor: "daemon", Via: "supervisor", Action: pluginAuditUnisolated, Plugin: rec.ID,
		Version: rec.Version, Detail: "started unisolated: allow_unisolated is set and this host cannot isolate plugins"})
	return startProc(rec, binPath, hostSock, tokenPath, procUnisolated)
}

// doctorIsolationFn reports the tier a fresh probe finds, with the skipped-tier reasons and fix hints.
var doctorIsolationFn = doctorIsolation

func doctorIsolation(x Exec, c *config.Config) (string, []string) {
	info := detectIsolation(x, c.Plugins.AllowUnisolated)
	line := info.String()
	if info.Tier == pluginrt.TierNone && c.Plugins.AllowUnisolated {
		line += " (opted in: plugins run unisolated)"
	}
	var notes []string
	if info.Reasons != "" {
		for _, r := range strings.Split(info.Reasons, "; ") {
			notes = append(notes, "skipped "+r)
		}
	}
	if info.NoCgroup {
		notes = append(notes, "cgroup limits unavailable, plugins are limited by rlimits only: "+hintDelegateCgroup)
	}
	if info.Tier == pluginrt.TierNone && !c.Plugins.AllowUnisolated {
		notes = append(notes, "plugins will not start; set plugins.allow_unisolated=true to run them without isolation")
	}
	return line, notes
}
