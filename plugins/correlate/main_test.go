package main

import (
	"fmt"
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

var perms = []manifest.Permission{manifest.PermAlertsRead, manifest.PermMetricsRead, manifest.PermDockerRead, manifest.PermNotifySend}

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
	if m.ID != "correlate" || len(m.Permissions) != len(perms) {
		t.Fatalf("manifest = %s %v", m.ID, m.Permissions)
	}
	want := map[manifest.Permission]bool{}
	for _, p := range perms {
		want[p] = true
	}
	for _, p := range m.Permissions {
		if !want[p] {
			t.Fatalf("unexpected permission %q", p)
		}
	}
	if m.HostAPI != "^1.1" {
		t.Errorf("host_api %q", m.HostAPI)
	}
	vals := manifest.WithDefaults(m.ConfigSchema, nil)
	if string(vals["notify"]) != "false" {
		t.Errorf("notify default %q", vals["notify"])
	}
	if _, ok := m.SlotDecl(manifest.SlotNavPage, "reports"); !ok {
		t.Error("nav.page/reports missing")
	}
}

type env struct {
	t   *testing.T
	h   *pluginsdktest.FakeHost
	a   *app
	now atomic.Int64
}

func newEnv(t *testing.T) *env { return newEnvCfg(t, map[string]any{}) }

func newEnvCfg(t *testing.T, cfg map[string]any) *env {
	t.Helper()
	e := &env{t: t}
	e.a = newApp(t.TempDir())
	e.h = pluginsdktest.New(t, "correlate", perms, cfg)
	e.a.now = func() time.Time { return time.Unix(e.now.Load(), 0) }
	e.now.Store(fire)
	e.h.Start(e.a.p)
	return e
}

func (e *env) alert(key string, at int64) pluginsdk.AlertRecord {
	return pluginsdk.AlertRecord{Key: key, Severity: "warning", Time: at, Title: key}
}

func TestReportRanksTheSpikingSeries(t *testing.T) {
	e := newEnv(t)
	e.h.SetContainers([]pluginsdk.ContainerView{{Name: "db", State: "running"}})
	e.h.SetSeries("cpu", series(1, 20, 4, fire-120, 60))
	e.h.SetSeries("mem", series(2, 50, 4, 0, 0))
	e.h.SetSeries("load1", series(3, 1, 0.2, 0, 0))
	e.h.SetSeries("docker:db:cpu", series(4, 5, 1, fire-60, 40))

	e.h.SetActiveAlerts(nil)
	e.a.poll()
	e.h.SetActiveAlerts([]pluginsdk.AlertRecord{e.alert("cpu", fire)})
	e.h.SetContainers([]pluginsdk.ContainerView{{Name: "db", State: "exited"}})
	e.now.Store(fire + 10)
	e.a.poll()
	if n := len(e.a.reports.All()); n != 0 {
		t.Fatalf("report built before the 5 minutes after the alert: %d", n)
	}
	e.h.SetContainers([]pluginsdk.ContainerView{{Name: "db", State: "running"}})
	e.now.Store(fire + 40)
	e.a.poll()
	e.now.Store(fire + afterSec + 1)
	e.a.poll()

	got := e.a.reports.All()
	if len(got) != 1 {
		t.Fatalf("reports = %d", len(got))
	}
	r := got[0]
	if r.Key != "cpu" || r.Fired != fire || len(r.Movers) != 2 || r.Movers[0].Metric != "docker:db:cpu" || r.Movers[1].Metric != "cpu" {
		t.Fatalf("report = %+v", r)
	}
	if len(r.Events) != 2 || r.Events[0].What != "state running to exited" || !strings.HasPrefix(r.Events[1].What, "started again") {
		t.Fatalf("events = %+v", r.Events)
	}
	if st := e.h.Status(); st.State != "ok" {
		t.Errorf("status = %+v", st)
	}

	res, err := e.h.Render("reports", protocol.SlotContext{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Widgets) != 3 || res.Widgets[0].Kind != protocol.WidgetTable || res.Widgets[1].Kind != protocol.WidgetTimeseries || res.Widgets[2].Kind != protocol.WidgetTable {
		t.Fatalf("widgets = %+v", res.Widgets)
	}
	if s := res.Widgets[1].Timeseries.Series; len(s) != 2 || s[0].Metric != "docker:db:cpu" {
		t.Fatalf("chart series = %+v", s)
	}
}

func TestExistingAlertsAndRestartsDoNotReport(t *testing.T) {
	dir := t.TempDir()
	e := newEnv(t)
	e.a.reports, _ = OpenReports(dir)
	e.h.SetActiveAlerts([]pluginsdk.AlertRecord{e.alert("old", fire-3600)})
	e.a.poll()
	e.now.Store(fire + 1000)
	e.a.poll()
	if len(e.a.reports.All()) != 0 || len(e.a.pending) != 0 {
		t.Fatalf("alert present at start produced work: %d reports %d pending", len(e.a.reports.All()), len(e.a.pending))
	}

	e.a.reports.Add(Report{Key: "again", Fired: fire})
	e.h.SetActiveAlerts([]pluginsdk.AlertRecord{e.alert("again", fire)})
	e.a.poll()
	if len(e.a.pending) != 0 {
		t.Fatal("alert with a stored report was queued again")
	}
}

func TestAtMostTwoReportsPerMinute(t *testing.T) {
	e := newEnv(t)
	e.a.poll()
	var al []pluginsdk.AlertRecord
	for i := 0; i < 5; i++ {
		al = append(al, e.alert(fmt.Sprintf("a%d", i), fire))
	}
	e.h.SetActiveAlerts(al)
	e.now.Store(fire + 5)
	e.a.poll()
	e.now.Store(fire + 400)
	e.a.poll()
	if n := len(e.a.reports.All()); n != 2 {
		t.Fatalf("reports after first minute = %d, want 2", n)
	}
	e.now.Store(fire + 430)
	e.a.poll()
	if n := len(e.a.reports.All()); n != 2 {
		t.Fatalf("reports at +30s = %d, want 2", n)
	}
	e.now.Store(fire + 461)
	e.a.poll()
	if n := len(e.a.reports.All()); n != 4 {
		t.Fatalf("reports after second minute = %d, want 4", n)
	}
	if len(e.a.pending) != 1 {
		t.Fatalf("pending = %d", len(e.a.pending))
	}
}

func TestSeriesPerReportBounded(t *testing.T) {
	e := newEnv(t)
	var cs []pluginsdk.ContainerView
	for i := 0; i < 100; i++ {
		cs = append(cs, pluginsdk.ContainerView{Name: fmt.Sprintf("c%03d", i), State: "running"})
	}
	e.h.SetContainers(cs)
	e.a.poll()
	e.h.SetActiveAlerts([]pluginsdk.AlertRecord{e.alert("x", fire)})
	e.now.Store(fire + 5)
	e.a.poll()
	e.now.Store(fire + 400)
	e.a.poll()
	got := e.a.reports.All()
	if len(got) != 1 || got[0].Examined != maxSeries || got[0].Skipped != 6+200-maxSeries {
		t.Fatalf("report = %+v", got)
	}
}

func TestKeepsLastFiftyReportsAndSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenReports(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		if err := s.Add(Report{Key: fmt.Sprint(i), Fired: int64(i)}); err != nil {
			t.Fatal(err)
		}
	}
	s2, err := OpenReports(dir)
	if err != nil {
		t.Fatal(err)
	}
	all := s2.All()
	if len(all) != maxReports || all[0].Key != "59" || all[len(all)-1].Key != "10" {
		t.Fatalf("kept %d, first %s last %s", len(all), all[0].Key, all[len(all)-1].Key)
	}
}

