package trinetra

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

func setIsolationForTest(t *testing.T, info isolationInfo) {
	t.Helper()
	prev, was := pluginIsolation.get()
	pluginIsolation.put(info)
	t.Cleanup(func() {
		pluginIsolation.mu.Lock()
		pluginIsolation.info, pluginIsolation.set = prev, was
		pluginIsolation.mu.Unlock()
	})
}

type auditSink struct {
	mu  sync.Mutex
	es  []plugin.AuditEntry
	err error
}

func (a *auditSink) add(e plugin.AuditEntry) error {
	a.mu.Lock()
	a.es = append(a.es, e)
	a.mu.Unlock()
	return a.err
}

func captureAudit(t *testing.T) *auditSink {
	t.Helper()
	a := &auditSink{}
	prev := pluginAudit
	pluginAudit = a.add
	t.Cleanup(func() { pluginAudit = prev })
	return a
}

func isolationDeps(t *testing.T, allow bool) *pluginDeps {
	t.Helper()
	cfg := config.Default()
	cfg.Plugins.AllowUnisolated = allow
	prev := currentPluginDeps
	d := &pluginDeps{stateDir: t.TempDir(), hostDir: t.TempDir(), getCfg: func() *config.Config { return cfg }}
	currentPluginDeps = d
	t.Cleanup(func() { currentPluginDeps = prev })
	return d
}

func TestSelectTierOrder(t *testing.T) {
	ok := func(bool) error { return nil }
	if tier, _ := selectTier(true, true, ok); tier != pluginrt.TierSystemd {
		t.Fatalf("root+systemd = %s", tier)
	}
	if tier, _ := selectTier(true, false, ok); tier != pluginrt.TierNSRoot {
		t.Fatalf("root = %s", tier)
	}
	var asked []bool
	userOnly := func(userNS bool) error {
		asked = append(asked, userNS)
		if !userNS {
			return errors.New("must not be asked")
		}
		return nil
	}
	if tier, _ := selectTier(false, false, userOnly); tier != pluginrt.TierNSUser || len(asked) != 1 {
		t.Fatalf("non-root = %s, probes %v", tier, asked)
	}
	tier, why := selectTier(false, false, func(bool) error { return errors.New("clone: EPERM") })
	if tier != pluginrt.TierNone || !strings.Contains(why, "clone: EPERM") || !strings.Contains(why, "AppArmor") {
		t.Fatalf("tier %s reason %q", tier, why)
	}
	tier, why = selectTier(false, false, func(bool) error { return errors.New("trinetra plugin-exec: bind /sbin: invalid argument") })
	if tier != pluginrt.TierNone || strings.Contains(why, hintEnableUserNS) || strings.Contains(why, "AppArmor") || !strings.Contains(why, hintJailMount) {
		t.Fatalf("jail mount failure blamed on user namespaces: %q", why)
	}
	tier, why = selectTier(true, false, func(bool) error { return errors.New("no userns") })
	if tier != pluginrt.TierNone || !strings.Contains(why, "systemd") || !strings.Contains(why, "namespaces-root: no userns") {
		t.Fatalf("tier %s reason %q", tier, why)
	}
	tier, _ = selectTier(true, false, func(userNS bool) error {
		if userNS {
			return nil
		}
		return errors.New("root jail unavailable")
	})
	if tier != pluginrt.TierNone {
		t.Fatalf("a root daemon whose tier 2 fails must not run plugins in a user namespace, got %s", tier)
	}
}

func TestTierRank(t *testing.T) {
	order := []pluginrt.Tier{pluginrt.TierSystemd, pluginrt.TierNSRoot, pluginrt.TierNSUser, pluginrt.TierNone}
	for i, tier := range order {
		if tier.Rank() != 3-i {
			t.Fatalf("%s rank %d", tier, tier.Rank())
		}
	}
}

