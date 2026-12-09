package trinetra

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func startNotifyPlugin(t *testing.T, deliverReport func(Alert)) *pluginsdk.Plugin {
	t.Helper()
	root := hostapiShortDir(t)
	d := &pluginDeps{
		stateDir:      filepath.Join(root, "state"),
		hostDir:       filepath.Join(root, "run"),
		inventory:     newHostTestInventory(sdkInstalled(t, "digest", manifest.PermNotifySend)),
		deliverReport: deliverReport,
		submitSeries:  func(int64, MetricSet) bool { return true },
		now:           time.Now,
	}
	wireHost(d)
	for _, s := range d.starts {
		s()
	}
	t.Cleanup(func() {
		for _, s := range d.stops {
			s()
		}
	})
	svc := d.hostReg.(*pluginhost.Service)
	tok, err := svc.Register("digest", []manifest.Permission{manifest.PermNotifySend}, false)
	if err != nil {
		t.Fatal(err)
	}
	tokFile := filepath.Join(root, "token")
	if err := os.WriteFile(tokFile, []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		protocol.EnvPluginID: "digest", protocol.EnvHostSocket: svc.HostSocket(),
		protocol.EnvPluginSocket: filepath.Join(root, "p.sock"), protocol.EnvTokenFile: tokFile,
	}
	p := pluginsdk.New(pluginsdk.Options{Manifest: pluginsdktest.ManifestJSON("digest")})
	p.SetEnv(func(k string) string { return env[k] })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for p.Hello().PluginID == "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if p.Hello().PluginID != "digest" {
		t.Fatal("plugin never connected through the host socket")
	}
	return p
}

func notifyChannels() (all, crit *fakeNotifier, q *NotifierQueue) {
	all, crit = &fakeNotifier{name: "all"}, &fakeNotifier{name: "crit"}
	disp := NewDispatcher([]Channel{
		{N: all, Enabled: true, Route: Route{MinSeverity: SevInfo}},
		{N: crit, Enabled: true, Route: Route{MinSeverity: SevCritical}},
	}, dispatcherTimeout)
	return all, crit, NewNotifierQueue(disp, 16)
}

func waitReceived(t *testing.T, f *fakeNotifier, n int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(f.received()) >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s received %d alerts, want %d", f.name, len(f.received()), n)
}

func TestNotifyDeliversThroughDispatcher(t *testing.T) {
	all, _, q := notifyChannels()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	p := startNotifyPlugin(t, func(a Alert) { q.Enqueue(a, false) })

	if err := p.Notify("Weekly digest", "all quiet", "info"); err != nil {
		t.Fatal(err)
	}
	waitReceived(t, all, 1)
	a := all.received()[0]
	if a.Kind != "report" || a.Key != "plugin.digest.report" || a.Source != "plugin:digest" || a.Title != "Weekly digest" ||
		a.Body != "all quiet" || a.Severity != SevInfo || a.Time == 0 {
		t.Fatalf("%+v", a)
	}
}

func TestNotifyRespectsMinSeverity(t *testing.T) {
	all, crit, q := notifyChannels()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	p := startNotifyPlugin(t, func(a Alert) { q.Enqueue(a, false) })

	if err := p.Notify("info report", "", "info"); err != nil {
		t.Fatal(err)
	}
	if err := p.Notify("critical report", "", "critical"); err != nil {
		t.Fatal(err)
	}
	waitReceived(t, all, 2)
	waitReceived(t, crit, 1)
	time.Sleep(100 * time.Millisecond)
	got := crit.received()
	if len(got) != 1 || got[0].Title != "critical report" {
		t.Fatalf("critical-only channel received %+v", got)
	}
}

func TestEnqueueReportLogsHistoryAndIgnoresHandoff(t *testing.T) {
	restore := setAlertRoute(func(Alert) bool { return false })
	defer restore()
	all, _, q := notifyChannels()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)
	alog := NewAlertLog(filepath.Join(t.TempDir(), "alerts.log"))
	now := time.Now().Unix()

	enqueueReport(alog, newEventBus(), q, Alert{Key: "plugin.digest.report", Title: "Weekly digest", Severity: SevInfo, Kind: "report", Source: "plugin:digest", Time: now}, false)

	waitReceived(t, all, 1)
	evs, err := alog.AlertEventsSince(now - 1)
	if err != nil || len(evs) != 1 {
		t.Fatalf("events=%+v err=%v", evs, err)
	}
	if evs[0].Kind != "report" || evs[0].Source != "plugin:digest" || evs[0].RoutedToMaster || !strings.Contains(evs[0].Title, "Weekly digest") {
		t.Fatalf("%+v", evs[0])
	}
}

func TestEnqueueReportHonoursQuietHours(t *testing.T) {
	all, crit, q := notifyChannels()
	q.SetDispatcher(NewDispatcher([]Channel{
		{N: all, Enabled: true, Route: Route{MinSeverity: SevInfo}},
		{N: crit, Enabled: true, Route: Route{MinSeverity: SevInfo, CriticalOverridesQuiet: true}},
	}, dispatcherTimeout))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)

	enqueueReport(nil, newEventBus(), q, Alert{Key: "plugin.digest.report", Title: "quiet info", Severity: SevInfo, Kind: "report", Source: "plugin:digest"}, true)
	enqueueReport(nil, newEventBus(), q, Alert{Key: "plugin.digest.report", Title: "quiet critical", Severity: SevCritical, Kind: "report", Source: "plugin:digest"}, true)

	waitReceived(t, crit, 1)
	time.Sleep(100 * time.Millisecond)
	if len(all.received()) != 0 {
		t.Fatalf("channel without the quiet-hours override received %+v", all.received())
	}
	if got := crit.received(); len(got) != 1 || got[0].Title != "quiet critical" {
		t.Fatalf("%+v", got)
	}
}
