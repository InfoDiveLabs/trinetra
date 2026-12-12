package web

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	errorsPageSize     = 50
	errorsMsgCut       = 200
	errorsUnavailable  = "The error journal is not available on this daemon."
	errorsDefaultSince = "24h"
)

var (
	errIDRE     = regexp.MustCompile(`^[0-9a-f]{12}$`)
	crashNameRE = regexp.MustCompile(`^crash-[0-9]{8}T[0-9]{6}\.[0-9]{3}Z\.json$`)
	errorsSince = []struct {
		key string
		d   time.Duration
	}{{"1h", time.Hour}, {"24h", 24 * time.Hour}, {"7d", 7 * 24 * time.Hour}, {"all", 0}}
)

// ErrorGroupRow is one row of the groups table.
type ErrorGroupRow struct {
	ErrID, Component, Msg        string
	LevelWord, LevelClass        string
	Hosts                        string
	HostList                     []string
	Count                        int
	LastText, LastAgo, FirstText string
	Panic                        bool
	// Members are the plugins behind a collapsed row, each with its own group page.
	Members []ErrorMember
}

// ErrorMember is one plugin's group inside a collapsed row.
type ErrorMember struct{ Name, ErrID string }

// CrashRow is one row of the crash reports table.
type CrashRow struct {
	Name, TimeText, Process, Source, Msg string
}

// ErrorsOption is a filter choice.
type ErrorsOption struct {
	Value, Label, Href string
	On                 bool
}

// ErrorsPageData is what templates/errors.html renders against.
type ErrorsPageData struct {
	PageData
	Unavailable string
	ReadErr     string
	CrashErr    string
	Since       string
	Component   string
	Host        string
	SinceOpts   []ErrorsOption
	Components  []ErrorsOption
	Hosts       []ErrorsOption
	Rows        []ErrorGroupRow
	Total       int
	Page        int
	TotalPages  int
	PrevHref    string
	NextHref    string
	Crashes     []CrashRow
	Hooks       rowHooksView
}

// ErrorField is one field of a record.
type ErrorField struct{ Key, Value string }

// ErrorRecordView is one journal record formatted for display.
type ErrorRecordView struct {
	TimeText, Host, Version, Msg, Stack string
	LevelWord, LevelClass               string
	Count                               int
	Short, Long                         []ErrorField
}

// ErrorDetailData is what templates/error_detail.html renders against.
type ErrorDetailData struct {
	PageData
	Unavailable string
	Group       ErrorGroupRow
	FullMsg     string
	OriginID    string
	Latest      ErrorRecordView
	Recent      []ErrorRecordView
	Crash       *CrashDetailView
	Actions     rowHookRow
}

// CrashDetailView is one crash report formatted for display.
type CrashDetailView struct {
	Name, TimeText, Process, Source, Version, Uptime, ConfigHash, Stacks string
	Record                                                               ErrorRecordView
}

func errorsAPIFrom(d Deps) core.ErrorsAPI {
	if d.Errors == nil {
		return nil
	}
	return d.Errors()
}

func isUnknownMethod(err error) bool {
	return err != nil && strings.Contains(err.Error(), "unknown method")
}

func errTimeText(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(time.Local).Format("2006-01-02 15:04:05")
}

func recTimeText(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return orDash(s)
	}
	return errTimeText(t)
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func levelBadge(level string, panic bool) (word, class string) {
	switch {
	case panic:
		return "panic", "crit"
	case level == errlog.LevelError:
		return "error", "warn"
	}
	return "warning", ""
}

func sanitizeErr(err error) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, errlog.RedactSecrets(err.Error()))
	return cutRunes(strings.TrimSpace(s), 300)
}

var pluginMsgRE = regexp.MustCompile(`^plugin ([A-Za-z0-9_.-]+): (.+)$`)

