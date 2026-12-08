package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

type rec struct {
	Method, Path, RawQuery, URI string
	Header                      http.Header
	Body                        []byte
}

type fake struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []rec
	status int
	reply  string
}

func newFake(t *testing.T) *fake {
	f := &fake{status: 200, reply: `{}`}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, rec{r.Method, r.URL.Path, r.URL.RawQuery, r.RequestURI, r.Header.Clone(), b})
		st, rp := f.status, f.reply
		f.mu.Unlock()
		w.WriteHeader(st)
		_, _ = io.WriteString(w, rp)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fake) got(t *testing.T, n int) []rec {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) != n {
		t.Fatalf("got %d requests, want %d: %+v", len(f.reqs), n, f.reqs)
	}
	return append([]rec(nil), f.reqs...)
}

func (f *fake) fail(status int, reply string) {
	f.mu.Lock()
	f.status, f.reply = status, reply
	f.mu.Unlock()
}

func jsonOf(t *testing.T, r rec) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("body %q: %v", r.Body, err)
	}
	return m
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("%s = %s, want %s", what, g, w)
	}
}

var (
	fireCrit = pluginsdk.DeliverAlert{Key: "disk:/", Title: "Disk almost full", Body: "disk:/ at 95% <b>&</b>", Severity: "critical", Kind: "fire", Source: "disk", Node: "web1", Time: 1700000000}
	fireWarn = pluginsdk.DeliverAlert{Key: "cpu", Title: "CPU high", Severity: "warning", Kind: "fire", Node: "web1", Time: 1700000000}
	recov    = pluginsdk.DeliverAlert{Key: "disk:/", Title: "Disk recovered", Severity: "critical", Kind: "recover", Node: "web1", Time: 1700000000}
	testA    = pluginsdk.DeliverAlert{Key: "test", Title: "Trinetra test", Body: "hello", Severity: "info", Kind: "test", Node: "web1", Time: 1700000000}
)

func TestManifestValid(t *testing.T) {
	raw, err := os.ReadFile("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := filepath.Abs(".")
	if err := regtool.CheckBasic(dir); err != nil {
		t.Fatalf("regtool.Check: %v", err)
	}
	loose := strings.Replace(string(raw), `"binaries": []`,
		`"binaries": [{"os":"linux","arch":"amd64","sha256":"`+strings.Repeat("a", 64)+`","size":1}]`, 1)
	m, err := plugin.DecodeManifest([]byte(loose))
	if err != nil {
		t.Fatalf("DecodeManifest: %v", err)
	}
	if m.ID != "channels" || len(m.Permissions) != 2 {
		t.Fatalf("id=%q perms=%v", m.ID, m.Permissions)
	}
	secret := map[string]string{"teams/webhook_url": "", "matrix/access_token": "", "pagerduty/routing_key": "", "opsgenie/api_key": "", "pushover/app_token": "", "pushover/user_key": ""}
	kinds := map[string]bool{}
	for _, c := range m.Contributes.Channels {
		kinds[c.Kind] = true
		for _, f := range c.Fields {
			k := c.Kind + "/" + f.Key
			if _, want := secret[k]; want != f.Secret {
				t.Errorf("%s secret=%v", k, f.Secret)
			}
		}
	}
	for _, k := range []string{"teams", "matrix", "pagerduty", "opsgenie", "pushover"} {
		if !kinds[k] {
			t.Errorf("kind %s missing", k)
		}
	}
}

func TestTeamsCard(t *testing.T) {
	f := newFake(t)
	if err := deliverTeams(context.Background(), map[string]string{"webhook_url": f.URL + "/hook/abc"}, fireCrit); err != nil {
		t.Fatal(err)
	}
	r := f.got(t, 1)[0]
	if r.Method != "POST" || r.Path != "/hook/abc" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %s %v", r.Method, r.Path, r.Header)
	}
	m := jsonOf(t, r)
	eq(t, "type", m["type"], "message")
	att := m["attachments"].([]any)[0].(map[string]any)
	eq(t, "contentType", att["contentType"], "application/vnd.microsoft.card.adaptive")
	card := att["content"].(map[string]any)
	eq(t, "card.type", card["type"], "AdaptiveCard")
	eq(t, "card.version", card["version"], "1.2")
	body := card["body"].([]any)
	first := body[0].(map[string]any)
	eq(t, "title", first["text"], "CRITICAL: Disk almost full")
	eq(t, "color", first["color"], "Attention")
	eq(t, "body", body[1].(map[string]any)["text"], "disk:/ at 95% <b>&</b>")
	facts := body[2].(map[string]any)["facts"].([]any)
	eq(t, "host", facts[0], map[string]any{"title": "Host", "value": "web1"})
	eq(t, "time", facts[2], map[string]any{"title": "Time", "value": "2023-11-14 22:13:20 UTC"})
}