func TestDetectIsolationProbesSystemdAndFallsThrough(t *testing.T) {
	stubIsolationHost(t)
	prevRoot, prevSys, prevSD, prevNS, prevCg := pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits
	t.Cleanup(func() {
		pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits = prevRoot, prevSys, prevSD, prevNS, prevCg
	})
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return true }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return false }
	isolationProbeSystemd = func(Exec) ([]string, error) { return nil, nil }
	prevBF := isolationBindFilterNS
	t.Cleanup(func() { isolationBindFilterNS = prevBF })
	isolationBindFilterNS = func(string) error { return nil }
	if i := detectIsolation(nil, false, false); i.Tier != pluginrt.TierSystemd {
		t.Fatalf("probe ok: %v", i)
	}
	isolationProbeSystemd = func(Exec) ([]string, error) { return nil, errors.New("Failed to connect to bus") }
	i := detectIsolation(nil, false, false)
	if i.Tier != pluginrt.TierNSRoot || !i.NoCgroup || !strings.Contains(i.Reasons, "Failed to connect to bus") {
		t.Fatalf("probe failed: %+v", i)
	}
	if got := i.String(); got != "namespaces-root (no cgroup limits)" {
		t.Fatalf("string %q", got)
	}
	isolationCgroupLimits = func() bool { return true }
	if got := detectIsolation(nil, false, false).String(); got != "namespaces-root" {
		t.Fatalf("string %q", got)
	}
}

func TestTierForceCapsSelection(t *testing.T) {
	prevRoot, prevSys, prevSD, prevNS, prevCg := pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits
	t.Cleanup(func() {
		pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits = prevRoot, prevSys, prevSD, prevNS, prevCg
	})
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return true }
	isolationProbeSystemd = func(Exec) ([]string, error) { return nil, nil }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return true }
	t.Setenv(pluginTierForceEnv, "namespaces-root")
	if i := detectIsolation(nil, false, false); i.Tier != pluginrt.TierNSRoot {
		t.Fatalf("force root: %v", i)
	}
	t.Setenv(pluginTierForceEnv, "namespaces-user")
	if i := detectIsolation(nil, false, false); i.Tier != pluginrt.TierSystemd || !strings.Contains(i.Reasons, "namespaces-user") {
		t.Fatalf("root must refuse a forced namespaces-user: %v", i)
	}
	pluginIsRoot = func() bool { return false }
	if i := detectIsolation(nil, false, false); i.Tier != pluginrt.TierNSUser {
		t.Fatalf("force user as non-root: %v", i)
	}
	isolationProbeNS = func(userNS bool) error {
		if userNS {
			return errors.New("no")
		}
		return nil
	}
	if i := detectIsolation(nil, false, false); i.Tier != pluginrt.TierNone {
		t.Fatalf("a forced tier whose probe fails must not be honoured: %v", i)
	}
	pluginIsRoot = func() bool { return true }
	t.Setenv(pluginTierForceEnv, "none")
	isolationProbeNS = func(bool) error { return nil }
	if i := detectIsolation(nil, false, false); i.Tier != pluginrt.TierSystemd {
		t.Fatalf("force none without opt-in: %v", i)
	}
	if i := detectIsolation(nil, true, false); i.Tier != pluginrt.TierNone {
		t.Fatalf("force none with opt-in: %v", i)
	}
}

func TestProbeSystemdUnitUsesTemplateProperties(t *testing.T) {
	rx := &recExec{}
	if _, err := probeSystemdUnit(rx); err != nil {
		t.Fatal(err)
	}
	if len(rx.calls) != 1 {
		t.Fatalf("calls %v", rx.calls)
	}
	c := strings.Join(rx.calls[0], " ")
	for _, want := range []string{"systemd-run", "--wait", "--collect", "-p DynamicUser=yes", "-p ProtectSystem=strict", "-p SystemCallFilter=@system-service", "trinetra-plugin-probe-"} {
		if !strings.Contains(c, want) {
			t.Fatalf("missing %q in %q", want, c)
		}
	}
	tmpl := pluginrt.RenderTemplateUnit()
	for _, p := range pluginrt.ProbeUnitProperties() {
		if !strings.Contains(tmpl, p+"\n") {
			t.Fatalf("probe property %q is not in the template", p)
		}
	}
	if strings.Contains(c, "StateDirectory") {
		t.Fatal("instance specific properties leaked into the probe")
	}
}

func TestStartRefusedWithoutIsolation(t *testing.T) {
	isolationDeps(t, false)
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierNone})
	rec, bin := pluginTestRecord(t, "#!/bin/sh\nexit 0\n")
	p, err := defaultPluginStartProc(rec, bin, "tok")
	if !errors.Is(err, pluginrt.ErrNoIsolation) || p != nil {
		t.Fatalf("proc %v err %v", p, err)
	}
}

