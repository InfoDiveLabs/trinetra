package main

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

func TestOneSeriesPerCheck(t *testing.T) {
	for _, c := range []struct {
		check Check
		res   Result
		want  string
	}{
		{Check{Name: "w", Kind: KindHTTP}, Result{OK: true, HasCert: true, CertDays: 40, Latency: 12 * time.Millisecond}, "check.w.latency_ms"},
		{Check{Name: "t", Kind: KindTCP}, Result{OK: true, Latency: time.Millisecond}, "check.t.latency_ms"},
		{Check{Name: "c", Kind: KindTLS}, Result{OK: true, HasCert: true, CertDays: 40}, "cert.c.days_left"},
	} {
		m := seriesFor(c.check, c.res)
		if len(m) != 1 {
			t.Fatalf("%s publishes %v, want exactly one series", c.check.Name, m)
		}
		if _, ok := m[c.want]; !ok {
			t.Errorf("%s publishes %v, want %s", c.check.Name, m, c.want)
		}
		if seriesName(c.check) != c.want {
			t.Errorf("seriesName(%s) = %s, want %s", c.check.Name, seriesName(c.check), c.want)
		}
	}
	if m := seriesFor(Check{Name: "d", Kind: KindHTTP}, Result{}); len(m) != 0 {
		t.Errorf("failed check publishes %v", m)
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
	waitFor(t, "published", func() bool { return len(h.Published()) >= 200 })
	st := h.Status()
	if st.State != "degraded" || !strings.Contains(st.Message, "100 checks not run") || !strings.Contains(st.Message, "limit of 200") {
		t.Fatalf("status = %+v", st)
	}
	if strings.Contains(st.Message, "not recorded") {
		t.Fatalf("running checks must all be recorded: %+v", st)
	}
	cs, res := a.store.Snapshot()
	page := ChecksPage(cs, res, a.notes())
	if page[0].Kind != plugin.WidgetText || !strings.Contains(page[0].Text.Text, "100 checks not run") {
		t.Fatalf("checks page lacks the limit note: %+v", page[0])
	}
}

func TestSeriesCapDegradesVisibly(t *testing.T) {
	h, a := startMany(t, 120, 50)
	waitFor(t, "published", func() bool { return len(h.Published()) >= 120 })
	waitFor(t, "status", func() bool { return strings.Contains(h.Status().Message, "70 checks not recorded") })
	st := h.Status()
	if st.State != "degraded" || !strings.Contains(st.Message, "70 checks not recorded") || !strings.Contains(st.Message, "series limit") {
		t.Fatalf("status = %+v", st)
	}
	cs, res := a.store.Snapshot()
	page := ChecksPage(cs, res, a.notes())
	if page[0].Kind != plugin.WidgetText || !strings.Contains(page[0].Text.Text, "70 checks not recorded") {
		t.Fatalf("checks page lacks the series note: %+v", page[0])
	}
	var flagged int
	for _, it := range page[1].Status.Items {
		if strings.Contains(it.Detail, "not recorded") {
			flagged++
		}
	}
	if flagged != 70 {
		t.Fatalf("%d rows flagged, want 70", flagged)
	}
}