func TestTeamsRecoverTestAndWarn(t *testing.T) {
	f := newFake(t)
	s := map[string]string{"webhook_url": f.URL + "/h"}
	for _, a := range []pluginsdk.DeliverAlert{recov, testA, fireWarn} {
		if err := deliverTeams(context.Background(), s, a); err != nil {
			t.Fatal(err)
		}
	}
	rs := f.got(t, 3)
	want := [][2]string{{"RECOVERED: Disk recovered", "Good"}, {"TEST: Trinetra test", "Accent"}, {"WARNING: CPU high", "Warning"}}
	for i, w := range want {
		b := jsonOf(t, rs[i])["attachments"].([]any)[0].(map[string]any)["content"].(map[string]any)["body"].([]any)[0].(map[string]any)
		eq(t, "text", b["text"], w[0])
		eq(t, "color", b["color"], w[1])
	}
}

func TestMatrixSend(t *testing.T) {
	f := newFake(t)
	s := map[string]string{"homeserver": f.URL + "/", "access_token": "syt_secret_token", "room_id": "!abc123:example.org"}
	if err := deliverMatrix(context.Background(), s, fireCrit); err != nil {
		t.Fatal(err)
	}
	if err := deliverMatrix(context.Background(), s, fireCrit); err != nil {
		t.Fatal(err)
	}
	rs := f.got(t, 2)
	r := rs[0]
	if r.Method != "PUT" || !strings.HasPrefix(r.Path, "/_matrix/client/v3/rooms/!abc123:example.org/send/m.room.message/trinetra-") {
		t.Fatalf("%s %s", r.Method, r.Path)
	}
	if r.Header.Get("Authorization") != "Bearer syt_secret_token" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", r.Header)
	}
	if r.Path == rs[1].Path {
		t.Fatal("txn id reused")
	}
	m := jsonOf(t, r)
	eq(t, "msgtype", m["msgtype"], "m.text")
	eq(t, "format", m["format"], "org.matrix.custom.html")
	eq(t, "body", m["body"], "CRITICAL: Disk almost full\ndisk:/ at 95% <b>&</b>\nweb1 / disk")
	eq(t, "formatted_body", m["formatted_body"], "<strong>CRITICAL</strong>: Disk almost full<br>disk:/ at 95% &lt;b&gt;&amp;&lt;/b&gt;<br><em>web1 / disk</em>")
}

func TestMatrixRecoverTest(t *testing.T) {
	f := newFake(t)
	s := map[string]string{"homeserver": f.URL, "access_token": "tok-12345", "room_id": "!r:x"}
	_ = deliverMatrix(context.Background(), s, recov)
	_ = deliverMatrix(context.Background(), s, testA)
	rs := f.got(t, 2)
	if !strings.HasPrefix(jsonOf(t, rs[0])["body"].(string), "RECOVERED: Disk recovered") || !strings.HasPrefix(jsonOf(t, rs[1])["body"].(string), "TEST: Trinetra test") {
		t.Fatalf("%s | %s", rs[0].Body, rs[1].Body)
	}
}

func TestMatrixHomeserverValidation(t *testing.T) {
	for _, hs := range []string{"http://matrix.example.org", "ftp://x", "https://u:p@matrix.example.org", "matrix.example.org", "http://192.168.1.5:8008"} {
		err := deliverMatrix(context.Background(), map[string]string{"homeserver": hs, "access_token": "tok-12345", "room_id": "!r:x"}, fireCrit)
		if err == nil {
			t.Errorf("homeserver %q accepted", hs)
		}
	}
	for _, hs := range []string{"http://localhost:8008", "http://127.0.0.1:1", "http://[::1]:1"} {
		if _, err := checkURL(hs, "homeserver"); err != nil {
			t.Errorf("%q rejected: %v", hs, err)
		}
	}
}

