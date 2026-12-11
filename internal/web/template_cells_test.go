package web

import (
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const emptyCellHTML = `<span class="note mono">-</span>`

var (
	tdRE          = regexp.MustCompile(`(?s)<td([^>]*)>(.*?)</td>`)
	actionRE      = regexp.MustCompile(`(?s)\{\{-?\s*(\w+)?[^}]*?-?\}\}`)
	tagRE         = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9]*)([^>]*?)(/?)>`)
	bareElseRE    = regexp.MustCompile(`\{\{\s*else\s*\}\}\s*(?:--|-|—)\s*\{\{\s*end`)
	dashSpanRE    = regexp.MustCompile(`<span([^>]*)>\s*(?:--|-|—)\s*</span>`)
	hiddenInputRE = regexp.MustCompile(`<input[^>]*type="hidden"[^>]*>`)
	voidTag       = map[string]bool{"br": true, "input": true, "img": true, "hr": true, "wbr": true}
	cellExempt    = []string{"card-actions", "card-title", "pick", "pw-row-actions"}
	groupMarker   = `class="cell-group"`
)

func coreTemplateCells(t *testing.T, fn func(file string, line int, attrs, body string)) {
	t.Helper()
	ents, err := fs.ReadDir(templatesFS, "templates")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ent := range ents {
		b, err := fs.ReadFile(templatesFS, "templates/"+ent.Name())
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, m := range tdRE.FindAllStringSubmatchIndex(src, -1) {
			n++
			fn(ent.Name(), 1+strings.Count(src[:m[0]], "\n"), src[m[2]:m[3]], src[m[4]:m[5]])
		}
	}
	if n < 100 {
		t.Fatalf("only %d table cells found; the walker is broken", n)
	}
}

// collapseBranches drops else-branches and marks a range body as repeating.
func collapseBranches(body string) string {
	var out strings.Builder
	var stack []bool
	skip := 0
	last := 0
	for _, m := range actionRE.FindAllStringSubmatchIndex(body, -1) {
		if skip == 0 {
			out.WriteString(body[last:m[0]])
		}
		last = m[1]
		kw := ""
		if m[2] >= 0 {
			kw = body[m[2]:m[3]]
		}
		switch kw {
		case "":
			if skip == 0 && !strings.Contains(body[m[0]:m[1]], ":=") && !strings.HasPrefix(body[m[0]:m[1]], "{{/*") {
				out.WriteString("x")
			}
		case "if", "with", "range":
			stack = append(stack, kw == "range")
		case "else":
			if skip == 0 {
				skip = 1
			}
		case "end":
			if len(stack) == 0 {
				continue
			}
			isRange := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if skip == 1 && len(stack) == 0 || skip == 1 {
				skip = 0
			}
			if isRange && skip == 0 {
				out.WriteString("<repeat/>")
			}
		}
	}
	if skip == 0 {
		out.WriteString(body[last:])
	}
	return out.String()
}

// inlineItems counts the top-level children of a cell body once its template actions are collapsed.
func inlineItems(body string) int {
	body = hiddenInputRE.ReplaceAllString(collapseBranches(body), "")
	items, depth, last := 0, 0, 0
	text := func(s string) {
		if strings.TrimSpace(strings.ReplaceAll(s, ",", "")) != "" && depth == 0 {
			items++
		}
	}
	for _, m := range tagRE.FindAllStringSubmatchIndex(body, -1) {
		text(body[last:m[0]])
		last = m[1]
		closing, name, self := body[m[2]:m[3]] == "/", strings.ToLower(body[m[4]:m[5]]), body[m[8]:m[9]] == "/"
		switch {
		case closing:
			depth--
		case self || voidTag[name]:
			if depth == 0 {
				items++
			}
		default:
			if depth == 0 {
				items++
			}
			depth++
		}
	}
	text(body[last:])
	return items
}

func TestEmptyCellOneGlyph(t *testing.T) {
	coreTemplateCells(t, func(file string, line int, attrs, body string) {
		bad := strings.Contains(body, "orDash") || bareElseRE.MatchString(body)
		for _, m := range dashSpanRE.FindAllStringSubmatch(body, -1) {
			if strings.Join(strings.Fields(m[1]), " ") != `class="note mono"` {
				bad = true
			}
		}
		if bad {
			t.Errorf("%s:%d: empty table cell is not %s", file, line, emptyCellHTML)
		}
	})
	b, _ := fs.ReadFile(templatesFS, "templates/plugin_widgets.html")
	if !strings.Contains(string(b), `{{if .Empty}}`+emptyCellHTML) {
		t.Error("plugin empty cell differs from the core empty cell")
	}
}

func TestCardCellsGroupInlineValues(t *testing.T) {
	coreTemplateCells(t, func(file string, line int, attrs, body string) {
		if strings.Contains(attrs, "colspan") {
			return
		}
		for _, c := range cellExempt {
			if strings.Contains(attrs, c) {
				return
			}
		}
		if strings.Contains(body, "<form") || strings.Contains(body, "<details") || strings.Contains(body, "meter") || strings.Contains(body, groupMarker) {
			return
		}
		if n := inlineItems(body); n > 1 {
			t.Errorf("%s:%d: cell has %d inline values and no .cell-group, so card mode spreads them", file, line, n)
		}
	})
}

var (
	whereRE = regexp.MustCompile(`:where\((?:[^()]|\([^()]*\))*\)`)
	notRE   = regexp.MustCompile(`:not\(([^()]*)\)`)
	attrRE  = regexp.MustCompile(`\[[^\]]*\]|\.[\w-]+|:[\w-]+`)
)

// classSpecificity counts class, attribute and pseudo-class parts of a simple selector, as CSS does.
func classSpecificity(sel string) int {
	sel = whereRE.ReplaceAllString(sel, "")
	n := 0
	for notRE.MatchString(sel) {
		m := notRE.FindStringSubmatch(sel)
		n += len(attrRE.FindAllString(m[1], -1))
		sel = strings.Replace(sel, m[0], "", 1)
	}
	return n + len(attrRE.FindAllString(sel, -1))
}

func TestButtonHoverBySpecificity(t *testing.T) {
	css := styleCSS(t)
	hover := ".btn:where(:not(:disabled)):hover"
	hi := strings.Index(css, hover+"{border-color:var(--faint)}")
	if hi < 0 {
		t.Fatalf("no %s rule", hover)
	}
	if strings.Contains(css, ":disabled:hover") {
		t.Error("a disabled button must have no hover rule of its own")
	}
	for _, v := range []string{".btn.primary", ".btn.danger"} {
		vi := strings.Index(css, v+"{")
		if vi < 0 {
			t.Fatalf("no %s rule", v)
		}
		if classSpecificity(hover) > classSpecificity(v) || vi < hi {
			t.Errorf("hover (%d) must not outrank %s (%d) or come after it, or an enabled variant loses its border on hover", classSpecificity(hover), v, classSpecificity(v))
		}
	}
	if classSpecificity(".btn:not(:disabled):hover") <= classSpecificity(".btn.primary") {
		t.Error("specificity helper is broken")
	}
}

// helperFedFields are template fields filled by Go helpers that can return an empty marker.
var attrValueRE = regexp.MustCompile(`="[^"]*"`)

