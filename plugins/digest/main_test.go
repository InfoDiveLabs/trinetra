package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var perms = []manifest.Permission{manifest.PermMetricsRead, manifest.PermAlertsRead, manifest.PermNotifySend, manifest.PermFleetRead}

func TestManifestValid(t *testing.T) {
	raw, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.Abs(".")
	if err := regtool.Check(dir); err != nil {
		t.Fatalf("regtool.Check: %v", err)
	}
	loose := strings.Replace(string(raw), `"binaries": []`,
		`"binaries": [{"os":"linux","arch":"amd64","sha256":"`+strings.Repeat("a", 64)+`","size":1}]`, 1)
	m, err := manifest.Decode([]byte(loose))
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if m.ID != "digest" || m.HostAPI != "^1.1" {
		t.Fatalf("id %q host_api %q", m.ID, m.HostAPI)
	}
	want := map[manifest.Permission]bool{}
	for _, p := range perms {
		want[p] = true
	}
	if len(m.Permissions) != len(want) {
		t.Fatalf("permissions = %v", m.Permissions)
	}
	for _, p := range m.Permissions {
		if !want[p] {
			t.Fatalf("unexpected permission %q", p)
		}
	}
	for _, s := range []struct {
		slot manifest.Slot
		id   string
	}{{manifest.SlotSettingsForm, "settings"}, {manifest.SlotNavPage, "report"}} {
		if _, ok := m.SlotDecl(s.slot, s.id); !ok {
			t.Errorf("slot %s/%s missing", s.slot, s.id)
		}
	}
	act, ok := m.ActionDecl("send-now")
	if !ok || !act.Mutating || act.MinRole != manifest.RoleAdmin || act.Permission != manifest.PermNotifySend {
		t.Errorf("send-now = %+v", act)
	}
	if errs := manifest.ValidateValues(m.ConfigSchema, map[string]json.RawMessage{
		"schedule": json.RawMessage(`"daily"`), "at": json.RawMessage(`"07:30"`),
		"weekday": json.RawMessage(`"Fri"`), "timezone": json.RawMessage(`"Europe/Berlin"`),
	}); len(errs) != 0 {
		t.Fatalf("sample config invalid: %v", errs)
	}
}

func TestValidateConfig(t *testing.T) {
	cfg := func(raw string) pluginsdk.Config {
		var v map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatal(err)
		}
		return pluginsdk.Config{Values: v}
	}
	if errs := validateConfig(cfg(`{}`)); len(errs) != 0 {
		t.Errorf("defaults rejected: %v", errs)
	}
	errs := validateConfig(cfg(`{"at":"25:00","weekday":"Funday","timezone":"Mars/Base"}`))
	for _, k := range []string{"at", "weekday", "timezone"} {
		if errs[k] == "" {
			t.Errorf("no error for %s: %v", k, errs)
		}
	}
}

type env struct {
	t   *testing.T
	h   *pluginsdktest.FakeHost
	a   *app
	now atomic.Int64
}