func TestPagerDutyFireRecoverTest(t *testing.T) {
	f := newFake(t)
	old := pagerdutyURL
	pagerdutyURL = f.URL + "/v2/enqueue"
	t.Cleanup(func() { pagerdutyURL = old })
	s := map[string]string{"routing_key": "R0UTINGKEY1234"}
	for _, a := range []pluginsdk.DeliverAlert{fireCrit, fireWarn, recov} {
		if err := deliverPagerDuty(context.Background(), s, a); err != nil {
			t.Fatal(err)
		}
	}
	rs := f.got(t, 3)
	for _, r := range rs {
		if r.Method != "POST" || r.Path != "/v2/enqueue" || r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("%s %s %v", r.Method, r.Path, r.Header)
		}
	}
	m := jsonOf(t, rs[0])
	eq(t, "routing_key", m["routing_key"], "R0UTINGKEY1234")
	eq(t, "event_action", m["event_action"], "trigger")
	eq(t, "dedup_key", m["dedup_key"], "disk:/")
	p := m["payload"].(map[string]any)
	eq(t, "summary", p["summary"], "Disk almost full")
	eq(t, "source", p["source"], "web1")
	eq(t, "severity", p["severity"], "critical")
	eq(t, "timestamp", p["timestamp"], "2023-11-14T22:13:20Z")
	eq(t, "details", p["custom_details"], map[string]any{"key": "disk:/", "body": "disk:/ at 95% <b>&</b>"})
	eq(t, "warn severity", jsonOf(t, rs[1])["payload"].(map[string]any)["severity"], "warning")
	eq(t, "recover", jsonOf(t, rs[2]), map[string]any{"routing_key": "R0UTINGKEY1234", "event_action": "resolve", "dedup_key": "disk:/"})
}

func TestPagerDutyTestTriggersThenResolves(t *testing.T) {
	f := newFake(t)
	old := pagerdutyURL
	pagerdutyURL = f.URL + "/v2/enqueue"
	t.Cleanup(func() { pagerdutyURL = old })
	if err := deliverPagerDuty(context.Background(), map[string]string{"routing_key": "R0UTINGKEY1234"}, testA); err != nil {
		t.Fatal(err)
	}
	rs := f.got(t, 2)
	a, b := jsonOf(t, rs[0]), jsonOf(t, rs[1])
	eq(t, "action1", a["event_action"], "trigger")
	eq(t, "action2", b["event_action"], "resolve")
	eq(t, "dedup", b["dedup_key"], a["dedup_key"])
	eq(t, "sev", a["payload"].(map[string]any)["severity"], "info")
	eq(t, "summary", a["payload"].(map[string]any)["summary"], "[TEST] Trinetra test")
}

func TestPagerDutyLimits(t *testing.T) {
	long := pluginsdk.DeliverAlert{Key: strings.Repeat("k", 400), Title: strings.Repeat("é", 2000), Severity: "critical", Kind: "fire"}
	m := pdEvent("rk", "trigger", long)
	if n := len([]rune(m["payload"].(map[string]any)["summary"].(string))); n != 1024 {
		t.Errorf("summary runes = %d", n)
	}
	if k := m["dedup_key"].(string); len(k) > 255 || !strings.HasPrefix(k, "sha256:") {
		t.Errorf("dedup_key = %q", k)
	}
	if pdEvent("rk", "trigger", long)["dedup_key"] != m["dedup_key"] {
		t.Error("dedup_key not stable")
	}
}

