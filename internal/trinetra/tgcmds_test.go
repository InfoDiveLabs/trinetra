package trinetra

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/telegram"
)

var tagRe = regexp.MustCompile(`</?(b|i|code|pre)>`)

func tagsBalanced(s string) bool {
	var stack []string
	for _, m := range tagRe.FindAllStringSubmatch(s, -1) {
		if strings.HasPrefix(m[0], "</") {
			if len(stack) == 0 || stack[len(stack)-1] != m[1] {
				return false
			}
			stack = stack[:len(stack)-1]
		} else {
			stack = append(stack, m[1])
		}
	}
	return len(stack) == 0
}

func richView(t *testing.T) viewCtx {
	t.Helper()
	now := time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)
	store := newMemStore(StoreOptions{})
	for i := 0; i < 20; i++ {
		_ = store.Append(now.Add(-time.Duration(20-i)*time.Minute).Unix(), MetricSet{"cpu": float64(i * 4), "mem": 50})
	}
	_ = store.AppendEvent(DownEvent{Type: "net_down", Start: now.Add(-3 * time.Hour).Unix(), End: now.Add(-2 * time.Hour).Unix(), DurationSec: 3600})
	disks := map[string]float64{}
	for i := 0; i < 20; i++ {
		disks[fmt.Sprintf("/mnt/d%02d", i)] = float64(i * 5)
	}
	cont := map[string]string{"web": "running", "db<x>": "exited"}
	return viewCtx{
		Snap: Snapshot{
			TS: now.Unix(), CPU: 76, MemPct: 50, SwapPct: 3, Load1: 1.5, Load5: 1, Load15: 0.5, TempC: 61, Online: true,
			Disks: disks, DiskDetail: map[string]DiskDetail{"/mnt/d19": {FreeBytes: 5 << 30}},
			Containers: cont, ContainerStats: map[string]ContainerStat{"web": {Name: "web", CPUPct: 12.5, MemMiB: 210}},
			FailedUnits: []string{"a&b.service"},
			NetRates:    map[string]IfaceRate{"eth0": {RxBps: 2 << 20, TxBps: 4096}, "lo": {RxBps: 9}},
			Processes: ProcSnapshot{Top: []ProcInfo{
				{PID: 1, Name: "nginx<w>", CPUPct: 40, MemMiB: 100},
				{PID: 2, Name: "postgres", CPUPct: 10, MemMiB: 900},
			}},
		},
		Cfg:       config.Default(),
		Store:     store,
		Alerts:    map[string]ActiveAlert{"cpu": {Since: now.Add(-5 * time.Minute).Unix(), Reason: "cpu 91% > 90 <hot>", Critical: true}, "disk:/": {Since: now.Add(-2 * time.Hour).Unix(), Reason: "r", Acked: true}},
		UptimeSec: 90061,
		Mute:      loadMute(filepath.Join(t.TempDir(), "mute.json")),
	}
}

func TestEveryCommandIsTagBalancedAndEscaped(t *testing.T) {
	v := richView(t)
	for _, c := range tgCommands() {
		if c.name == "mute" || c.name == "version" {
			continue
		}
		out := handleCommand("/"+c.name, v)
		if !tagsBalanced(out) {
			t.Errorf("/%s unbalanced: %q", c.name, out)
		}
		for _, raw := range []string{"<x>", "<w>", "<hot>", "a&b"} {
			if strings.Contains(out, raw) {
				t.Errorf("/%s leaked unescaped %q: %q", c.name, raw, out)
			}
		}
	}
}

func TestReportCoversDashboardSections(t *testing.T) {
	r := handleCommand("/report", richView(t))
	for _, want := range []string{"System", "Alerts · 2 active", "Disks", "Containers", "Availability", "Network", "alerts on", "▁", "█"} {
		if !strings.Contains(r, want) {
			t.Errorf("/report missing %q:\n%s", want, r)
		}
	}
}

func TestAlertsViewOrdersCriticalFirstAndHandlesEmpty(t *testing.T) {
	r := handleCommand("/alerts", richView(t))
	if strings.Index(r, "cpu") > strings.Index(r, "disk:/") || !strings.Contains(r, "acked") || !strings.Contains(r, "&lt;hot&gt;") {
		t.Errorf("alerts = %q", r)
	}
	if e := handleCommand("/alerts", viewCtx{}); !strings.Contains(e, "no active alerts") {
		t.Errorf("empty alerts = %q", e)
	}
}