func TestGarbageReportsFileIsReportedNotFatal(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{"", "{not json", "[1,2,3]", "\x00\xff"} {
		os.WriteFile(filepath.Join(dir, reportsFile), []byte(content), 0o600)
		s, err := OpenReports(dir)
		if err == nil || s == nil || len(s.All()) != 0 {
			t.Errorf("content %q: err=%v", content, err)
		}
	}
	a := newApp(dir)
	h := pluginsdktest.New(t, "correlate", perms, map[string]any{})
	h.Start(a.p)
	a.poll()
	if st := h.Status(); st.State != "degraded" || !strings.Contains(st.Message, "reports file ignored") {
		t.Fatalf("status = %+v", st)
	}
	if err := a.reports.Add(Report{Key: "k"}); err != nil {
		t.Fatalf("store did not recover: %v", err)
	}
}

func TestEmptyPageHint(t *testing.T) {
	e := newEnv(t)
	res, err := e.h.Render("reports", protocol.SlotContext{})
	if err != nil || len(res.Widgets) != 1 || res.Widgets[0].Kind != protocol.WidgetText {
		t.Fatalf("widgets = %+v err=%v", res.Widgets, err)
	}
}

func (e *env) fireAndBuild(alerts ...pluginsdk.AlertRecord) {
	e.a.poll()
	e.h.SetActiveAlerts(alerts)
	e.now.Store(fire + 5)
	e.a.poll()
}

func notifyEnv(t *testing.T) *env {
	e := newEnvCfg(t, map[string]any{"notify": true})
	e.h.SetContainers([]pluginsdk.ContainerView{{Name: "db", State: "running"}})
	e.h.SetSeries("cpu", series(1, 20, 4, fire-120, 60))
	e.h.SetSeries("docker:db:cpu", series(4, 5, 1, fire-60, 40))
	return e
}

func TestNotifyOffByDefault(t *testing.T) {
	e := newEnv(t)
	e.h.SetSeries("cpu", series(1, 20, 4, fire-120, 60))
	e.fireAndBuild(e.alert("cpu", fire))
	e.now.Store(fire + afterSec + 1)
	e.a.poll()
	if len(e.a.reports.All()) != 1 || len(e.h.Notified()) != 0 {
		t.Fatalf("reports %d notified %v", len(e.a.reports.All()), e.h.Notified())
	}
}

