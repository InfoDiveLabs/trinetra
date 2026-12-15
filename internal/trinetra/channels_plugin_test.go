package trinetra

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakeDeliverer struct {
	mu   sync.Mutex
	id   string
	reqs []protocol.DeliverRequest
	err  error
	hang chan struct{}
}

func (f *fakeDeliverer) Deliver(ctx context.Context, id string, req protocol.DeliverRequest) error {
	if f.hang != nil {
		<-f.hang
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.id = id
	f.reqs = append(f.reqs, req)
	return f.err
}

func setPluginDeliverer(t *testing.T, d pluginDeliverer) {
	t.Helper()
	pluginDelivery.Store(&d)
	t.Cleanup(func() { pluginDelivery.Store(nil) })
}

func TestBuildNotifierPluginType(t *testing.T) {
	c := config.Default()
	c.Name = "attic-pi"
	fd := &fakeDeliverer{}
	setPluginDeliverer(t, fd)
	cc := config.ChannelConfig{Name: "ops-teams", Type: "plugin:channels/teams", Enabled: true, Settings: map[string]string{"url": "https://x"}}
	n, err := buildNotifier(cc, c)
	if err != nil {
		t.Fatal(err)
	}
	if n.Name() != "ops-teams" {
		t.Fatalf("name = %q", n.Name())
	}
	err = n.Send(context.Background(), Alert{Key: "disk:/", Title: "Disk", Body: "91%", Severity: SevWarning, Kind: "fire", Source: "core", Time: 7})
	if err != nil {
		t.Fatal(err)
	}
	if fd.id != "channels" || len(fd.reqs) != 1 {
		t.Fatalf("id=%q reqs=%+v", fd.id, fd.reqs)
	}
	r := fd.reqs[0]
	if r.Kind != "teams" || r.Settings["url"] != "https://x" || r.Alert.Key != "disk:/" || r.Alert.Severity != "warning" ||
		r.Alert.Kind != "fire" || r.Alert.Body != "91%" || r.Alert.Time != 7 || r.Alert.Node != "attic-pi" {
		t.Fatalf("%+v", r)
	}

	cc.Settings["url"] = "changed"
	if fd.reqs[0].Settings["url"] != "https://x" {
		t.Fatal("settings alias the config map")
	}
}

func TestBuildNotifierPluginTypeRejectsMalformed(t *testing.T) {
	c := config.Default()
	for _, typ := range []string{"plugin:", "plugin:x", "plugin:/teams", "plugin:chan/", "plugin:Bad/teams", "plugin:chan/Bad Kind"} {
		if _, err := buildNotifier(config.ChannelConfig{Name: "n", Type: typ, Enabled: true}, c); err == nil {
			t.Errorf("%q: want error", typ)
		}
	}
}

func TestPluginNotifierTestAlertKind(t *testing.T) {
	fd := &fakeDeliverer{}
	setPluginDeliverer(t, fd)
	n, err := buildNotifier(config.ChannelConfig{Name: "n", Type: "plugin:channels/teams"}, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	_ = n.Send(context.Background(), Alert{Key: "test", Title: "trinetra test", Kind: "fire", Source: "cli"})
	if fd.reqs[0].Alert.Kind != "test" {
		t.Fatalf("kind = %q", fd.reqs[0].Alert.Kind)
	}
}

func TestPluginNotifierNotRunningErrors(t *testing.T) {
	n, err := buildNotifier(config.ChannelConfig{Name: "n", Type: "plugin:channels/teams"}, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	pluginDelivery.Store(nil)
	if err := n.Send(context.Background(), Alert{Key: "k"}); err == nil || err.Error() != "plugin channels is not running" {
		t.Fatalf("no deliverer: %v", err)
	}
	setPluginDeliverer(t, &fakeDeliverer{err: protocol.ErrNotRunning})
	if err := n.Send(context.Background(), Alert{Key: "k"}); err == nil || err.Error() != "plugin channels is not running" {
		t.Fatalf("not running: %v", err)
	}
	setPluginDeliverer(t, &fakeDeliverer{err: errors.New("teams said 500")})
	if err := n.Send(context.Background(), Alert{Key: "k"}); err == nil || !strings.Contains(err.Error(), "teams said 500") {
		t.Fatalf("plugin error: %v", err)
	}
}

func TestPluginNotifierTruncatesBody(t *testing.T) {
	fd := &fakeDeliverer{}
	setPluginDeliverer(t, fd)
	n, _ := buildNotifier(config.ChannelConfig{Name: "n", Type: "plugin:channels/teams"}, config.Default())
	_ = n.Send(context.Background(), Alert{Key: "k", Body: strings.Repeat("é", protocol.MaxDeliverBody)})
	got := fd.reqs[0].Alert.Body
	if len(got) > protocol.MaxDeliverBody || !strings.HasPrefix(got, "é") {
		t.Fatalf("body len %d", len(got))
	}
}

func TestHungPluginChannelDoesNotStallOthers(t *testing.T) {
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	setPluginDeliverer(t, &fakeDeliverer{hang: hang})
	hung, err := buildNotifier(config.ChannelConfig{Name: "hung", Type: "plugin:channels/teams"}, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	ok := &fakeNotifier{name: "ok"}
	route := Route{MinSeverity: SevInfo}
	disp := NewDispatcher([]Channel{{N: hung, Route: route, Enabled: true}, {N: ok, Route: route, Enabled: true}}, 500*time.Millisecond)
	q := NewNotifierQueue(disp, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)

	q.Enqueue(Alert{Key: "a", Severity: SevInfo, Kind: "fire"}, false)
	q.Enqueue(Alert{Key: "b", Severity: SevInfo, Kind: "fire"}, false)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(ok.received()) == 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("healthy channel got %d of 2 alerts within 2s behind a hung plugin channel", len(ok.received()))
}
