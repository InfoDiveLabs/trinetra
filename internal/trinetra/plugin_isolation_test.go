package trinetra

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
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
	mu sync.Mutex
	es []plugin.AuditEntry
}

func (a *auditSink) add(e plugin.AuditEntry) { a.mu.Lock(); a.es = append(a.es, e); a.mu.Unlock() }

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
	tier, why = selectTier(true, false, func(bool) error { return errors.New("no userns") })
	if tier != pluginrt.TierNone || !strings.Contains(why, "systemd") || !strings.Contains(why, "namespaces-root: no userns") {
		t.Fatalf("tier %s reason %q", tier, why)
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
	prevRoot, prevSys, prevSD, prevNS, prevCg := pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits
	t.Cleanup(func() {
		pluginIsRoot, hasSystemd, isolationProbeSystemd, isolationProbeNS, isolationCgroupLimits = prevRoot, prevSys, prevSD, prevNS, prevCg
	})
	pluginIsRoot = func() bool { return true }
	hasSystemd = func() bool { return true }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return false }
	isolationProbeSystemd = func(Exec) error { return nil }
	if i := detectIsolation(nil, false); i.Tier != pluginrt.TierSystemd {
		t.Fatalf("probe ok: %v", i)
	}
	isolationProbeSystemd = func(Exec) error { return errors.New("Failed to connect to bus") }
	i := detectIsolation(nil, false)
	if i.Tier != pluginrt.TierNSRoot || !i.NoCgroup || !strings.Contains(i.Reasons, "Failed to connect to bus") {
		t.Fatalf("probe failed: %+v", i)
	}
	if got := i.String(); got != "namespaces-root (no cgroup limits)" {
		t.Fatalf("string %q", got)
	}
	isolationCgroupLimits = func() bool { return true }
	if got := detectIsolation(nil, false).String(); got != "namespaces-root" {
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
	isolationProbeSystemd = func(Exec) error { return nil }
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return true }
	t.Setenv(pluginTierForceEnv, "namespaces-root")
	if i := detectIsolation(nil, false); i.Tier != pluginrt.TierNSRoot {
		t.Fatalf("force root: %v", i)
	}
	t.Setenv(pluginTierForceEnv, "namespaces-user")
	if i := detectIsolation(nil, false); i.Tier != pluginrt.TierNSUser {
		t.Fatalf("force user: %v", i)
	}
	isolationProbeNS = func(userNS bool) error {
		if userNS {
			return errors.New("no")
		}
		return nil
	}
	if i := detectIsolation(nil, false); i.Tier != pluginrt.TierNone {
		t.Fatalf("a forced tier whose probe fails must not be honoured: %v", i)
	}
	t.Setenv(pluginTierForceEnv, "none")
	isolationProbeNS = func(bool) error { return nil }
	if i := detectIsolation(nil, false); i.Tier != pluginrt.TierSystemd {
		t.Fatalf("force none without opt-in: %v", i)
	}
	if i := detectIsolation(nil, true); i.Tier != pluginrt.TierNone {
		t.Fatalf("force none with opt-in: %v", i)
	}
}

func TestProbeSystemdUnitUsesTemplateProperties(t *testing.T) {
	rx := &recExec{}
	if err := probeSystemdUnit(rx); err != nil {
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
	prevPrep := pluginPrepareRuntimeDir
	pluginPrepareRuntimeDir = func(string, bool) error { return nil }
	t.Cleanup(func() { pluginPrepareRuntimeDir = prevPrep })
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
	sup := newPluginSupervisor(d, func(id, reason string) { failed <- id + ": " + reason })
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

func TestDoctorIsolationNotes(t *testing.T) {
	prevRoot, prevSys, prevNS, prevCg := pluginIsRoot, hasSystemd, isolationProbeNS, isolationCgroupLimits
	t.Cleanup(func() {
		pluginIsRoot, hasSystemd, isolationProbeNS, isolationCgroupLimits = prevRoot, prevSys, prevNS, prevCg
	})
	pluginIsRoot = func() bool { return false }
	hasSystemd = func() bool { return false }
	isolationProbeNS = func(bool) error { return errors.New("EPERM") }
	line, notes := doctorIsolation(nil, config.Default())
	joined := strings.Join(notes, "\n")
	if line != "none" || !strings.Contains(joined, "EPERM") || !strings.Contains(joined, "run as root") || !strings.Contains(joined, "allow_unisolated") {
		t.Fatalf("%q\n%s", line, joined)
	}
	isolationProbeNS = func(bool) error { return nil }
	isolationCgroupLimits = func() bool { return false }
	line, notes = doctorIsolation(nil, config.Default())
	if line != "namespaces-user (no cgroup limits)" || !strings.Contains(strings.Join(notes, "\n"), "sudo trinetra install") {
		t.Fatalf("%q %v", line, notes)
	}
}

func init() {
	isolationProbeNS = func(bool) error { return errors.New("namespace probes are disabled in tests") }
	isolationProbeSystemd = func(Exec) error { return errors.New("systemd probes are disabled in tests") }
	isolationCgroupLimits = func() bool { return false }
}
