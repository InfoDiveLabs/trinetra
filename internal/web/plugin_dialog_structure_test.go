package web

import (
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var hostConsentClasses = []string{"pw-run", "pw-host-mark", "pw-confirm", "pw-typed", "pw-reauth-status"}

func hasClass(n *html.Node, c string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" {
			for _, f := range strings.Fields(a.Val) {
				if f == c {
					return true
				}
			}
		}
	}
	return false
}

// consentInsideSlot lists host-consent elements that sit under a .plugin-slot.
func consentInsideSlot(t *testing.T, doc string) []string {
	t.Helper()
	root, err := html.Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	var walk func(n *html.Node, inSlot bool)
	walk = func(n *html.Node, inSlot bool) {
		if n.Type == html.ElementNode {
			for _, c := range hostConsentClasses {
				if inSlot && hasClass(n, c) {
					bad = append(bad, c)
				}
			}
			inSlot = inSlot || hasClass(n, "plugin-slot")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inSlot)
		}
	}
	walk(root, false)
	return bad
}

func everyWidget() []protocol.Widget {
	return []protocol.Widget{
		{Kind: protocol.WidgetTimeseries, Timeseries: &protocol.TimeseriesWidget{Series: []protocol.SeriesRef{{Metric: "plugin.demo.x"}}}},
		{Kind: protocol.WidgetStat, Stat: &protocol.StatWidget{Value: "1"}},
		{Kind: protocol.WidgetTable, Table: &protocol.TableWidget{Columns: []string{"name"}, Rows: [][]string{{"ua-api-gateway"}}, RowActions: [][]string{{"stop"}}, RowTargets: []string{"ua-api-gateway"}}},
		{Kind: protocol.WidgetKV, KV: &protocol.KVWidget{Items: []protocol.KV{{Key: "k", Value: "v"}}}},
		{Kind: protocol.WidgetLog, Log: &protocol.LogWidget{Lines: []string{"l"}}},
		{Kind: protocol.WidgetForm, Form: &protocol.FormWidget{Action: "stop", Fields: []protocol.FormField{{Name: "why", Type: "secret"}}}},
		{Kind: protocol.WidgetAction, Action: &protocol.ActionWidget{Action: "stop", Params: map[string]string{"target": "ua-api-gateway"}}},
		{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: `<span class="pw-run pw-host-mark">x</span> **b**`, Format: "lite"}},
		{Kind: protocol.WidgetText, Text: &protocol.TextWidget{Text: "x", Format: "code"}},
		{Kind: protocol.WidgetStatus, Status: &protocol.StatusWidget{Items: []protocol.StatusItem{{Name: "a", State: "up"}}}},
		{Kind: protocol.WidgetLink, Link: &protocol.LinkWidget{Links: []protocol.Link{{Label: "l", URL: "https://example.com"}}}},
	}
}

func TestHostConsentNeverInsidePluginSlot(t *testing.T) {
	st := ctlStatus()
	for _, role := range []manifest.Role{manifest.RoleAdmin, manifest.RoleViewer} {
		out := string(renderWidgets(st, everyWidget(), widgetCtx{Role: role, Container: "ua-api-gateway", NodeName: "audit-host"}))
		if !strings.Contains(out, "plugin-slot") {
			t.Fatalf("no slot rendered:\n%s", out)
		}
		if bad := consentInsideSlot(t, out); len(bad) > 0 {
			t.Errorf("%s: host consent inside a plugin slot: %v\n%s", role, bad, out)
		}
		mustNotContain(t, out, `name="nonce"`, `name="confirmed"`, `name="typed_host"`)
	}

	e, m := confirmEnv(t, ctlStatus())
	m.actionFn = func(protocol.UIActionRequest) (protocol.ActionResult, error) {
		return protocol.ActionResult{OK: true, Message: "ok", Widgets: everyWidget()[1:4]}, nil
	}
	a := e.as(RoleAdmin)
	dlg := a.hx(http.MethodGet, stopURL, nil).Body.String()
	res := a.hx(http.MethodPost, "/plugins/action", dialogForm(t, dlg)).Body.String()
	page := a.get(stopURL)
	for name, doc := range map[string]string{"pc-body": dlg, "pc-result": res, "page": page} {
		if bad := consentInsideSlot(t, doc); len(bad) > 0 {
			t.Errorf("%s: %v", name, bad)
		}
	}
	mustContain(t, dlg, "pw-run", "pw-host-mark")
	mustContain(t, res, "pw-run", "plugin-slot")

	root, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	var dialog *html.Node
	var find func(*html.Node)
	find = func(n *html.Node) {
		for _, a := range n.Attr {
			if a.Key == "id" && a.Val == "plugin-confirm" {
				dialog = n
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			find(c)
		}
	}
	find(root)
	if dialog == nil || dialog.Data != "dialog" || dialog.Parent == nil || dialog.Parent.Data != "body" {
		t.Fatalf("#plugin-confirm must be a <dialog> directly under <body>: %+v", dialog)
	}
	mustContain(t, page, `<dialog id="plugin-confirm" class="sheet-dialog pc-dialog" aria-labelledby="pc-title">`)

	err = fs.WalkDir(templatesFS, "templates", func(p string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return err
		}
		b, _ := fs.ReadFile(templatesFS, p)
		if strings.Contains(string(b), "data-confirm") {
			t.Errorf("%s contains data-confirm", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDialogCSSAndScript(t *testing.T) {
	css := styleCSS(t)
	if strings.Contains(css, "dh-actions") {
		t.Error("drawer-header plugin rules are still in style.css")
	}
	for _, want := range []string{
		".plugin-slot .pw-host-mark,.plugin-slot .pw-run{display:none}",
		".pc-dialog{width:100%; max-width:100%; margin:auto 0 0;",
		".drawer-actions .plugin-slot-host,.drawer-actions .plugin-slot,.drawer-actions .plugin-widget{display:contents}",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("style.css missing %q", want)
		}
	}
	b, err := assetsFS.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{
		"closest('a[data-plugin-confirm]')", "form[data-plugin-confirm]", "dlg.showModal()", "'plugin-action-done'", "'plugin-refresh'",
		"htmx:responseError", "htmx:sendError", "could not be loaded", "f.requestSubmit()",
		"swPluginContainerSlots(actionRow,body,d.name,d.state||'')", "pc pc-error",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
	if strings.Contains(js, "dh-actions") || strings.Contains(js, "data-confirm") {
		t.Error("app.js still places plugin actions in the drawer header or reads data-confirm")
	}
}