// collapseRepeats merges groups whose message differs only by the plugin it names ("plugin a: x", "plugin b: x") into one row, so a warning every plugin shares does not bury the one that matters.
func collapseRepeats(groups []core.ErrorGroup) []ErrorGroupRow {
	byRest := map[string][]int{}
	for i, g := range groups {
		if m := pluginMsgRE.FindStringSubmatch(g.Msg); m != nil {
			byRest[m[2]] = append(byRest[m[2]], i)
		}
	}
	merged := map[int]bool{}
	var rows []ErrorGroupRow
	for i, g := range groups {
		if merged[i] {
			continue
		}
		m := pluginMsgRE.FindStringSubmatch(g.Msg)
		if m == nil || len(byRest[m[2]]) < 2 {
			rows = append(rows, newErrorGroupRow(g))
			continue
		}
		idx := byRest[m[2]]
		row := newErrorGroupRow(g)
		row.Count = 0
		row.Component = "plugins"
		row.Msg = fmt.Sprintf("%d plugins: %s", len(idx), cutRunes(m[2], errorsMsgCut))
		row.Members = nil
		row.HostList = nil
		seen := map[string]bool{}
		for _, j := range idx {
			merged[j] = true
			mg := groups[j]
			row.Count += mg.Count
			row.Panic = row.Panic || mg.Panic
			if mg.Last.After(g.Last) {
				row.LastText, row.LastAgo = errTimeText(mg.Last), agoText(mg.Last.Unix())
			}
			if mg.First.Before(g.First) {
				row.FirstText = errTimeText(mg.First)
			}
			for _, h := range mg.Hosts {
				if !seen[h] {
					seen[h] = true
					row.HostList = append(row.HostList, h)
				}
			}
			row.Members = append(row.Members, ErrorMember{Name: pluginMsgRE.FindStringSubmatch(mg.Msg)[1], ErrID: mg.ErrID})
		}
		row.Hosts = strings.Join(row.HostList, ", ")
		rows = append(rows, row)
	}
	return rows
}

func newErrorGroupRow(g core.ErrorGroup) ErrorGroupRow {
	word, class := levelBadge(g.Level, g.Panic)
	return ErrorGroupRow{
		ErrID:      g.ErrID,
		Component:  g.Component,
		LevelWord:  word,
		LevelClass: class,
		Msg:        cutRunes(g.Msg, errorsMsgCut),
		Hosts:      strings.Join(g.Hosts, ", "),
		HostList:   g.Hosts,
		Count:      g.Count,
		LastText:   errTimeText(g.Last),
		LastAgo:    agoText(g.Last.Unix()),
		FirstText:  errTimeText(g.First),
		Panic:      g.Panic,
	}
}

func newErrorRecordView(r core.ErrorRecord) ErrorRecordView {
	v := ErrorRecordView{TimeText: recTimeText(r.Time), Host: r.Host, Version: r.Version, Msg: r.Msg, Stack: r.Stack, Count: r.Count}
	v.LevelWord, v.LevelClass = levelBadge(r.Level, r.Stack != "")
	keys := make([]string, 0, len(r.Fields))
	for k := range r.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := ErrorField{Key: k, Value: r.Fields[k]}
		if strings.HasSuffix(k, "_tail") || strings.Contains(f.Value, "\n") || len(f.Value) > 80 {
			v.Long = append(v.Long, f)
		} else {
			v.Short = append(v.Short, f)
		}
	}
	return v
}

type errorsQuery struct {
	since, component, host string
	page                   int
}

func parseErrorsQuery(r *http.Request) errorsQuery {
	v := r.URL.Query()
	q := errorsQuery{since: errorsDefaultSince, component: strings.TrimSpace(v.Get("component")), host: strings.TrimSpace(v.Get("host"))}
	for _, s := range errorsSince {
		if v.Get("since") == s.key {
			q.since = s.key
		}
	}
	q.page, _ = strconv.Atoi(v.Get("page"))
	if q.page < 1 {
		q.page = 1
	}
	return q
}

func (q errorsQuery) href(since string, page int) string {
	v := url.Values{}
	if since != errorsDefaultSince {
		v.Set("since", since)
	}
	if q.component != "" {
		v.Set("component", q.component)
	}
	if q.host != "" {
		v.Set("host", q.host)
	}
	if page > 1 {
		v.Set("page", strconv.Itoa(page))
	}
	if len(v) == 0 {
		return "/errors"
	}
	return "/errors?" + v.Encode()
}

func (q errorsQuery) core(now time.Time) core.ErrorQuery {
	cq := core.ErrorQuery{Component: q.component, Host: q.host}
	for _, s := range errorsSince {
		if s.key == q.since && s.d > 0 {
			cq.Since = now.Add(-s.d)
		}
	}
	return cq
}