func TestStartWeakModeWhenOptedIn(t *testing.T) {
	d := isolationDeps(t, true)
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierNone})
	aud := captureAudit(t)
	prevPrep, prevRoot := pluginPrepareRuntimeDir, pluginIsRoot
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	pluginIsRoot = func() bool { return false }
	t.Cleanup(func() { pluginPrepareRuntimeDir, pluginIsRoot = prevPrep, prevRoot })
	rec, bin := pluginTestRecord(t, "#!/bin/sh\nexit 0\n")
	p, err := defaultPluginStartProc(rec, bin, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	if len(aud.es) != 1 || !strings.Contains(aud.es[0].Action+aud.es[0].Detail, "unisolated") || aud.es[0].Plugin != "demo" {
		t.Fatalf("audit %+v", aud.es)
	}
	if got := describeIsolation(d); !strings.Contains(got, "none") || !strings.Contains(got, "opted in") {
		t.Fatalf("describe %q", got)
	}
}

func TestWeakenedTierAlerts(t *testing.T) {
	sink := &alertSink{}
	aud := captureAudit(t)
	d := &pluginDeps{stateDir: t.TempDir(), deliverAlert: sink.add}
	if err := os.MkdirAll(filepath.Join(d.stateDir, "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSRoot})
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSRoot})
	if len(sink.all()) != 0 {
		t.Fatalf("unexpected alerts %v", sink.all())
	}
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSUser, Reasons: "namespaces-root: no root"})
	as := sink.all()
	if len(as) != 1 || as[0].Key != "plugins.isolation.weakened" || as[0].Severity != SevInfo {
		t.Fatalf("alerts %+v", as)
	}
	if len(aud.es) != 1 || aud.es[0].Action != "plugin.isolation.weakened" {
		t.Fatalf("audit %+v", aud.es)
	}
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSUser})
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierSystemd})
	if len(sink.all()) != 1 {
		t.Fatalf("a repeat or an improvement alerted: %v", sink.all())
	}
}

func TestLaunchFailureNeverFallsBack(t *testing.T) {
	d := isolationDeps(t, true)
	_ = d
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierNSRoot})
	prevPrep, prevRoot := pluginPrepareRuntimeDir, pluginIsRoot
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	pluginIsRoot = func() bool { return true }
	t.Cleanup(func() { pluginPrepareRuntimeDir, pluginIsRoot = prevPrep, prevRoot })
	aud := captureAudit(t)
	rec, bin := pluginTestRecord(t, "#!/bin/sh\nexit 0\n")
	rec.SandboxUID = 0
	p, err := defaultPluginStartProc(rec, bin, "tok")
	if err == nil || p != nil || !strings.Contains(err.Error(), "sandbox uid") {
		t.Fatalf("proc %v err %v", p, err)
	}
	if len(aud.es) != 0 {
		t.Fatalf("the unisolated path ran: %+v", aud.es)
	}
}

func TestNoIsolationIsNotACrash(t *testing.T) {
	fastSupervisor(t)
	isolationDeps(t, false)
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierNone, Reasons: "namespaces-user: EPERM"})
	rec, bin := pluginTestRecord(t, "binary")
	sink := &alertSink{}
	failed := make(chan string, 4)
	d := &pluginDeps{deliverAlert: sink.add, getCfg: currentPluginDeps.getCfg}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- id + ": " + reason })
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	got := <-failed
	if !strings.Contains(got, pluginrt.ErrNoIsolation.Error()) || !strings.Contains(got, "namespaces-user: EPERM") {
		t.Fatalf("reason %q", got)
	}
	if _, restarts := sup.Running(rec.ID); restarts != 0 {
		t.Fatalf("restarts = %d", restarts)
	}
	if len(sink.all()) != 0 {
		t.Fatalf("crash-loop alert raised: %v", sink.all())
	}
	sup.Stop(rec.ID)
}

func clearIsolationForTest(t *testing.T) {
	t.Helper()
	pluginIsolation.mu.Lock()
	prev, was := pluginIsolation.info, pluginIsolation.set
	pluginIsolation.set = false
	pluginIsolation.mu.Unlock()
	t.Cleanup(func() {
		pluginIsolation.mu.Lock()
		pluginIsolation.info, pluginIsolation.set = prev, was
		pluginIsolation.mu.Unlock()
	})
}

