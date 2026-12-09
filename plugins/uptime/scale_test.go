package main

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestTwoSeriesPerCheck(t *testing.T) {
	for _, c := range []struct {
		check Check
		res   Result
		want  []string
	}{
		{Check{Name: "w", Kind: KindHTTP}, Result{OK: true, HasCert: true, CertDays: 40, Latency: 12 * time.Millisecond}, []string{"check.w.up", "check.w.latency_ms"}},
		{Check{Name: "t", Kind: KindTCP}, Result{OK: true, Latency: time.Millisecond}, []string{"check.t.up", "check.t.latency_ms"}},
		{Check{Name: "c", Kind: KindTLS}, Result{OK: true, HasCert: true, CertDays: 40}, []string{"check.c.up", "cert.c.days_left"}},
		{Check{Name: "d", Kind: KindDomain}, Result{OK: true, HasDomain: true, DomainDays: 90}, []string{"check.d.up", "domain.d.days_left"}},
		{Check{Name: "s", Kind: KindSMTP}, Result{OK: true, HasCert: true, CertDays: 40, Latency: time.Millisecond}, []string{"check.s.up", "check.s.latency_ms"}},
		{Check{Name: "i", Kind: KindIMAP}, Result{OK: true, Latency: time.Millisecond}, []string{"check.i.up", "check.i.latency_ms"}},
	} {
		m := seriesFor(c.check, c.res)
		if len(m) != 2 || m[c.want[0]] != 1 {
			t.Fatalf("%s publishes %v, want %v", c.check.Name, m, c.want)
		}
		if _, ok := m[c.want[1]]; !ok {
			t.Errorf("%s publishes %v, want %v", c.check.Name, m, c.want)
		}
		if got := seriesNames(c.check); len(got) != 2 || got[0] != c.want[0] || got[1] != c.want[1] {
			t.Errorf("seriesNames(%s) = %v, want %v", c.check.Name, got, c.want)
		}
	}
	m := seriesFor(Check{Name: "d", Kind: KindHTTP}, Result{})
	if v, ok := m["check.d.up"]; len(m) != 1 || !ok || v != 0 {
		t.Errorf("failed check publishes %v, want only up=0", m)
	}
}

func manyChecks(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = "tcp 127.0.0.1:" + strconv.Itoa(1000+i) + " name=c" + strconv.Itoa(i)
	}
	return lines
}

func startMany(t *testing.T, n, seriesCap int) (*pluginsdktest.FakeHost, *app) {
	t.Helper()
	h := pluginsdktest.New(t, "uptime", perms, map[string]any{"checks": manyChecks(n), "default_interval": "1h"})
	h.SetSeriesCap(seriesCap)
	a := newApp(&Prober{})
	a.sched.probe = func(ctx context.Context, c Check, to time.Duration) Result {
		return Result{OK: true, Latency: time.Millisecond, At: time.Now()}
	}
	a.sched.jitter = func(time.Duration) time.Duration { return 0 }
	h.Start(a.p)
	t.Cleanup(a.sched.Stop)
	return h, a
}

func TestScalesTo300ChecksWithoutSilentDrops(t *testing.T) {
	h, a := startMany(t, 300, 200)
	waitFor(t, "status", func() bool { return strings.Contains(h.Status().Message, "not run") })
	waitFor(t, "published", func() bool { return len(h.Published()) >= 100 })
	st := h.Status()
	if st.State != "degraded" || !strings.Contains(st.Message, "200 checks not run") || !strings.Contains(st.Message, "limit of 100") {
		t.Fatalf("status = %+v", st)
	}
	if strings.Contains(st.Message, "not recorded") {
		t.Fatalf("running checks must all be recorded: %+v", st)
	}
	cs, res := a.store.Snapshot()
	page := ChecksPage(cs, res, a.notes())
	if page[0].Kind != protocol.WidgetText || !strings.Contains(page[0].Text.Text, "200 checks not run") {
		t.Fatalf("checks page lacks the limit note: %+v", page[0])
	}
}

func TestSeriesCapDegradesVisibly(t *testing.T) {
	h, a := startMany(t, 60, 50)
	waitFor(t, "published", func() bool { return len(h.Published()) >= 60 })
	waitFor(t, "status", func() bool { return strings.Contains(h.Status().Message, "35 checks not recorded") })
	st := h.Status()
	if st.State != "degraded" || !strings.Contains(st.Message, "35 checks not recorded") || !strings.Contains(st.Message, "series limit") {
		t.Fatalf("status = %+v", st)
	}
	cs, res := a.store.Snapshot()
	page := ChecksPage(cs, res, a.notes())
	if page[0].Kind != protocol.WidgetText || !strings.Contains(page[0].Text.Text, "35 checks not recorded") {
		t.Fatalf("checks page lacks the series note: %+v", page[0])
	}
	var flagged int
	for _, it := range page[1].Status.Items {
		if strings.Contains(it.Detail, "not recorded") {
			flagged++
		}
	}
	if flagged != 35 {
		t.Fatalf("%d rows flagged, want 35", flagged)
	}
}