func errorsFacets(groups []core.ErrorGroup, q errorsQuery) (comps, hosts []ErrorsOption) {
	cset, hset := map[string]bool{}, map[string]bool{}
	for _, g := range groups {
		cset[g.Component] = true
		if i := strings.IndexByte(g.Component, ':'); i > 0 {
			cset[g.Component[:i]] = true
		}
		for _, h := range g.Hosts {
			hset[h] = true
		}
	}
	if q.component != "" {
		cset[q.component] = true
	}
	if q.host != "" {
		hset[q.host] = true
	}
	opts := func(set map[string]bool, cur string) []ErrorsOption {
		out := make([]ErrorsOption, 0, len(set))
		for k := range set {
			out = append(out, ErrorsOption{Value: k, Label: k, On: k == cur})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Value < out[j].Value })
		return out
	}
	return opts(cset, q.component), opts(hset, q.host)
}

func buildErrorsPageData(r *http.Request, d Deps) ErrorsPageData {
	q := parseErrorsQuery(r)
	data := ErrorsPageData{
		PageData:  newPageData(r, d, "Errors", "Errors and panics recorded by the daemon, the web UI and plugins"),
		Since:     q.since,
		Component: q.component,
		Host:      q.host,
	}
	for _, s := range errorsSince {
		data.SinceOpts = append(data.SinceOpts, ErrorsOption{Value: s.key, Label: s.key, Href: q.href(s.key, 1), On: s.key == q.since})
	}
	api := errorsAPIFrom(d)
	if api == nil {
		data.Unavailable = errorsUnavailable
		return data
	}
	cq := q.core(time.Now())
	groups, err := api.Groups(cq)
	if isUnknownMethod(err) {
		data.Unavailable = errorsUnavailable
		return data
	}
	if err != nil {
		data.ReadErr = sanitizeErr(err)
	}
	facets := groups
	if err == nil && (q.component != "" || q.host != "") {
		facets, _ = api.Groups(core.ErrorQuery{Since: cq.Since})
	}
	data.Components, data.Hosts = errorsFacets(facets, q)

	rows := collapseRepeats(groups)
	data.Total = len(rows)
	data.TotalPages = max(1, (len(rows)+errorsPageSize-1)/errorsPageSize)
	data.Page = min(q.page, data.TotalPages)
	data.Rows = errorsPageRows(rows, data.Page)
	if data.Page > 1 {
		data.PrevHref = q.href(q.since, data.Page-1)
	}
	if data.Page < data.TotalPages {
		data.NextHref = q.href(q.since, data.Page+1)
	}

	data.Hooks = rowHooksLocal(r, d, "error", errorRowRefs(data.Rows))
	if data.Hooks.Reload != "" && r.URL.RawQuery != "" {
		data.Hooks.Reload += "&" + r.URL.RawQuery
		if data.Hooks.Refresh != "" {
			data.Hooks.Refresh = data.Hooks.Reload
		}
	}

	crashes, err := api.Crashes()
	if err != nil {
		data.CrashErr = sanitizeErr(err)
	}
	for _, c := range crashes {
		data.Crashes = append(data.Crashes, CrashRow{Name: c.Name, TimeText: recTimeText(c.Time), Process: c.Process, Source: c.Source, Msg: cutRunes(c.Msg, errorsMsgCut)})
	}
	return data
}

func errorsPageRows(rows []ErrorGroupRow, page int) []ErrorGroupRow {
	pages := max(1, (len(rows)+errorsPageSize-1)/errorsPageSize)
	start := (min(max(page, 1), pages) - 1) * errorsPageSize
	return rows[start:min(start+errorsPageSize, len(rows))]
}

// errorRowCells answers a rowcells request for the errors table with the rows the page shows for the same query.
func errorRowCells(w http.ResponseWriter, r *http.Request, d Deps) {
	if currentRole(r) != "admin" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var rows []protocol.RowRef
	if api := errorsAPIFrom(d); api != nil {
		q := parseErrorsQuery(r)
		if groups, err := api.Groups(q.core(time.Now())); err == nil {
			rows = errorRowRefs(errorsPageRows(collapseRepeats(groups), q.page))
		}
	}
	writeRowCells(w, rowHooksLocal(r, d, "error", rows), rows)
}

// errorOrigin joins the hosts a group was seen on, cut at a host boundary to fit a widget string.
func errorOrigin(hosts []string) string {
	out := ""
	for _, h := range hosts {
		next := h
		if out != "" {
			next = out + "," + h
		}
		if len(next) > protocol.MaxWidgetString {
			break
		}
		out = next
	}
	return out
}