func TestDoctorIsolationNotes(t *testing.T) {
	clearIsolationForTest(t)
	prevRoot, prevSys, prevNS, prevCg := pluginIsRoot, hasSystemd, isolationProbeNS, isolationCgroupLimits
	t.Cleanup(func() {
		pluginIsRoot, hasSystemd, isolationProbeNS, isolationCgroupLimits = prevRoot, prevSys, prevNS, prevCg
	})
	pluginIsRoot = func() bool { return false }
	hasSystemd = func() bool { return false }
	isolationProbeNS = func(bool) error { return errors.New("EPERM") }
	line, notes := doctorIsolation(nil, config.Default())
	joined := strings.Join(notes, "\n")
	if !strings.HasPrefix(line, "none") || !strings.Contains(joined, "EPERM") || !strings.Contains(joined, "run as root") || !strings.Contains(joined, "allow_unisolated") {
		t.Fatalf("%q\n%s", line, joined)
	}
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return false }
	prevABI, prevEnf := isolationLandlockABI, isolationBindEnforced
	t.Cleanup(func() { isolationLandlockABI, isolationBindEnforced = prevABI, prevEnf })
	isolationLandlockABI = func() int { return 8 }
	isolationBindEnforced = func() bool { return true }
	line, notes = doctorIsolation(nil, config.Default())
	if !strings.HasPrefix(line, "namespaces-user (no cgroup limits, no UDP bind restriction)") || !strings.Contains(strings.Join(notes, "\n"), "cgroup v2") || !strings.Contains(strings.Join(notes, "\n"), "needs a root daemon") {
		t.Fatalf("%q %v", line, notes)
	}
}

func init() {
	isolationProbeNS = func(bool) error { return errors.New("namespace probes are disabled in tests") }
	isolationProbeSystemd = func(Exec) ([]string, error) { return nil, errors.New("systemd probes are disabled in tests") }
	isolationCgroupLimits = func() bool { return false }
	isolationBindFilterNS = func(string) error { return errors.New("bind filter probes are disabled in tests") }
	isolationBindFilterSystemd = func(Exec, []string) error { return errors.New("bind filter probes are disabled in tests") }
}

func stubIsolationHost(t *testing.T) {
	t.Helper()
	prevRoot, prevSys, prevSD, prevNS, prevCg, prevPID1, prevDel := pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits, systemdIsPID1, delegatePluginCgroupFn
	t.Cleanup(func() {
		pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits, systemdIsPID1, delegatePluginCgroupFn = prevRoot, prevSys, prevSD, prevNS, prevCg, prevPID1, prevDel
	})
	prevABI, prevEnf := isolationLandlockABI, isolationBindEnforced
	t.Cleanup(func() { isolationLandlockABI, isolationBindEnforced = prevABI, prevEnf })
	isolationLandlockABI = func() int { return 8 }
	isolationBindEnforced = func() bool { return true }
	prevBPF := isolationSystemdBPF
	t.Cleanup(func() { isolationSystemdBPF = prevBPF })
	isolationSystemdBPF = func(Exec) bool { return true }
}

func TestSystemdTierSaysWhenSocketBindDenyIsNotEnforced(t *testing.T) {
	stubIsolationHost(t)
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return true }
	isolationProbeSystemd = func(Exec) ([]string, error) { return nil, nil }
	isolationSystemdBPF = func(Exec) bool { return false }
	i := detectIsolation(nil, false, false)
	if i.Tier != pluginrt.TierSystemd || !i.NoBindRestriction || i.String() != "systemd (no bind restriction)" || !strings.Contains(i.Reasons, "BPF_FRAMEWORK") {
		t.Fatalf("%q %+v", i.String(), i)
	}
	isolationSystemdBPF = func(Exec) bool { return true }
	if i := detectIsolation(nil, false, false); i.NoBindRestriction || i.String() != "systemd" {
		t.Fatalf("%q", i.String())
	}
}