func TestTopAndUptime(t *testing.T) {
	v := richView(t)
	top := handleCommand("/top", v)
	if strings.Index(top, "nginx") > strings.Index(top, "postgres") || !strings.Contains(top, "Top containers") {
		t.Errorf("top = %q", top)
	}
	up := handleCommand("/uptime", v)
	if !strings.Contains(up, "1d 1h") || !strings.Contains(up, "Availability") {
		t.Errorf("uptime = %q", up)
	}
}

func TestCommandArgumentValidationAndAliases(t *testing.T) {
	v := richView(t)
	cases := map[string]string{
		"/history abc":    "days must be",
		"/history 0":      "days must be",
		"/history 7 8":    "too many arguments",
		"/disk extra":     "too many arguments",
		"/mute":           "how long",
		"/mute banana":    "invalid duration",
		"/mute 30s":       "between 1m and 7d",
		"/nonsense":       "unknown command",
		"/nonsense<b>":    "&lt;b&gt;",
		"/STATUS@mybot":   "System",
		"/stats":          "System",
		"/down":           "Downtime",
		"/start":          "trinetra commands",
		"hello":           "trinetra commands",
		"/history 3@bot ": "days must be",
	}
	for in, want := range cases {
		if out := handleCommand(in, v); !strings.Contains(out, want) {
			t.Errorf("%q -> %q, want %q", in, out, want)
		}
	}
}

func TestMuteUnmuteCommands(t *testing.T) {
	v := richView(t)
	out := handleCommand("/mute 10m", v)
	if !strings.Contains(out, "alerts muted") || !tagsBalanced(out) {
		t.Fatalf("mute = %q", out)
	}
	if _, on := v.Mute.Until(v.now()); !on {
		t.Fatal("mute not active")
	}
	if st := handleCommand("/status", v); !strings.Contains(st, "alerts muted until") {
		t.Errorf("status lacks mute state: %q", st)
	}
	if rp := handleCommand("/report", v); !strings.Contains(rp, "alerts muted until") {
		t.Errorf("report lacks mute state: %q", rp)
	}
	if out := handleCommand("/resume", v); !strings.Contains(out, "unmuted") {
		t.Errorf("resume = %q", out)
	}
	if _, on := v.Mute.Until(v.now()); on {
		t.Error("still muted after /resume")
	}
	if out := handleCommand("/unmute", v); !strings.Contains(out, "not muted") {
		t.Errorf("second unmute = %q", out)
	}
}

func TestHelpListsEveryCommandAndMenuMatches(t *testing.T) {
	h := helpText()
	menu := tgCommandMenu()
	cmds := tgCommands()
	if len(menu) != len(cmds) {
		t.Fatalf("menu has %d entries, want %d", len(menu), len(cmds))
	}
	for _, c := range cmds {
		if !strings.Contains(h, "/"+c.name) {
			t.Errorf("help missing /%s", c.name)
		}
		for _, a := range c.aliases {
			if !strings.Contains(h, "/"+a) {
				t.Errorf("help missing alias /%s", a)
			}
		}
	}
	for _, m := range menu {
		if m.Command != strings.ToLower(m.Command) || m.Description == "" || len(m.Description) > 256 {
			t.Errorf("bad menu entry %+v", m)
		}
	}
	for _, want := range []string{"/history [days]", "/mute &lt;duration&gt;"} {
		if !strings.Contains(h, want) {
			t.Errorf("help missing usage %q", want)
		}
	}
}

func TestChunkedReplyStaysBalanced(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		got = append(got, r.FormValue("text"))
		mu.Unlock()
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	v := richView(t)
	for i := 0; i < 300; i++ {
		v.Snap.Disks[fmt.Sprintf("/very/long/mount/point/number/%03d", i)] = float64(i % 100)
		v.Alerts[fmt.Sprintf("alert-%03d", i)] = ActiveAlert{Since: 1, Reason: strings.Repeat("reason ", 20)}
	}
	c := telegram.New("tok", "1")
	c.BaseURL = srv.URL
	for _, cmd := range []string{"/report", "/alerts", "/disk"} {
		if err := c.SendMessage(handleCommand(cmd, v)); err != nil {
			t.Fatal(err)
		}
	}
	for i, m := range got {
		if !tagsBalanced(m) {
			t.Errorf("chunk %d unbalanced: %q", i, m)
		}
		if len(m) > 4096 {
			t.Errorf("chunk %d is %d bytes", i, len(m))
		}
	}
	if len(got) < 3 {
		t.Errorf("expected multiple messages, got %d", len(got))
	}
}