func newEnv(t *testing.T, dir string, now time.Time, cfg map[string]any) *env {
	t.Helper()
	e := &env{t: t}
	e.a = newApp(dir)
	e.a.manual = true
	e.now.Store(now.Unix())
	e.a.now = func() time.Time { return time.Unix(e.now.Load(), 0).UTC() }
	e.h = pluginsdktest.New(t, "digest", perms, cfg)
	e.h.Start(e.a.p)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		e.a.mu.Lock()
		ok := e.a.loaded
		e.a.mu.Unlock()
		if ok {
			return e
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("config never applied")
	return nil
}

func (e *env) at(tm time.Time) { e.now.Store(tm.Unix()) }

func (e *env) writeState(lastSent time.Time) {
	raw, _ := json.Marshal(state{LastSent: lastSent.Unix()})
	if err := os.WriteFile(filepath.Join(e.a.dir, "state.json"), raw, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

var weeklyTue = map[string]any{"schedule": "weekly", "weekday": "Tue", "at": "09:00", "timezone": "UTC"}

func stateDir(t *testing.T, lastSent time.Time) string {
	t.Helper()
	dir := t.TempDir()
	raw, _ := json.Marshal(state{LastSent: lastSent.Unix()})
	if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

var tue = time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

func TestEndToEndSendsOnceAndSurvivesRestart(t *testing.T) {
	dir := stateDir(t, tue.AddDate(0, 0, -7))
	e := newEnv(t, dir, tue.Add(5*time.Minute), weeklyTue)
	s := tue.Add(-7 * 24 * time.Hour).Unix()
	e.h.SetAlertHistory([]protocol.AlertRecord{
		{Key: "cpu", Severity: "warning", Kind: "fire", Time: s + 10*3600},
		{Key: "cpu", Severity: "warning", Kind: "recover", Time: s + 11*3600},
		{Key: "docker:db", Severity: "critical", Kind: "fire", Time: s + 20*3600},
		{Key: "docker:db", Severity: "critical", Kind: "recover", Time: s + 26*3600},
	})
	e.h.SetFleetNodes([]protocol.NodeSummary{{ID: "n1", Name: "box", Self: true}})
	e.h.SetSnapshot(protocol.DashboardView{Disks: []protocol.DiskView{{Mount: "/"}}})
	e.h.SetSeries("disk:/", []protocol.SeriesPoint{{TS: s, Avg: 50}, {TS: s + 3600, Avg: 52}, {TS: s + 7200, Avg: 55}})

	e.a.tick()
	got := e.h.Notified()
	if len(got) != 1 {
		t.Fatalf("notified %d times", len(got))
	}
	n := got[0]
	if n.Severity != "info" || !strings.Contains(n.Title, "8 Dec 2026") || len(n.Body) > MaxReport {
		t.Errorf("notify = %+v", n)
	}
	for _, want := range []string{"weekly report", "This host: 96.43%", "Alerts fired: 2 (1 critical, 1 warning)", "Longest incident: docker:db", "/: 50.0% to 55.0% (+5.0 points)", "db: 1 down event"} {
		if !strings.Contains(n.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, n.Body)
		}
	}

	e.a.tick()
	e.at(tue.Add(time.Hour))
	e.a.tick()
	if n := len(e.h.Notified()); n != 1 {
		t.Fatalf("double send: %d", n)
	}

	e2 := newEnv(t, dir, tue.Add(2*time.Hour), weeklyTue)
	e2.a.tick()
	if n := len(e2.h.Notified()); n != 0 {
		t.Fatalf("restart re-sent a report that was already sent: %d", n)
	}
	if w := e2.a.page(); !strings.Contains(w[len(w)-2].Text.Text, "weekly report") {
		t.Errorf("last report lost across a restart: %+v", w)
	}
}

func TestYoungHostAvailabilityStartsAtFirstData(t *testing.T) {
	dir := stateDir(t, tue.AddDate(0, 0, -7))
	now := tue.Add(5 * time.Minute)
	e := newEnv(t, dir, now, weeklyTue)
	first := now.Add(-4 * time.Hour).Unix()
	e.h.SetSeries("cpu", []protocol.SeriesPoint{{TS: first, Avg: 5}, {TS: first + 60, Avg: 6}})
	e.h.SetAlertHistory([]protocol.AlertRecord{
		{Key: "disk:/", Severity: "critical", Kind: "fire", Time: first + 3600},
		{Key: "disk:/", Severity: "critical", Kind: "recover", Time: first + 7200},
	})
	e.a.tick()
	got := e.h.Notified()
	if len(got) != 1 {
		t.Fatalf("notified %d times", len(got))
	}
	for _, want := range []string{"Availability since 8 Dec 05:05 UTC", "This host: 75.00%"} {
		if !strings.Contains(got[0].Body, want) {
			t.Errorf("body lacks %q:\n%s", want, got[0].Body)
		}
	}
}

func TestOldHostAvailabilityIsNotClamped(t *testing.T) {
	dir := stateDir(t, tue.AddDate(0, 0, -7))
	now := tue.Add(5 * time.Minute)
	e := newEnv(t, dir, now, weeklyTue)
	first := now.Add(-7 * 24 * time.Hour).Unix()
	e.h.SetSeries("cpu", []protocol.SeriesPoint{{TS: first, Avg: 5}, {TS: first + 60, Avg: 6}})
	e.a.tick()
	got := e.h.Notified()
	if len(got) != 1 || strings.Contains(got[0].Body, "since") {
		t.Fatalf("notified %+v", got)
	}
}

func TestRestartSendsARunMissedByUnderSixHours(t *testing.T) {
	dir := stateDir(t, tue.AddDate(0, 0, -7))
	e := newEnv(t, dir, tue.Add(5*time.Hour+59*time.Minute), weeklyTue)
	e.a.tick()
	if n := len(e.h.Notified()); n != 1 {
		t.Fatalf("missed by 5h59m: %d sends", n)
	}
}

func TestRestartSkipsARunMissedBySixHours(t *testing.T) {
	dir := stateDir(t, tue.AddDate(0, 0, -7))
	e := newEnv(t, dir, tue.Add(6*time.Hour), weeklyTue)
	e.a.tick()
	if n := len(e.h.Notified()); n != 0 {
		t.Fatalf("missed by 6h: %d sends", n)
	}
	e.at(tue.AddDate(0, 0, 7).Add(time.Minute))
	e.a.tick()
	if n := len(e.h.Notified()); n != 1 {
		t.Fatalf("next week's run: %d sends", n)
	}
}

func TestFreshInstallWaitsForTheNextRun(t *testing.T) {
	e := newEnv(t, t.TempDir(), tue.Add(time.Hour), weeklyTue)
	e.a.tick()
	if n := len(e.h.Notified()); n != 0 {
		t.Fatalf("fresh install sent immediately: %d", n)
	}
	e.at(tue.AddDate(0, 0, 7).Add(time.Minute))
	e.a.tick()
	if n := len(e.h.Notified()); n != 1 {
		t.Fatalf("scheduled run: %d", n)
	}
}

func TestSendNowRespectsRateLimitAndShowsTheError(t *testing.T) {
	e := newEnv(t, stateDir(t, tue), tue.Add(time.Hour), weeklyTue)
	e.a.notify = func(string, string, string) error { return errors.New("notify rate limit: 6 per hour") }
	res, err := e.h.Invoke(protocol.ActionRequest{Action: "send-now"})
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || !strings.Contains(res.Message, "notify rate limit: 6 per hour") {
		t.Fatalf("result = %+v", res)
	}
	var shown bool
	for _, w := range e.a.page() {
		if w.Text != nil && strings.Contains(w.Text.Text, "rate limit") {
			shown = true
		}
	}
	if !shown {
		t.Error("page does not show the failure")
	}
	if st := e.h.Status(); st.State != "degraded" {
		t.Errorf("status = %+v", st)
	}
}

func TestSendNowDeliversAndLeavesTheScheduleAlone(t *testing.T) {
	e := newEnv(t, stateDir(t, tue.AddDate(0, 0, -7)), tue.Add(-24*time.Hour), weeklyTue)
	res, err := e.h.Invoke(protocol.ActionRequest{Action: "send-now"})
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	if n := len(e.h.Notified()); n != 1 {
		t.Fatalf("notified %d", n)
	}
	e.at(tue.Add(time.Minute))
	e.a.tick()
	if n := len(e.h.Notified()); n != 2 {
		t.Fatalf("a manual send must not stand in for the scheduled one: %d", n)
	}
}

func TestFailedScheduledSendRetriesAfterTenMinutes(t *testing.T) {
	e := newEnv(t, stateDir(t, tue.AddDate(0, 0, -7)), tue.Add(time.Minute), weeklyTue)
	calls := 0
	e.a.notify = func(string, string, string) error { calls++; return errors.New("boom") }
	e.a.tick()
	e.at(tue.Add(5 * time.Minute))
	e.a.tick()
	if calls != 1 {
		t.Fatalf("retried too soon: %d calls", calls)
	}
	e.at(tue.Add(12 * time.Minute))
	e.a.tick()
	if calls != 2 {
		t.Fatalf("no retry after 10 minutes: %d calls", calls)
	}
	e.a.notify = e.a.p.Notify
	e.at(tue.Add(25 * time.Minute))
	e.a.tick()
	if n := len(e.h.Notified()); n != 1 {
		t.Fatalf("recovered send: %d", n)
	}
	e.at(tue.Add(40 * time.Minute))
	e.a.tick()
	if n := len(e.h.Notified()); n != 1 {
		t.Fatalf("sent again after success: %d", n)
	}
}

func TestBadSettingsKeepTheOldScheduleAndReportDegraded(t *testing.T) {
	e := newEnv(t, t.TempDir(), tue, weeklyTue)
	e.h.SetConfig(map[string]any{"schedule": "daily", "at": "99:99", "timezone": "UTC"})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && e.h.Status().State != "degraded" {
		time.Sleep(10 * time.Millisecond)
	}
	if st := e.h.Status(); st.State != "degraded" || !strings.Contains(st.Message, "at") {
		t.Fatalf("status = %+v", st)
	}
	e.a.mu.Lock()
	weekly := e.a.sched.Weekly
	e.a.mu.Unlock()
	if !weekly {
		t.Error("an invalid save replaced the schedule")
	}
}

func TestPageBeforeAnyReport(t *testing.T) {
	e := newEnv(t, t.TempDir(), tue, weeklyTue)
	w := e.a.page()
	if w[len(w)-1].Action == nil || w[len(w)-1].Action.Action != "send-now" {
		t.Errorf("no send-now button: %+v", w)
	}
	if !strings.Contains(w[len(w)-2].Text.Text, "No report has been sent yet") {
		t.Errorf("page = %+v", w)
	}
}