func TestDelegationOnlyForRootNamespacesWithoutSystemdInit(t *testing.T) {
	stubIsolationHost(t)
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return false }
	isolationProbeNS = func(bool) error { return nil }
	limits := false
	isolationCgroupLimits = func() bool { return limits }
	delegated := 0
	delegatePluginCgroupFn = func() error { delegated++; limits = true; return nil }
	systemdIsPID1 = func() bool { return false }

	i := detectIsolation(nil, false, true)
	if delegated != 1 || i.NoCgroup {
		t.Fatalf("delegated %d, info %+v", delegated, i)
	}
	detectIsolation(nil, false, false)
	if delegated != 1 {
		t.Fatal("a fresh probe (doctor) must not change the host")
	}
	systemdIsPID1 = func() bool { return true }
	detectIsolation(nil, false, true)
	if delegated != 1 {
		t.Fatal("delegated on a host whose init is systemd")
	}
	systemdIsPID1 = func() bool { return false }
	pluginIsRoot = func() bool { return false }
	detectIsolation(nil, false, true)
	if delegated != 1 {
		t.Fatal("delegated as non-root")
	}
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return true }
	isolationProbeSystemd = func(Exec) ([]string, error) { return nil, nil }
	detectIsolation(nil, false, true)
	if delegated != 1 {
		t.Fatal("delegated for the systemd tier")
	}
}

func TestDelegationFailureIsReportedNotFatal(t *testing.T) {
	stubIsolationHost(t)
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return false }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return false }
	systemdIsPID1 = func() bool { return false }
	delegatePluginCgroupFn = func() error { return errors.New("read-only file system") }
	i := detectIsolation(nil, false, true)
	if i.Tier != pluginrt.TierNSRoot || !i.NoCgroup || !strings.Contains(i.Reasons, "read-only file system") {
		t.Fatalf("%+v", i)
	}
}

func TestLosingCgroupLimitsRaisesWeakenedAlert(t *testing.T) {
	sink := &alertSink{}
	captureAudit(t)
	d := &pluginDeps{stateDir: t.TempDir(), deliverAlert: sink.add}
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSRoot})
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSRoot})
	if len(sink.all()) != 0 {
		t.Fatalf("unexpected %v", sink.all())
	}
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSRoot, NoCgroup: true})
	as := sink.all()
	if len(as) != 1 || as[0].Key != "plugins.isolation.weakened" || !strings.Contains(as[0].Body, "cgroup") {
		t.Fatalf("alerts %+v", as)
	}
	b, err := os.ReadFile(isolationRecordPath(d.stateDir))
	if err != nil || !strings.Contains(string(b), `"no_cgroup":true`) {
		t.Fatalf("record %s %v", b, err)
	}
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSRoot, NoCgroup: true})
	recordIsolation(d, isolationInfo{Tier: pluginrt.TierNSRoot})
	if len(sink.all()) != 1 {
		t.Fatalf("repeat or recovery alerted: %v", sink.all())
	}
}

func TestUnisolatedStartFailsWhenAuditFails(t *testing.T) {
	isolationDeps(t, true)
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierNone})
	aud := captureAudit(t)
	aud.err = errors.New("disk full")
	prevPrep := pluginPrepareRuntimeDir
	pluginPrepareRuntimeDir = func(string, bool) error { t.Fatal("started despite the audit failure"); return nil }
	t.Cleanup(func() { pluginPrepareRuntimeDir = prevPrep })
	rec, bin := pluginTestRecord(t, "#!/bin/sh\nexit 0\n")
	p, err := defaultPluginStartProc(rec, bin, "tok")
	if err == nil || p != nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("proc %v err %v", p, err)
	}
}

func TestDoctorReportsCachedTierInDaemonAndLabelsFreshProbe(t *testing.T) {
	stubIsolationHost(t)
	pluginIsRoot = func() bool { return false }
	hasSystemd = func() bool { return false }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return true }
	pluginIsolation.mu.Lock()
	prev, was := pluginIsolation.info, pluginIsolation.set
	pluginIsolation.set = false
	pluginIsolation.mu.Unlock()
	t.Cleanup(func() {
		pluginIsolation.mu.Lock()
		pluginIsolation.info, pluginIsolation.set = prev, was
		pluginIsolation.mu.Unlock()
	})
	line, _ := doctorIsolation(nil, config.Default())
	if !strings.Contains(line, "fresh probe") || !strings.Contains(line, "namespaces-user") {
		t.Fatalf("CLI line %q", line)
	}
	pluginIsolation.put(isolationInfo{Tier: pluginrt.TierNSRoot, NoCgroup: true, Reasons: "systemd: unavailable"})
	line, notes := doctorIsolation(nil, config.Default())
	if strings.Contains(line, "fresh probe") || line != "namespaces-root (no cgroup limits)" {
		t.Fatalf("daemon line %q", line)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "systemd: unavailable") {
		t.Fatalf("notes %v", notes)
	}
}

type outExec struct {
	calls [][]string
	run   func(args []string) ([]byte, error)
}