var helperFedFields = regexp.MustCompile(`\{\{\s*\.(Delivered|SinceText|SilencedBy|Folded|Plugin|StartText|EndText|NextText|TimeText|LastText|FirstText|Expires)\s*\}\}`)

func TestHelperFedCellsRenderCoreEmptyCell(t *testing.T) {
	coreTemplateCells(t, func(file string, line int, attrs, body string) {
		if m := helperFedFields.FindString(attrValueRE.ReplaceAllString(body, `=""`)); m != "" {
			t.Errorf("%s:%d: %s can be a Go-side dash; render it through cellText", file, line, m)
		}
	})
	for _, c := range []struct{ in, want string }{
		{"", emptyCellHTML}, {"-", emptyCellHTML}, {"—", emptyCellHTML}, {"--", emptyCellHTML}, {"  ", emptyCellHTML},
		{"a<b", "a&lt;b"}, {"web1, web2", "web1, web2"},
	} {
		if got := string(cellText(c.in)); got != c.want {
			t.Errorf("cellText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCardRowKeepsInlineValuesTogether(t *testing.T) {
	css := styleCSS(t)
	if !strings.Contains(css, "table.cards td .cell-group{") {
		t.Error("style.css has no .cell-group rule for card mode")
	}
}

func TestStatValueSpacingIsConsistent(t *testing.T) {
	b, _ := fs.ReadFile(templatesFS, "templates/dashboard.html")
	if strings.Contains(string(b), `<span class="of">/ `) {
		t.Error(`dashboard stat denominator has a space after "/"`)
	}
}

func TestLeadingDigit(t *testing.T) {
	for s, want := range map[string]bool{"3": true, "3/5": true, "0.4": true, "": false, "None": false, "-2": false, " 3": false, "x1": false} {
		if got := leadingDigit(s); got != want {
			t.Errorf("leadingDigit(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestDashboardTileLimitShowsInlineMessage(t *testing.T) {
	m := newFakeManager()
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		m.offers = append(m.offers, offer(id, manifest.SlotDashboardStat, "s", manifest.RoleViewer))
	}
	m.statsFn = func(string, manifest.Role) ([]plugin.StatTile, error) {
		var out []plugin.StatTile
		for _, id := range []string{"a", "b", "c", "d", "e"} {
			out = append(out, statTile(id, "s", "T"+id, protocol.StatWidget{Value: "1"}))
		}
		return out, nil
	}
	e := newPluginEnv(t, m)
	rr := e.post(RoleViewer, "/dashboard/panels", map[string][]string{"panel": {"stat:a/s", "stat:b/s", "stat:c/s", "stat:d/s", "stat:e/s"}})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "Pick at most 4 tiles") || !strings.Contains(body, `<div class="field-err" id="panels-err" role="alert" tabindex="-1" data-focus-alert>`) ||
		!strings.Contains(body, `aria-describedby="panels-err"`) {
		t.Errorf("no inline message in the form page: %s", body)
	}
	if !strings.Contains(body, `<form method="post" action="/dashboard/panels">`) {
		t.Error("not the dashboard panels form")
	}
	for _, k := range []string{"a", "b", "c", "d", "e"} {
		if !strings.Contains(body, `value="stat:`+k+`/s" checked`) {
			t.Errorf("selection for %s not kept", k)
		}
	}
	if page := e.get(RoleViewer, "/dashboard/panels").Body.String(); strings.Contains(page, "checked") {
		t.Error("a refused save must not store anything")
	}
}

func TestTileLimitMessageTakesFocus(t *testing.T) {
	b, _ := assetsFS.ReadFile("assets/app.js")
	if !strings.Contains(string(b), "[data-focus-alert]") {
		t.Error("app.js does not focus the form error")
	}
	css := styleCSS(t)
	if !strings.Contains(css, "#plugin-panels .field-err{margin:0 0 10px}") {
		t.Error("the form error needs room above the first checkbox")
	}
}

func TestArrayEditorIsNotCapped(t *testing.T) {
	if !strings.Contains(styleCSS(t), "#integration-page textarea.cfg-lines{max-width:none}") {
		t.Error("the array editor stays capped at 420px")
	}
}
