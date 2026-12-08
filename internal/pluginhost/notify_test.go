package pluginhost

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

type notifyRig struct {
	h   *Host
	reg *Registrar
	inv *fakeInv
	mu  sync.Mutex
	out []AlertOut
	now time.Time
}

func newNotifyRig(t *testing.T) *notifyRig {
	t.Helper()
	r := &notifyRig{reg: NewRegistrar(control.NewTokens()), inv: newFakeInv(), now: time.Unix(1_800_000_000, 0)}
	clock := func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	reports := NewReports(func(a AlertOut) { r.mu.Lock(); r.out = append(r.out, a); r.mu.Unlock() }, clock)
	r.h = NewHost(HostDeps{Inventory: func() plugin.Inventory { return r.inv }, Registrar: r.reg, Reports: reports, Now: clock})
	return r
}

func (r *notifyRig) enable(t *testing.T, id string, perms ...plugin.Permission) {
	t.Helper()
	r.inv.add(enabledPlugin(id, perms...))
	if _, err := r.reg.Register(id, perms, false); err != nil {
		t.Fatal(err)
	}
	r.reg.MarkHello(id, "")
}

func (r *notifyRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func TestNotifyDeliversReportAlert(t *testing.T) {
	r := newNotifyRig(t)
	r.enable(t, "digest", plugin.PermNotifySend)
	if err := r.h.NotifyChannels("digest", plugin.NotifyRequest{Title: "Weekly digest", Body: "all quiet", Severity: "info"}); err != nil {
		t.Fatal(err)
	}
	if len(r.out) != 1 {
		t.Fatalf("out = %+v", r.out)
	}
	a := r.out[0]
	if a.Kind != "report" || a.Key != "plugin.digest.report" || a.Source != "plugin:digest" || a.Title != "Weekly digest" ||
		a.Body != "all quiet" || a.Severity != "info" || a.Time != r.now.Unix() {
		t.Fatalf("%+v", a)
	}
}

func TestNotifyNeedsPermission(t *testing.T) {
	r := newNotifyRig(t)
	r.enable(t, "probe", plugin.PermAlertsRaise)
	err := r.h.NotifyChannels("probe", plugin.NotifyRequest{Title: "t", Severity: "info"})
	if !errors.Is(err, plugin.ErrPermissionDenied) || len(r.out) != 0 {
		t.Fatalf("err=%v out=%v", err, r.out)
	}
	if plugin.AllowedMethods([]plugin.Permission{plugin.PermAlertsRaise})[plugin.MethodNotify] {
		t.Fatal("Plugin.Notify allowed without notify.send")
	}
	if !plugin.AllowedMethods([]plugin.Permission{plugin.PermNotifySend})[plugin.MethodNotify] {
		t.Fatal("Plugin.Notify refused with notify.send")
	}
}

func TestNotifyRateLimited(t *testing.T) {
	r := newNotifyRig(t)
	r.enable(t, "digest", plugin.PermNotifySend)
	r.enable(t, "other", plugin.PermNotifySend)
	req := plugin.NotifyRequest{Title: "t", Severity: "info"}
	for i := 0; i < 6; i++ {
		if err := r.h.NotifyChannels("digest", req); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		r.advance(time.Minute)
	}
	err := r.h.NotifyChannels("digest", req)
	if err == nil || err.Error() != "notify rate limit: 6 per hour" {
		t.Fatalf("seventh send: %v", err)
	}
	if len(r.out) != 6 {
		t.Fatalf("delivered %d", len(r.out))
	}
	if err := r.h.NotifyChannels("other", req); err != nil {
		t.Fatalf("limit is per plugin: %v", err)
	}
	r.advance(55 * time.Minute)
	if err := r.h.NotifyChannels("digest", req); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestNotifyRejectsBadInput(t *testing.T) {
	r := newNotifyRig(t)
	r.enable(t, "digest", plugin.PermNotifySend)
	bad := []plugin.NotifyRequest{
		{Title: "", Severity: "info"},
		{Title: strings.Repeat("x", 201), Severity: "info"},
		{Title: "t", Body: strings.Repeat("x", 16<<10+1), Severity: "info"},
		{Title: "t", Severity: "loud"},
		{Title: "t"},
	}
	for i, req := range bad {
		if err := r.h.NotifyChannels("digest", req); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	if len(r.out) != 0 {
		t.Fatalf("delivered %d", len(r.out))
	}
	for i := 0; i < 6; i++ {
		if err := r.h.NotifyChannels("digest", plugin.NotifyRequest{Title: "t", Severity: "info"}); err != nil {
			t.Fatalf("rejected input must not use the quota: %v", err)
		}
	}
}

func TestNotifyUnavailableWithoutDelivery(t *testing.T) {
	r := newNotifyRig(t)
	r.h.d.Reports = nil
	r.enable(t, "digest", plugin.PermNotifySend)
	if err := r.h.NotifyChannels("digest", plugin.NotifyRequest{Title: "t", Severity: "info"}); !errors.Is(err, plugin.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}