func TestSetMyCommandsPostsMenu(t *testing.T) {
	var path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		path, body = r.URL.Path, r.FormValue("commands")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := telegram.New("tok", "1")
	c.BaseURL = srv.URL
	if err := c.SetMyCommands(context.Background(), tgCommandMenu()); err != nil {
		t.Fatal(err)
	}
	if path != "/setMyCommands" || !strings.Contains(body, `"command":"mute"`) {
		t.Errorf("path=%q body=%q", path, body)
	}
}

func TestSetMyCommandsReportsFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	c := telegram.New("tok", "1")
	c.BaseURL = srv.URL
	if err := c.SetMyCommands(context.Background(), nil); err == nil {
		t.Error("want error on 500")
	}
}

func TestFormattedAlertsStayReadableOnPlainChannels(t *testing.T) {
	digest := Alert{Title: buildDigest("📊 daily digest", "24h", 80, 55, 3, nil), HTML: true}
	boot := bootReportAlert([]DownEvent{{Type: "power_down", Start: 0, End: 60, DurationSec: 60}}, renderStatus(Snapshot{Online: true, Containers: map[string]string{"a<b>": "exited"}}, config.Default()), 1)
	for _, a := range []Alert{digest, boot} {
		p := a.plain()
		if strings.ContainsAny(p.Title, "<>") && !strings.Contains(p.Title, "a<b>") {
			t.Errorf("plain text kept markup: %q", p.Title)
		}
		if strings.Contains(p.Title, "&lt;") || strings.Contains(p.Title, "<pre>") || strings.Contains(p.Title, "<b>📊") {
			t.Errorf("plain text not clean: %q", p.Title)
		}
	}
	if !strings.Contains(digest.plain().Title, "Peak CPU") || !strings.Contains(boot.plain().Title, "a<b>") {
		t.Error("plain text lost content")
	}
}

func TestOverlayLiveKeepsOneShotFieldsAndTakesSamplerOnes(t *testing.T) {
	one := Snapshot{TS: 5, CPU: 0, MemPct: 33, Disks: map[string]float64{"/": 1}}
	live := Snapshot{TS: 4, CPU: 71, MemPct: 1, Processes: ProcSnapshot{Total: 9}, NetRates: map[string]IfaceRate{"eth0": {}}}
	got := overlayLive(one, live)
	if got.CPU != 71 || got.Processes.Total != 9 || len(got.NetRates) != 1 || got.MemPct != 33 || got.TS != 5 || len(got.Disks) != 1 {
		t.Errorf("overlay = %+v", got)
	}
	if overlayLive(one, Snapshot{}).CPU != 0 {
		t.Error("empty live must not change snapshot")
	}
}

func TestHeaderReflectsActiveAlerts(t *testing.T) {
	v := viewCtx{Snap: Snapshot{Online: true}, Cfg: config.Default(), Alerts: map[string]ActiveAlert{"cpu": {Critical: true}, "disk": {}}}
	if r := v.status(); !strings.Contains(r, "🔴") || !strings.Contains(r, "2 active alerts") {
		t.Errorf("status = %q", r)
	}
	v.Alerts = map[string]ActiveAlert{"disk": {}}
	if r := v.status(); !strings.Contains(r, "🟡") || !strings.Contains(r, "1 active alert") {
		t.Errorf("status = %q", r)
	}
}

func TestTelegramAlertCardEscapesAndLabels(t *testing.T) {
	a := eventToAlert(Event{Key: "k", Kind: "recover", Text: "x <b> back"}, 1)
	got := telegramText(a)
	if !strings.Contains(got, "RECOVERED") || !strings.Contains(got, "x &lt;b&gt; back") || !tagsBalanced(got) {
		t.Errorf("recover card = %q", got)
	}
	f := telegramText(eventToAlert(Event{Key: "k", Kind: "fire", Critical: true, Text: "t"}, 1))
	if !strings.Contains(f, "🚨 <b>CRITICAL</b>") {
		t.Errorf("fire card = %q", f)
	}
}