func TestOpsgenieCreateClose(t *testing.T) {
	f := newFake(t)
	old := opsgenieURLs
	opsgenieURLs = map[string]string{"us": f.URL + "/us", "eu": f.URL + "/eu"}
	t.Cleanup(func() { opsgenieURLs = old })
	s := map[string]string{"api_key": "og-key-123456"}
	if err := deliverOpsgenie(context.Background(), s, fireCrit); err != nil {
		t.Fatal(err)
	}
	if err := deliverOpsgenie(context.Background(), map[string]string{"api_key": "og-key-123456", "region": "EU"}, recov); err != nil {
		t.Fatal(err)
	}
	rs := f.got(t, 2)
	r := rs[0]
	if r.Method != "POST" || r.Path != "/us/v2/alerts" || r.Header.Get("Authorization") != "GenieKey og-key-123456" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %s %v", r.Method, r.Path, r.Header)
	}
	m := jsonOf(t, r)
	eq(t, "message", m["message"], "Disk almost full")
	eq(t, "alias", m["alias"], "disk:/")
	eq(t, "priority", m["priority"], "P1")
	eq(t, "source", m["source"], "web1")
	eq(t, "description", m["description"], "disk:/ at 95% <b>&</b>")
	eq(t, "details", m["details"], map[string]any{"key": "disk:/", "node": "web1", "source": "disk", "severity": "critical"})
	c := rs[1]
	if c.Method != "POST" || c.URI != "/eu/v2/alerts/disk:%2F/close?identifierType=alias" {
		t.Fatalf("close %s %s ? %s", c.Method, c.Path, c.RawQuery)
	}
	eq(t, "close body", jsonOf(t, c), map[string]any{"source": "web1", "note": "Disk recovered"})
}

func TestOpsgeniePrioritiesAndTest(t *testing.T) {
	f := newFake(t)
	old := opsgenieURLs
	opsgenieURLs = map[string]string{"us": f.URL}
	t.Cleanup(func() { opsgenieURLs = old })
	for _, a := range []pluginsdk.DeliverAlert{fireWarn, testA} {
		if err := deliverOpsgenie(context.Background(), map[string]string{"api_key": "og-key-123456"}, a); err != nil {
			t.Fatal(err)
		}
	}
	rs := f.got(t, 2)
	eq(t, "warn", jsonOf(t, rs[0])["priority"], "P3")
	m := jsonOf(t, rs[1])
	eq(t, "test priority", m["priority"], "P5")
	eq(t, "test message", m["message"], "[TEST] Trinetra test")
	if len([]rune(clip(strings.Repeat("x", 500), 130))) != 130 {
		t.Error("clip")
	}
	if err := deliverOpsgenie(context.Background(), map[string]string{"api_key": "og-key-123456", "region": "mars"}, fireCrit); err == nil {
		t.Error("bad region accepted")
	}
}

func TestOpsgenieLongAlias(t *testing.T) {
	a := fireCrit
	a.Key = strings.Repeat("a/b ", 200)
	al := idKey(a.Key, 512)
	if len(al) > 512 || !strings.HasPrefix(al, "sha256:") {
		t.Fatalf("alias %q", al)
	}
}

func TestPushover(t *testing.T) {
	f := newFake(t)
	old := pushoverURL
	pushoverURL = f.URL + "/1/messages.json"
	t.Cleanup(func() { pushoverURL = old })
	f.fail(200, `{"status":1,"request":"x"}`)
	s := map[string]string{"app_token": "APPTOKEN1234", "user_key": "USERKEY1234"}
	for _, a := range []pluginsdk.DeliverAlert{fireCrit, fireWarn, recov, testA} {
		if err := deliverPushover(context.Background(), s, a); err != nil {
			t.Fatal(err)
		}
	}
	rs := f.got(t, 4)
	form := func(r rec) url.Values {
		v, err := url.ParseQuery(string(r.Body))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	r := rs[0]
	if r.Method != "POST" || r.Path != "/1/messages.json" || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Fatalf("%s %s %v", r.Method, r.Path, r.Header)
	}
	v := form(r)
	eq(t, "token", v.Get("token"), "APPTOKEN1234")
	eq(t, "user", v.Get("user"), "USERKEY1234")
	eq(t, "title", v.Get("title"), "CRITICAL: Disk almost full")
	eq(t, "message", v.Get("message"), "disk:/ at 95% <b>&</b>\nweb1")
	eq(t, "priority", v.Get("priority"), "1")
	eq(t, "timestamp", v.Get("timestamp"), "1700000000")
	eq(t, "warn prio", form(rs[1]).Get("priority"), "0")
	eq(t, "recover prio", form(rs[2]).Get("priority"), "0")
	eq(t, "recover title", form(rs[2]).Get("title"), "RECOVERED: Disk recovered")
	eq(t, "test title", form(rs[3]).Get("title"), "TEST: Trinetra test")
}