func (o *outExec) Run(name string, args ...string) ([]byte, error) {
	o.calls = append(o.calls, append([]string{name}, args...))
	return o.run(args)
}

func TestSystemdProbeDropsUnknownPropertiesAndSaysSo(t *testing.T) {
	x := &outExec{run: func(args []string) ([]byte, error) {
		joined := strings.Join(args, " ")
		for _, p := range []string{"ProtectProc", "ProcSubset"} {
			if strings.Contains(joined, "-p "+p+"=") {
				return []byte("Unknown assignment: " + p + "=invisible\n"), errors.New("exit status 1")
			}
		}
		return nil, nil
	}}
	dropped, err := probeSystemdUnit(x)
	if err != nil || len(dropped) != 1 || dropped[0] != "ProtectProc" {
		t.Fatalf("dropped %v err %v", dropped, err)
	}
	if len(x.calls) != 2 || strings.Contains(strings.Join(x.calls[1], " "), "ProtectProc") {
		t.Fatalf("calls %v", x.calls)
	}

	other := &outExec{run: func([]string) ([]byte, error) { return []byte("Failed to connect to bus"), errors.New("exit status 1") }}
	if _, err := probeSystemdUnit(other); err == nil {
		t.Fatal("an unrelated failure must fail the probe")
	}
}

func TestDetectIsolationRecordsDroppedSystemdProperties(t *testing.T) {
	stubIsolationHost(t)
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return true }
	isolationProbeSystemd = func(Exec) ([]string, error) { return []string{"ProtectProc"}, nil }
	i := detectIsolation(nil, false, false)
	if i.Tier != pluginrt.TierSystemd || !strings.Contains(i.Reasons, "ProtectProc") {
		t.Fatalf("%+v", i)
	}
}

func TestSystemdProbeBoundsTheUnitRuntime(t *testing.T) {
	x := &outExec{run: func([]string) ([]byte, error) { return nil, nil }}
	if _, err := probeSystemdUnit(x); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(x.calls[0], " "), "-p RuntimeMaxSec=30") {
		t.Fatalf("no runtime bound: %v", x.calls[0])
	}
}

func TestNoIsolationReasonTellsHowToFix(t *testing.T) {
	d := isolationDeps(t, false)
	setIsolationForTest(t, isolationInfo{Tier: pluginrt.TierNone, Reasons: "namespaces-user: EPERM"})
	r := noIsolationReason(d)
	if !strings.Contains(r, "allow_unisolated") || !strings.Contains(r, "restart trinetra") || !strings.HasPrefix(r, pluginrt.ErrNoIsolation.Error()) {
		t.Fatalf("%q", r)
	}
}