func errorRowRefs(rows []ErrorGroupRow) []protocol.RowRef {
	out := make([]protocol.RowRef, 0, len(rows))
	for _, row := range rows {
		out = append(out, protocol.RowRef{Key: row.ErrID, Name: row.Component, Origin: errorOrigin(row.HostList)})
	}
	return out
}

func renderErrorsTemplate(w http.ResponseWriter, page string, data any) {
	tmpl, err := template.New("base.html").Funcs(funcMap).
		ParseFS(templatesFS, "templates/base.html", "templates/"+page, "templates/plugin_widgets.html", "templates/plugin_rowhooks.html")
	if err == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		err = tmpl.ExecuteTemplate(w, "base.html", data)
	}
	if err != nil {
		webLog.Errorf("web: errors page render: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func errorsPageHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		renderErrorsTemplate(w, "errors.html", buildErrorsPageData(r, d))
	}
}

func errorDetailPageData(r *http.Request, d Deps, title string) ErrorDetailData {
	pd := newPageData(r, d, title, "")
	pd.Active = "/errors"
	return ErrorDetailData{PageData: pd}
}

func errorDetailHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !errIDRE.MatchString(id) {
			renderNotFound(w, r, d, "No such error.")
			return
		}
		data := errorDetailPageData(r, d, "Error "+id)
		api := errorsAPIFrom(d)
		if api == nil {
			data.Unavailable = errorsUnavailable
			renderErrorsTemplate(w, "error_detail.html", data)
			return
		}
		det, err := api.Get(id)
		switch {
		case isUnknownMethod(err):
			data.Unavailable = errorsUnavailable
			renderErrorsTemplate(w, "error_detail.html", data)
			return
		case errors.Is(err, core.ErrNotFound):
			renderNotFound(w, r, d, "No such error.")
			return
		case err != nil:
			webLog.Warnf("web: errors page: read %s: %v", id, err)
			http.Error(w, "the error journal could not be read", http.StatusBadGateway)
			return
		}
		data.Sub = det.Component
		data.Group = newErrorGroupRow(det.Group)
		data.FullMsg = det.Msg
		data.Latest = newErrorRecordView(det.Latest)
		if o := det.Latest.Fields["origin_err_id"]; errIDRE.MatchString(o) {
			data.OriginID = o
		}
		if data.Latest.Msg == det.Msg {
			data.Latest.Msg = ""
		}
		for _, rec := range det.Recent {
			data.Recent = append(data.Recent, newErrorRecordView(rec))
		}
		data.Actions = rowHooksLocal(r, d, "error", errorRowRefs([]ErrorGroupRow{data.Group})).Row(id)
		renderErrorsTemplate(w, "error_detail.html", data)
	}
}

func crashPageHandler(d Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !crashNameRE.MatchString(name) {
			renderNotFound(w, r, d, "No such crash report.")
			return
		}
		data := errorDetailPageData(r, d, "Crash report")
		api := errorsAPIFrom(d)
		if api == nil {
			data.Unavailable = errorsUnavailable
			renderErrorsTemplate(w, "error_detail.html", data)
			return
		}
		c, err := api.Crash(name)
		switch {
		case isUnknownMethod(err):
			data.Unavailable = errorsUnavailable
			renderErrorsTemplate(w, "error_detail.html", data)
			return
		case err != nil && strings.Contains(err.Error(), "not a crash report name"), errors.Is(err, core.ErrNotFound):
			renderNotFound(w, r, d, "No such crash report.")
			return
		case err != nil:
			webLog.Warnf("web: errors page: read %s: %v", name, err)
			http.Error(w, "the error journal could not be read", http.StatusBadGateway)
			return
		}
		data.Sub = c.Process + " " + c.Source
		data.Crash = &CrashDetailView{
			Name:       name,
			TimeText:   recTimeText(c.Time),
			Process:    c.Process,
			Source:     c.Source,
			Version:    c.Version,
			Uptime:     (time.Duration(c.UptimeSec) * time.Second).String(),
			ConfigHash: c.ConfigHash,
			Stacks:     c.Stacks,
			Record:     newErrorRecordView(c.Record),
		}
		renderErrorsTemplate(w, "error_detail.html", data)
	}
}