func TestPushoverPriorityCap(t *testing.T) {
	f := newFake(t)
	old := pushoverURL
	pushoverURL = f.URL
	t.Cleanup(func() { pushoverURL = old })
	f.fail(200, `{"status":1}`)
	for _, p := range []string{"2", "0", "-1"} {
		s := map[string]string{"app_token": "APPTOKEN1234", "user_key": "USERKEY1234", "priority_critical": p}
		if err := deliverPushover(context.Background(), s, fireCrit); err != nil {
			t.Fatal(err)
		}
	}
	rs := f.got(t, 3)
	for i, want := range []string{"1", "0", "-1"} {
		v, _ := url.ParseQuery(string(rs[i].Body))
		eq(t, "priority", v.Get("priority"), want)
		if v.Has("retry") || v.Has("expire") {
			t.Error("retry/expire set")
		}
	}
	err := deliverPushover(context.Background(), map[string]string{"app_token": "APPTOKEN1234", "user_key": "USERKEY1234", "priority_critical": "high"}, fireCrit)
	if err == nil {
		t.Error("garbage priority accepted")
	}
}

func TestHTTPErrorsAndRedaction(t *testing.T) {
	f := newFake(t)
	oldP, oldO, oldU := pagerdutyURL, opsgenieURLs, pushoverURL
	pagerdutyURL, opsgenieURLs, pushoverURL = f.URL, map[string]string{"us": f.URL}, f.URL
	t.Cleanup(func() { pagerdutyURL, opsgenieURLs, pushoverURL = oldP, oldO, oldU })
	secrets := []string{"SECRET-TOKEN-1", "SECRET-USER-2"}
	echo := `{"errors":["invalid token SECRET-TOKEN-1 SECRET-USER-2"],"message":"bad key SECRET-TOKEN-1 SECRET-USER-2","error":"nope SECRET-TOKEN-1 SECRET-USER-2","errcode":"M_FORBIDDEN"}`
	own := map[string][]string{"teams": {"SECRET-TOKEN-1"}, "matrix": {"SECRET-TOKEN-1"}, "pagerduty": {"SECRET-TOKEN-1"}, "opsgenie": {"SECRET-TOKEN-1"}, "pushover": secrets}
	cases := map[string]func() error{
		"teams": func() error {
			return deliverTeams(context.Background(), map[string]string{"webhook_url": f.URL + "/h/SECRET-TOKEN-1"}, fireCrit)
		},
		"matrix": func() error {
			return deliverMatrix(context.Background(), map[string]string{"homeserver": f.URL, "access_token": "SECRET-TOKEN-1", "room_id": "!r:x"}, fireCrit)
		},
		"pagerduty": func() error {
			return deliverPagerDuty(context.Background(), map[string]string{"routing_key": "SECRET-TOKEN-1"}, fireCrit)
		},
		"opsgenie": func() error {
			return deliverOpsgenie(context.Background(), map[string]string{"api_key": "SECRET-TOKEN-1"}, fireCrit)
		},
		"pushover": func() error {
			return deliverPushover(context.Background(), map[string]string{"app_token": "SECRET-TOKEN-1", "user_key": "SECRET-USER-2"}, fireCrit)
		},
	}
	for _, st := range []int{400, 401, 429, 500, 503} {
		f.fail(st, echo)
		for kind, call := range cases {
			err := call()
			if err == nil {
				t.Fatalf("%s %d: no error", kind, st)
			}
			msg := err.Error()
			if !strings.Contains(msg, kind) || !strings.Contains(msg, "HTTP "+itoa(st)) {
				t.Errorf("%s %d: %q lacks vendor or status", kind, st, msg)
			}
			for _, s := range own[kind] {
				if strings.Contains(msg, s) {
					t.Errorf("%s %d leaks %s: %q", kind, st, s, msg)
				}
			}
		}
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestTransportErrorHidesSecrets(t *testing.T) {
	f := newFake(t)
	dead := f.URL
	f.Close()
	err := deliverTeams(context.Background(), map[string]string{"webhook_url": dead + "/hook/SECRET-PATH-999"}, fireCrit)
	if err == nil {
		t.Fatal("no error")
	}
	if strings.Contains(err.Error(), "SECRET-PATH-999") || strings.Contains(err.Error(), dead) {
		t.Fatalf("leak: %v", err)
	}
	pagerdutyURL = dead
	t.Cleanup(func() { pagerdutyURL = "https://events.pagerduty.com/v2/enqueue" })
	err = deliverPagerDuty(context.Background(), map[string]string{"routing_key": "SECRET-ROUTING"}, fireCrit)
	if err == nil || strings.Contains(err.Error(), "SECRET-ROUTING") {
		t.Fatalf("err=%v", err)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	target := newFake(t)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/stolen", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)
	err := deliverMatrix(context.Background(), map[string]string{"homeserver": redir.URL, "access_token": "tok-12345", "room_id": "!r:x"}, fireCrit)
	if err == nil {
		t.Fatal("redirect treated as success")
	}
	target.got(t, 0)
}

func TestMissingSettings(t *testing.T) {
	ctx := context.Background()
	for name, err := range map[string]error{
		"teams":     deliverTeams(ctx, nil, fireCrit),
		"matrix":    deliverMatrix(ctx, map[string]string{"homeserver": "https://x"}, fireCrit),
		"pagerduty": deliverPagerDuty(ctx, map[string]string{"routing_key": "  "}, fireCrit),
		"opsgenie":  deliverOpsgenie(ctx, nil, fireCrit),
		"pushover":  deliverPushover(ctx, map[string]string{"app_token": "a"}, fireCrit),
	} {
		if err == nil || !strings.Contains(err.Error(), "required") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := deliverTeams(ctx, map[string]string{"webhook_url": "http://example.com/h"}, fireCrit); err == nil {
		t.Error("plain http webhook accepted")
	}
}

func TestPushoverStatusZero(t *testing.T) {
	f := newFake(t)
	old := pushoverURL
	pushoverURL = f.URL
	t.Cleanup(func() { pushoverURL = old })
	f.fail(200, `{"status":0,"errors":["x"]}`)
	if err := deliverPushover(context.Background(), map[string]string{"app_token": "APPTOKEN1234", "user_key": "USERKEY1234"}, fireCrit); err == nil {
		t.Fatal("status 0 treated as success")
	}
}

func TestStatusReported(t *testing.T) {
	f := newFake(t)
	old := pagerdutyURL
	pagerdutyURL = f.URL + "/v2/enqueue"
	t.Cleanup(func() { pagerdutyURL = old })
	h := pluginsdktest.New(t, "channels", []plugin.Permission{plugin.PermAlertsDeliver, plugin.PermNetOutbound}, nil)
	h.Start(newPlugin())
	waitStatus := func(state, sub string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			s := h.Status()
			if s.State == state && strings.Contains(s.Message, sub) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("status = %+v, want %s containing %q", s, state, sub)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitStatus("ok", "5 channel kinds")
	key := map[string]string{"routing_key": "R0UTINGKEY1234"}
	f.fail(500, "boom R0UTINGKEY1234")
	_ = h.Deliver("pagerduty", key, fireCrit)
	waitStatus("degraded", "HTTP 500")
	if s := h.Status(); strings.Contains(s.Message, "R0UTINGKEY1234") {
		t.Fatalf("secret in status: %q", s.Message)
	}
	f.fail(200, `{}`)
	if err := h.Deliver("pagerduty", key, fireCrit); err != nil {
		t.Fatal(err)
	}
	waitStatus("ok", "5 channel kinds")
}

func TestAgainstFakeHost(t *testing.T) {
	f := newFake(t)
	old := pagerdutyURL
	pagerdutyURL = f.URL + "/v2/enqueue"
	t.Cleanup(func() { pagerdutyURL = old })
	h := pluginsdktest.New(t, "channels", []plugin.Permission{plugin.PermAlertsDeliver, plugin.PermNetOutbound}, nil)
	h.Start(newPlugin())

	if err := h.Deliver("pagerduty", map[string]string{"routing_key": "R0UTINGKEY1234"}, fireCrit); err != nil {
		t.Fatal(err)
	}
	if err := h.Deliver("teams", map[string]string{"webhook_url": f.URL + "/teams"}, recov); err != nil {
		t.Fatal(err)
	}
	rs := f.got(t, 2)
	eq(t, "pd action", jsonOf(t, rs[0])["event_action"], "trigger")
	eq(t, "teams path", rs[1].Path, "/teams")

	f.fail(500, "boom")
	err := h.Deliver("pagerduty", map[string]string{"routing_key": "R0UTINGKEY1234"}, fireCrit)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v", err)
	}
	if err := h.Deliver("slack", nil, fireCrit); err == nil {
		t.Fatal("unknown kind accepted")
	}
}
