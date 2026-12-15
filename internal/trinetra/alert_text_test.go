package trinetra

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/telegram"
)

const specialText = `collector services failing: exec: "sudo": it's <missing> & gone`

func captureTelegram(t *testing.T) (*telegramNotifier, *string) {
	t.Helper()
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		got = r.FormValue("text")
		w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	client := telegram.New("tok", "123")
	client.BaseURL = srv.URL
	return &telegramNotifier{client: client, name: "tg"}, &got
}

func TestAnomalyAlertLoggedAsPlainText(t *testing.T) {
	alog := NewAlertLog(t.TempDir() + "/alertlog.jsonl")
	q := NewNotifierQueue(nil, 4)
	a := eventToAlert(Event{Key: "collector:services", Kind: "fire", Text: specialText}, 100)
	enqueueAndLog(alog, nil, q, a, false)

	evs, err := alog.AlertEventsSince(0)
	if err != nil || len(evs) != 1 {
		t.Fatalf("AlertEventsSince = %v, %v", evs, err)
	}
	if evs[0].Title != specialText {
		t.Fatalf("logged title = %q, want plain %q", evs[0].Title, specialText)
	}
}

func TestTelegramEscapesPlainAlertOnce(t *testing.T) {
	n, got := captureTelegram(t)
	a := eventToAlert(Event{Key: "collector:services", Kind: "fire", Text: specialText}, 100)
	a.Body = "a < b & c"
	if err := n.Send(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	wantTitle := `collector services failing: exec: &#34;sudo&#34;: it&#39;s &lt;missing&gt; &amp; gone`
	if !strings.Contains(*got, wantTitle) {
		t.Errorf("telegram text = %q, want title escaped once as %q", *got, wantTitle)
	}
	if !strings.Contains(*got, "a &lt; b &amp; c") {
		t.Errorf("telegram text = %q, want body escaped", *got)
	}
	if strings.Contains(*got, "&amp;#") || strings.Contains(*got, "&amp;lt;") {
		t.Errorf("telegram text double-escaped: %q", *got)
	}
}

func TestTelegramKeepsHTMLAlertMarkup(t *testing.T) {
	n, got := captureTelegram(t)
	a := Alert{Title: "<b>Disks:</b> &lt;x&gt;", Severity: SevInfo, Kind: "fire", HTML: true}
	if err := n.Send(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(*got, "<b>Disks:</b> &lt;x&gt;") {
		t.Errorf("telegram text = %q, want HTML passed through unchanged", *got)
	}
}

func TestHostPrefixEscapesServerNameForHTMLAlert(t *testing.T) {
	inner := &fakeNotifier{name: "inner"}
	h := hostPrefixNotifier{inner: inner, serverName: "a&b"}
	_ = h.Send(context.Background(), Alert{Title: "<b>x</b>", HTML: true})
	_ = h.Send(context.Background(), Alert{Title: "plain"})
	got := inner.received()
	if len(got) != 2 {
		t.Fatalf("inner saw %d alerts", len(got))
	}
	if got[0].Title != "[a&amp;b] <b>x</b>" {
		t.Errorf("HTML alert title = %q", got[0].Title)
	}
	if got[1].Title != "[a&b] plain" {
		t.Errorf("plain alert title = %q", got[1].Title)
	}
}

func TestBootReportAlertIsHTMLAndLoggedPlain(t *testing.T) {
	snap := Snapshot{CPU: 10, Online: true, Disks: map[string]float64{"/": 30}}
	a := bootReportAlert([]DownEvent{{Type: "power_down", Start: 0, End: 60, DurationSec: 60}}, renderStatus(snap, config.Default()), 100)
	if !a.HTML || !strings.Contains(a.Title, "<pre>") {
		t.Fatalf("boot report alert = %+v, want HTML with <pre>", a)
	}

	alog := NewAlertLog(t.TempDir() + "/alertlog.jsonl")
	enqueueAndLog(alog, nil, NewNotifierQueue(nil, 4), a, false)
	evs, _ := alog.AlertEventsSince(0)
	if len(evs) != 1 {
		t.Fatalf("got %d events", len(evs))
	}
	if strings.Contains(evs[0].Title, "<pre>") || strings.Contains(evs[0].Title, "<b>") {
		t.Errorf("logged boot title kept markup: %q", evs[0].Title)
	}
	if !strings.Contains(evs[0].Title, "back online") {
		t.Errorf("logged boot title lost text: %q", evs[0].Title)
	}
}

func TestSlackShowsPlainAnomalyText(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	n, err := buildNotifier(config.ChannelConfig{Name: "sl", Type: "slack", Settings: map[string]string{"url": srv.URL}}, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Send(context.Background(), eventToAlert(Event{Key: "k", Kind: "fire", Text: specialText}, 1)); err != nil {
		t.Fatal(err)
	}
	var decoded struct{ Text string }
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("invalid JSON %s: %v", body, err)
	}
	if !strings.Contains(decoded.Text, specialText) {
		t.Errorf("slack text = %q, want plain %q", decoded.Text, specialText)
	}
}

func TestWebhookStripsHTMLAlertMarkup(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	n, err := buildNotifier(config.ChannelConfig{Name: "wh", Type: "webhook", Settings: map[string]string{"url": srv.URL}}, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Send(context.Background(), Alert{Title: "<b>Disks:</b> &lt;x&gt; &amp; y", HTML: true}); err != nil {
		t.Fatal(err)
	}
	var decoded struct{ Text string }
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("invalid JSON %s: %v", body, err)
	}
	if !strings.Contains(decoded.Text, "Disks: <x> & y") || strings.Contains(decoded.Text, "<b>") {
		t.Errorf("webhook text = %q, want markup stripped to plain", decoded.Text)
	}
}

func TestEmailStripsHTMLAlertMarkup(t *testing.T) {
	msg := string(buildEmailMessage("a@b", []string{"c@d"}, Alert{Title: "<b>up</b> &amp; ok", Body: "<pre>x</pre>", HTML: true}))
	if strings.Contains(msg, "<b>") || strings.Contains(msg, "<pre>") || strings.Contains(msg, "&amp;") {
		t.Errorf("email kept markup: %q", msg)
	}
	if !strings.Contains(msg, "up & ok") {
		t.Errorf("email = %q, want plain title", msg)
	}
}

func TestAlertHistoryUnescapesLegacyAnomalyTitles(t *testing.T) {
	alog := NewAlertLog(t.TempDir() + "/alertlog.jsonl")
	_ = alog.AppendAlertEvent(AlertEvent{Time: 1, Key: "a", Source: "anomaly", Title: "exec: &#34;sudo&#34;: &lt;x&gt; &amp; it&#39;s"})
	_ = alog.AppendAlertEvent(AlertEvent{Time: 2, Key: "b", Source: "status-page", Title: "R&amp;D"})
	got, err := alertHistoryRecords(alog, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, r := range got {
		titles[r.Key] = r.Title
	}
	if titles["a"] != `exec: "sudo": <x> & it's` {
		t.Errorf("legacy anomaly title = %q", titles["a"])
	}
	if titles["b"] != "R&amp;D" {
		t.Errorf("non-anomaly title altered: %q", titles["b"])
	}
}

func TestLegacyAlertTitleScopedToAnomaly(t *testing.T) {
	if got := legacyAlertTitle("anomaly", "&#34;sudo&#34;"); got != `"sudo"` {
		t.Errorf("legacyAlertTitle = %q", got)
	}
	if got := legacyAlertTitle("fleet", "&#34;x&#34;"); got != "&#34;x&#34;" {
		t.Errorf("non-anomaly title altered: %q", got)
	}
}