func TestRootUnisolatedSpecDropsToPluginUser(t *testing.T) {
	d := isolationDeps(t, true)
	prevRoot, prevIDs := pluginIsRoot, pluginUserIDs
	t.Cleanup(func() { pluginIsRoot, pluginUserIDs = prevRoot, prevIDs })
	pluginIsRoot = func() bool { return true }
	pluginUserIDs = func() (int, int, error) { return 990, 991, nil }
	rec, bin := pluginTestRecord(t, "binary")
	tokenPath := filepath.Join(d.stateDir, "plugins", rec.ID, "token")
	spec, err := unisolatedSpec(rec, bin, filepath.Join(d.hostDir, "host.sock"), tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if spec.UID != 990 || spec.GID != 991 || spec.SupGID != 991 || spec.UserNS {
		t.Fatalf("spec %+v", spec)
	}
	if spec.BinPath != bin || spec.TokenPath != tokenPath || spec.Limits != pluginrt.DefaultLimits {
		t.Fatalf("spec %+v", spec)
	}
	runDir := filepath.Dir(pluginrt.PluginSocketPath(rec.ID))
	staged := filepath.Join(runDir, "token")
	found := false
	for _, e := range spec.Env {
		if strings.Contains(e, tokenPath) {
			t.Fatalf("the daemon's token path leaks into the plugin env: %v", spec.Env)
		}
		if strings.HasSuffix(e, "="+staged) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the plugin must read the staged token %s: %v", staged, spec.Env)
	}
	pluginUserIDs = func() (int, int, error) { return 0, 0, errors.New("no such user") }
	if _, err := unisolatedSpec(rec, bin, "/run/h/host.sock", tokenPath); err == nil {
		t.Fatal("started without the plugin user")
	}
}

func TestPluginOutputGoesThroughTheLineLogger(t *testing.T) {
	cmd := &exec.Cmd{}
	log, lines := errlogtest.New(t)
	flush, tail := wirePluginOutput(cmd, "demo", log)
	_, _ = cmd.Stdout.Write([]byte("out\n"))
	_, _ = cmd.Stderr.Write([]byte("err\n"))
	flush()
	if got := lines(); len(got) != 2 || got[0].Msg != "plugin demo: out" || got[1].Msg != "plugin demo: err" {
		t.Fatalf("lines %+v", got)
	}
	if got := tail.Tail(); got != "out\nerr" {
		t.Fatalf("tail %q", got)
	}
}

func TestUnknownPropertyRegexMatchesOnlySystemdUnknownForms(t *testing.T) {
	match := []string{
		"Unknown assignment: ProtectProc=invisible\n",
		"Failed to parse property: Unknown assignment: ProcSubset=pid.",
		"Failed to start transient service unit: Unknown property 'ProtectProc'.",
		"Cannot set property RestrictFileSystems, or unknown property.",
	}
	for _, s := range match {
		if !unknownPropertyRe.MatchString(s) {
			t.Errorf("must match: %q", s)
		}
	}
	other := []string{
		"Failed to start transient service unit: Invalid argument",
		"Failed to set property MemoryMax: Invalid argument",
		"Failed to start transient service unit: Operation not supported",
		"Failed to connect to bus: No such file or directory",
		"Failed to set property ProtectHome: not supported",
	}
	for _, s := range other {
		if unknownPropertyRe.MatchString(s) {
			t.Errorf("must not match: %q", s)
		}
	}
}

func TestSystemdProbeDoesNotDropAPropertyOnInvalidArgument(t *testing.T) {
	x := &outExec{run: func(args []string) ([]byte, error) {
		return []byte("Failed to start transient service unit: Invalid argument (ProtectProc)"), errors.New("exit status 1")
	}}
	if _, err := probeSystemdUnit(x); err == nil || len(x.calls) != 1 {
		t.Fatalf("err %v calls %d", err, len(x.calls))
	}
}

func TestUnisolatedSpecRefusesRootUser(t *testing.T) {
	d := isolationDeps(t, true)
	prev := pluginUserIDs
	t.Cleanup(func() { pluginUserIDs = prev })
	rec, bin := pluginTestRecord(t, "binary")
	tokenPath := filepath.Join(d.stateDir, "plugins", rec.ID, "token")
	for _, ids := range [][2]int{{0, 991}, {990, 0}, {0, 0}} {
		pluginUserIDs = func() (int, int, error) { return ids[0], ids[1], nil }
		if _, err := unisolatedSpec(rec, bin, "/run/h/host.sock", tokenPath); err == nil || !strings.Contains(err.Error(), "root") {
			t.Fatalf("ids %v: err %v", ids, err)
		}
	}
}

func TestMissingLandlockIsRecordedNotFatal(t *testing.T) {
	stubIsolationHost(t)
	prev := isolationLandlockABI
	t.Cleanup(func() { isolationLandlockABI = prev })
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return false }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return true }
	isolationLandlockABI = func() int { return 0 }
	i := detectIsolation(nil, false, false)
	if i.Tier != pluginrt.TierNSRoot || !strings.Contains(i.Reasons, "landlock unavailable (ABI < 2)") {
		t.Fatalf("%+v", i)
	}
	isolationLandlockABI = func() int { return 1 }
	if i := detectIsolation(nil, false, false); !strings.Contains(i.Reasons, "landlock unavailable (ABI < 2)") {
		t.Fatalf("%+v", i)
	}
	isolationLandlockABI = func() int { return 3 }
	if i := detectIsolation(nil, false, false); !strings.Contains(i.Reasons, "no bind restriction (landlock ABI < 4)") || strings.Contains(i.Reasons, "landlock unavailable") {
		t.Fatalf("%+v", i)
	}
	isolationLandlockABI = func() int { return 4 }
	isolationBindEnforced = func() bool { return true }
	if i := detectIsolation(nil, false, false); strings.Contains(i.Reasons, "landlock") {
		t.Fatalf("%+v", i)
	}
	pluginIsRoot = func() bool { return false }
	isolationLandlockABI = func() int { return 0 }
	if i := detectIsolation(nil, false, false); i.Tier != pluginrt.TierNSUser || !strings.Contains(i.Reasons, "landlock") {
		t.Fatalf("%+v", i)
	}
}