func TestNotifySendsSummary(t *testing.T) {
	e := notifyEnv(t)
	al := e.alert("cpu", fire)
	al.Title = "CPU high"
	al.Severity = "critical"
	e.fireAndBuild(al)
	e.h.SetContainers([]pluginsdk.ContainerView{{Name: "db", State: "exited"}})
	e.now.Store(fire + 40)
	e.a.poll()
	e.now.Store(fire + afterSec + 1)
	e.a.poll()
	got := e.h.Notified()
	if len(got) != 1 {
		t.Fatalf("notified %d", len(got))
	}
	n := got[0]
	if n.Title != "What changed: CPU high" || n.Severity != "critical" {
		t.Fatalf("%+v", n)
	}
	for _, want := range []string{"docker:db:cpu", "cpu", "db: state running to exited", "Correlate"} {
		if !strings.Contains(n.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, n.Body)
		}
	}
}

func TestNotifyCoalescesWithinAMinute(t *testing.T) {
	e := notifyEnv(t)
	a, b := e.alert("cpu", fire), e.alert("mem", fire)
	a.Severity, b.Severity = "info", "critical"
	e.fireAndBuild(a, b)
	e.now.Store(fire + afterSec + 1)
	e.a.poll()
	got := e.h.Notified()
	if len(got) != 1 || got[0].Severity != "critical" || !strings.Contains(got[0].Title, "2 alerts") || !strings.Contains(got[0].Body, "cpu") || !strings.Contains(got[0].Body, "mem") {
		t.Fatalf("notified %+v", got)
	}
	if len(e.a.reports.All()) != 2 {
		t.Fatalf("reports %d", len(e.a.reports.All()))
	}
}

func TestNotifyHoldsSecondReportForAMinute(t *testing.T) {
	e := notifyEnv(t)
	e.fireAndBuild(e.alert("cpu", fire), e.alert("mem", fire+20))
	e.now.Store(fire + afterSec + 1)
	e.a.poll()
	e.now.Store(fire + afterSec + 31)
	e.a.poll()
	if len(e.a.reports.All()) != 2 || len(e.h.Notified()) != 1 {
		t.Fatalf("reports %d notified %d", len(e.a.reports.All()), len(e.h.Notified()))
	}
	e.now.Store(fire + afterSec + 62)
	e.a.poll()
	got := e.h.Notified()
	if len(got) != 2 || got[1].Title != "What changed: mem" {
		t.Fatalf("notified %+v", got)
	}
}

func TestNotifyRateLimitErrorIsStatusNotFailure(t *testing.T) {
	e := notifyEnv(t)
	fail := true
	e.a.send = func(title, body, sev string) error {
		if fail {
			return fmt.Errorf("notify rate limit: 6 per hour")
		}
		return e.a.p.Notify(title, body, sev)
	}
	e.fireAndBuild(e.alert("cpu", fire), e.alert("mem", fire+20))
	e.now.Store(fire + afterSec + 1)
	e.a.poll()
	if len(e.a.reports.All()) != 1 {
		t.Fatalf("report lost on notify failure: %d", len(e.a.reports.All()))
	}
	if st := e.h.Status(); st.State != "degraded" || !strings.Contains(st.Message, "notify rate limit") {
		t.Fatalf("status %+v", st)
	}
	fail = false
	e.now.Store(fire + afterSec + 100)
	e.a.poll()
	if len(e.a.reports.All()) != 2 || len(e.h.Notified()) != 1 {
		t.Fatalf("reports %d notified %d", len(e.a.reports.All()), len(e.h.Notified()))
	}
	if st := e.h.Status(); st.State != "ok" {
		t.Fatalf("status did not recover: %+v", st)
	}
}

func TestNotifyStaysUnderHourlyLimit(t *testing.T) {
	e := notifyEnv(t)
	sent := 0
	e.a.send = func(title, body, sev string) error { sent++; return nil }
	e.a.poll()
	for i := 0; i < 10; i++ {
		at := fire + int64(i)*120
		e.h.SetActiveAlerts([]pluginsdk.AlertRecord{e.alert(fmt.Sprint("a", i), at)})
		e.now.Store(at + afterSec + 1)
		e.a.poll()
	}
	if sent != notifyPerHour {
		t.Fatalf("sent %d in the first hour, want %d", sent, notifyPerHour)
	}
}

func TestNotifyOffDropsQueue(t *testing.T) {
	e := notifyEnv(t)
	e.a.send = func(string, string, string) error { return fmt.Errorf("down") }
	e.fireAndBuild(e.alert("cpu", fire))
	e.now.Store(fire + afterSec + 1)
	e.a.poll()
	e.a.setNotify(false)
	e.now.Store(fire + afterSec + 200)
	e.a.send = func(string, string, string) error { t.Error("sent while off"); return nil }
	e.a.poll()
}