func TestTierLineSaysWhenBindRestrictionIsNotInForce(t *testing.T) {
	stubIsolationHost(t)
	prevABI, prevEnf := isolationLandlockABI, isolationBindEnforced
	t.Cleanup(func() { isolationLandlockABI, isolationBindEnforced = prevABI, prevEnf })
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return false }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return true }
	for _, c := range []struct {
		abi      int
		enforced bool
		want     bool
	}{{0, false, true}, {3, false, true}, {8, false, true}, {8, true, false}} {
		isolationLandlockABI = func() int { return c.abi }
		isolationBindEnforced = func() bool { return c.enforced }
		i := detectIsolation(nil, false, false)
		if got := strings.Contains(i.String(), "no bind restriction"); got != c.want {
			t.Errorf("abi %d enforced %v: tier line %q", c.abi, c.enforced, i.String())
		}
	}
	isolationLandlockABI = func() int { return 8 }
	isolationBindEnforced = func() bool { return false }
	if i := detectIsolation(nil, false, false); !strings.Contains(i.Reasons, "not enforced") {
		t.Fatalf("reasons must say why: %q", i.Reasons)
	}
	if got := (isolationInfo{Tier: pluginrt.TierNSRoot, NoCgroup: true, NoBindRestriction: true}).String(); got != "namespaces-root (no cgroup limits, no bind restriction)" {
		t.Fatalf("%q", got)
	}
}

func TestRootDaemonNeverPicksUserNamespaceTier(t *testing.T) {
	var asked []bool
	tier, _ := selectTier(true, false, func(userNS bool) error { asked = append(asked, userNS); return errors.New("no") })
	if tier != pluginrt.TierNone {
		t.Fatalf("tier %s", tier)
	}
	for _, u := range asked {
		if u {
			t.Fatal("a root daemon probed the user-namespace tier")
		}
	}
}

func TestUserNSProbeFailureUnderAppArmorPointsAtApparmorInstall(t *testing.T) {
	prev := apparmorRestrictsUserNS
	t.Cleanup(func() { apparmorRestrictsUserNS = prev })
	probe := func(bool) error { return errors.New("operation not permitted") }
	apparmorRestrictsUserNS = func() bool { return true }
	_, why := selectTier(false, false, probe)
	if !strings.Contains(why, "sudo trinetra apparmor-install") {
		t.Fatalf("%q", why)
	}
	apparmorRestrictsUserNS = func() bool { return false }
	_, why = selectTier(false, false, probe)
	if strings.Contains(why, "apparmor-install") {
		t.Fatalf("%q", why)
	}
}

func TestSystemdBPFProbeFailsClosed(t *testing.T) {
	for out, want := range map[string]bool{"systemd 255\n+PAM +BPF_FRAMEWORK -XKB": true, "systemd 255\n+PAM -BPF_FRAMEWORK -XKB": false} {
		o := out
		x := fakeExec{fn: func(string, ...string) ([]byte, error) { return []byte(o), nil }}
		if got := systemdHasBPFFramework(x); got != want {
			t.Errorf("%q: %v", o, got)
		}
	}
	x := fakeExec{fn: func(string, ...string) ([]byte, error) { return nil, errors.New("no systemctl") }}
	if systemdHasBPFFramework(x) {
		t.Error("an erroring systemctl must not be assumed to enforce")
	}
}

func TestCgroupHintOnSystemdHost(t *testing.T) {
	prev := systemdIsPID1
	t.Cleanup(func() { systemdIsPID1 = prev })
	info := isolationInfo{Tier: pluginrt.TierNSRoot, NoCgroup: true}
	systemdIsPID1 = func() bool { return true }
	if h := cgroupHint(info); h == hintDelegateCgroup || !strings.Contains(h, "systemd tier") {
		t.Fatalf("%q", h)
	}
	systemdIsPID1 = func() bool { return false }
	if h := cgroupHint(info); h != hintDelegateCgroup {
		t.Fatalf("%q", h)
	}
	systemdIsPID1 = func() bool { return true }
	if h := cgroupHint(isolationInfo{Tier: pluginrt.TierNSUser, NoCgroup: true}); h != hintDelegateCgroup {
		t.Fatalf("%q", h)
	}
}
