package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

type fakeErrorsAPI struct {
	mu       sync.Mutex
	calls    int
	queries  []core.ErrorQuery
	groups   []core.ErrorGroup
	details  map[string]core.ErrorDetail
	crashes  []core.CrashInfo
	reports  map[string]core.CrashReport
	err      error
	crashErr error
}

func (f *fakeErrorsAPI) hit() {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
}

func (f *fakeErrorsAPI) Groups(q core.ErrorQuery) ([]core.ErrorGroup, error) {
	f.hit()
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []core.ErrorGroup
	for _, g := range f.groups {
		if q.Host != "" && !containsString(g.Hosts, q.Host) {
			continue
		}
		if q.Component != "" && g.Component != q.Component && !strings.HasPrefix(g.Component, q.Component+":") {
			continue
		}
		out = append(out, g)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (f *fakeErrorsAPI) Get(id string) (core.ErrorDetail, error) {
	f.hit()
	if f.err != nil {
		return core.ErrorDetail{}, f.err
	}
	d, ok := f.details[id]
	if !ok {
		return d, fmt.Errorf("error %s: %w", id, core.ErrNotFound)
	}
	return d, nil
}

func (f *fakeErrorsAPI) Crashes() ([]core.CrashInfo, error) {
	f.hit()
	if f.err != nil {
		return nil, f.err
	}
	if f.crashErr != nil {
		return nil, f.crashErr
	}
	return f.crashes, nil
}

func (f *fakeErrorsAPI) Crash(name string) (core.CrashReport, error) {
	f.hit()
	if f.err != nil {
		return core.CrashReport{}, f.err
	}
	c, ok := f.reports[name]
	if !ok {
		return c, fmt.Errorf("crash %s: %w", name, core.ErrNotFound)
	}
	return c, nil
}

func (f *fakeErrorsAPI) Report([]core.ErrorRecord) error { return nil }

func (f *fakeErrorsAPI) lastQuery() core.ErrorQuery {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queries) == 0 {
		return core.ErrorQuery{}
	}
	return f.queries[0]
}

func containsString(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func sampleErrors() *fakeErrorsAPI {
	now := time.Now().UTC()
	older := core.ErrorGroup{ErrID: "aaaaaaaaaaaa", Component: "daemon", Level: "WARN", Msg: "older failure", Hosts: []string{"alpha"}, Count: 3, First: now.Add(-3 * time.Hour), Last: now.Add(-2 * time.Hour)}
	newer := core.ErrorGroup{ErrID: "bbbbbbbbbbbb", Component: "plugin:disk", Level: "ERROR", Msg: "newer panic", Hosts: []string{"alpha"}, Count: 1, First: now.Add(-time.Minute), Last: now.Add(-time.Minute), Panic: true}
	latest := core.ErrorRecord{Time: now.Format(time.RFC3339Nano), Level: "ERROR", Component: "plugin:disk", ErrID: "bbbbbbbbbbbb", Msg: "newer panic",
		Fields: map[string]string{"stderr_tail": "TAIL-LINE-1\nTAIL-LINE-2", "plugin": "disk"}, Stack: "goroutine 1 [running]:\nmain.boom()", Host: "alpha", Version: "0.8.0", Count: 1}
	return &fakeErrorsAPI{
		groups:  []core.ErrorGroup{newer, older},
		details: map[string]core.ErrorDetail{"bbbbbbbbbbbb": {Group: newer, Latest: latest, Recent: []core.ErrorRecord{latest}}},
		crashes: []core.CrashInfo{{Name: "crash-20261211T101010.000Z.json", Time: now.Format(time.RFC3339), Process: "trinetra", Source: "panic", Msg: "crash message"}},
		reports: map[string]core.CrashReport{"crash-20261211T101010.000Z.json": {Time: now.Format(time.RFC3339), Process: "trinetra", Source: "panic", Record: latest, Stacks: "goroutine 7 [chan receive]:"}},
	}
}

func errorsTestServer(t *testing.T, api core.ErrorsAPI) (http.Handler, UserStore, SessionStore) {
	t.Helper()
	d, users, sessions := rbacTestDeps(t)
	if api != nil {
		d.Errors = func() core.ErrorsAPI { return api }
	}
	return newHandler(d), users, sessions
}

func getAs(t *testing.T, h http.Handler, users UserStore, sessions SessionStore, role Role, target string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, seedSignedInRequest(t, users, sessions, role, http.MethodGet, target))
	return rr
}

func TestErrorsPageListsGroupsNewestFirst(t *testing.T) {
	h, users, sessions := errorsTestServer(t, sampleErrors())
	rr := getAs(t, h, users, sessions, RoleAdmin, "/errors")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	i, j := strings.Index(body, "newer panic"), strings.Index(body, "older failure")
	if i < 0 || j < 0 || i > j {
		t.Fatalf("groups not newest first (newer=%d older=%d)", i, j)
	}
	for _, want := range []string{`href="/errors/bbbbbbbbbbbb"`, `href="/errors/aaaaaaaaaaaa"`, "plugin:disk", ">panic<", `href="/errors/crash/crash-20261211T101010.000Z.json"`, "crash message"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q", want)
		}
	}
}

func TestErrorsPageFilters(t *testing.T) {
	cases := []struct {
		query string
		since time.Duration
		all   bool
	}{
		{"", 24 * time.Hour, false},
		{"?since=1h", time.Hour, false},
		{"?since=7d", 7 * 24 * time.Hour, false},
		{"?since=all", 0, true},
		{"?since=bogus", 24 * time.Hour, false},
	}
	for _, c := range cases {
		api := sampleErrors()
		h, users, sessions := errorsTestServer(t, api)
		before := time.Now()
		if rr := getAs(t, h, users, sessions, RoleAdmin, "/errors"+c.query); rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d", c.query, rr.Code)
		}
		q := api.lastQuery()
		if c.all {
			if !q.Since.IsZero() {
				t.Errorf("%s: Since = %v, want zero", c.query, q.Since)
			}
			continue
		}
		want := before.Add(-c.since)
		if d := q.Since.Sub(want); d < -time.Second || d > 2*time.Second {
			t.Errorf("%s: Since = %v, want about %v", c.query, q.Since, want)
		}
	}

	api := sampleErrors()
	h, users, sessions := errorsTestServer(t, api)
	getAs(t, h, users, sessions, RoleAdmin, "/errors?component=plugin&host=alpha")
	if q := api.lastQuery(); q.Component != "plugin" || q.Host != "alpha" {
		t.Errorf("query = %+v, want component plugin and host alpha", q)
	}
}

func TestErrorsPagePaginates(t *testing.T) {
	api := &fakeErrorsAPI{}
	now := time.Now()
	for i := 0; i < 120; i++ {
		api.groups = append(api.groups, core.ErrorGroup{ErrID: fmt.Sprintf("%012x", i), Component: "daemon", Msg: fmt.Sprintf("msg-%03d", i), Hosts: []string{"h"}, Count: 1, Last: now.Add(-time.Duration(i) * time.Minute)})
	}
	h, users, sessions := errorsTestServer(t, api)
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors?page=2").Body.String()
	if !strings.Contains(body, "msg-050") || !strings.Contains(body, "msg-099") || strings.Contains(body, "msg-049") || strings.Contains(body, "msg-100") {
		t.Errorf("page 2 should hold groups 50 to 99")
	}
	if !strings.Contains(body, `href="/errors?page=3"`) || !strings.Contains(body, `href="/errors">Prev`) {
		t.Errorf("page 2 should link to pages 1 and 3")
	}
}

func TestErrorsPageEscapes(t *testing.T) {
	api := sampleErrors()
	evil := "<img src=x onerror=1>"
	api.groups[0].Msg = evil
	d := api.details["bbbbbbbbbbbb"]
	d.Msg = evil
	d.Latest.Msg = evil
	d.Latest.Stack = evil
	d.Latest.Fields["stderr_tail"] = evil
	api.details["bbbbbbbbbbbb"] = d
	h, users, sessions := errorsTestServer(t, api)
	for _, target := range []string{"/errors", "/errors/bbbbbbbbbbbb"} {
		body := getAs(t, h, users, sessions, RoleAdmin, target).Body.String()
		if strings.Contains(body, evil) {
			t.Errorf("%s: raw markup in body", target)
		}
		if !strings.Contains(body, "&lt;img src=x onerror=1&gt;") {
			t.Errorf("%s: escaped message missing", target)
		}
	}
}

func TestErrorsPageCutsLongMessages(t *testing.T) {
	api := sampleErrors()
	api.groups[0].Msg = strings.Repeat("x", 300)
	h, users, sessions := errorsTestServer(t, api)
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String()
	if strings.Contains(body, strings.Repeat("x", 201)) || !strings.Contains(body, strings.Repeat("x", 200)) {
		t.Error("list message should be cut to 200 characters")
	}
}

func TestErrorDetailShowsStackAndTails(t *testing.T) {
	h, users, sessions := errorsTestServer(t, sampleErrors())
	rr := getAs(t, h, users, sessions, RoleAdmin, "/errors/bbbbbbbbbbbb")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	body := rr.Body.String()
	for _, want := range []string{"stderr_tail", "TAIL-LINE-1\nTAIL-LINE-2</pre>", "goroutine 1 [running]:\nmain.boom()</pre>", "0.8.0", "plugin:disk"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail missing %q", want)
		}
	}
}

func TestErrorDetailBadIDIs404(t *testing.T) {
	api := sampleErrors()
	h, users, sessions := errorsTestServer(t, api)
	for _, id := range []string{"BBBBBBBBBBBB", "bbbbbbbbbbb", "bbbbbbbbbbbbb", "..%2Fjournal", "zzzzzzzzzzzz"} {
		if rr := getAs(t, h, users, sessions, RoleAdmin, "/errors/"+id); rr.Code != http.StatusNotFound {
			t.Errorf("/errors/%s = %d, want 404", id, rr.Code)
		}
	}
	if api.calls != 0 {
		t.Errorf("api called %d times for bad ids", api.calls)
	}
}

func TestErrorDetailUnknownIs404(t *testing.T) {
	h, users, sessions := errorsTestServer(t, sampleErrors())
	if rr := getAs(t, h, users, sessions, RoleAdmin, "/errors/cccccccccccc"); rr.Code != http.StatusNotFound {
		t.Errorf("unknown id = %d, want 404", rr.Code)
	}
}

func TestCrashNameIsValidated(t *testing.T) {
	api := sampleErrors()
	h, users, sessions := errorsTestServer(t, api)
	for _, name := range []string{"journal.jsonl", "crash-..json", "crash-x.json", "..%2Fcrash-1.json"} {
		if rr := getAs(t, h, users, sessions, RoleAdmin, "/errors/crash/"+name); rr.Code != http.StatusNotFound {
			t.Errorf("crash %s = %d, want 404", name, rr.Code)
		}
	}
	if api.calls != 0 {
		t.Errorf("api called %d times for bad names", api.calls)
	}
	if rr := getAs(t, h, users, sessions, RoleAdmin, "/errors/crash/crash-20261211T111111.000Z.json"); rr.Code != http.StatusNotFound {
		t.Errorf("unknown crash = %d, want 404", rr.Code)
	}
	rr := getAs(t, h, users, sessions, RoleAdmin, "/errors/crash/crash-20261211T101010.000Z.json")
	if rr.Code != http.StatusOK {
		t.Fatalf("crash page = %d", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "<details") || !strings.Contains(body, "goroutine 7 [chan receive]:</pre>") {
		t.Errorf("crash page should show stacks in a pre inside details")
	}
}

func TestErrorsPageWithoutJournal(t *testing.T) {
	const msg = "The error journal is not available on this daemon."
	h, users, sessions := errorsTestServer(t, nil)
	for _, target := range []string{"/errors", "/errors/bbbbbbbbbbbb", "/errors/crash/crash-20261211T101010.000Z.json"} {
		rr := getAs(t, h, users, sessions, RoleAdmin, target)
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), msg) {
			t.Errorf("nil Errors %s: status %d, message present %v", target, rr.Code, strings.Contains(rr.Body.String(), msg))
		}
	}
	old := &fakeErrorsAPI{err: errors.New(`control: unknown method "Errors.Groups"`)}
	h, users, sessions = errorsTestServer(t, old)
	rr := getAs(t, h, users, sessions, RoleAdmin, "/errors")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), msg) {
		t.Errorf("old daemon: status %d", rr.Code)
	}
}

func TestHostFilterShownOnlyWithSeveralHosts(t *testing.T) {
	api := sampleErrors()
	h, users, sessions := errorsTestServer(t, api)
	if body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String(); strings.Contains(body, `name="host"`) {
		t.Error("host filter shown with one host")
	}
	api.groups[1].Hosts = []string{"beta"}
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String()
	if !strings.Contains(body, `name="host"`) || !strings.Contains(body, `value="beta"`) {
		t.Error("host filter missing with two hosts")
	}
	body = getAs(t, h, users, sessions, RoleAdmin, "/errors?host=beta").Body.String()
	if !strings.Contains(body, `value="alpha"`) || !strings.Contains(body, `value="beta" selected`) {
		t.Error("host filter should still list every host while one is selected")
	}
}

const fakeSecret = "ghp_16C7e42F292c6912E7710c838347Ae178B4a"

func TestLevelBadgeEverywhere(t *testing.T) {
	api := sampleErrors()
	now := time.Now()
	api.groups = append(api.groups, core.ErrorGroup{ErrID: "cccccccccccc", Component: "web", Level: "ERROR", Msg: "plain error", Hosts: []string{"alpha"}, Count: 1, Last: now.Add(-3 * time.Hour)})
	h, users, sessions := errorsTestServer(t, api)
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String()
	for _, want := range []string{`<span class="badge crit">panic</span>`, `<span class="badge warn">error</span>`, `<span class="badge">warning</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("list missing %s", want)
		}
	}
	if n := strings.Count(body, `<td class="err-lvl"`); n != 3 {
		t.Errorf("list has %d level cells, want one per row (3)", n)
	}
	body = getAs(t, h, users, sessions, RoleAdmin, "/errors/bbbbbbbbbbbb").Body.String()
	if strings.Contains(body, ">ERROR<") || strings.Contains(body, ">WARN<") {
		t.Error("detail shows an upper-case level")
	}
	if !strings.Contains(body, `<span class="badge crit">panic</span>`) {
		t.Error("detail missing the panic badge")
	}
}

func TestCrashListReadErrorShown(t *testing.T) {
	api := sampleErrors()
	api.crashErr = errors.New("open /var/lib/trinetra/errors: permission denied\x1b[31m " + fakeSecret)
	h, users, sessions := errorsTestServer(t, api)
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String()
	if !strings.Contains(body, "Couldn't read crash reports") || !strings.Contains(body, "permission denied") {
		t.Error("crash read failure not shown")
	}
	if strings.Contains(body, "No crash reports") {
		t.Error("crash read failure shown as no crash reports")
	}
	if strings.Contains(body, fakeSecret) || strings.Contains(body, "\x1b") {
		t.Error("crash read error not sanitized")
	}
}

func TestErrorsPageReadErrSanitized(t *testing.T) {
	api := &fakeErrorsAPI{err: errors.New("scan journal: bad line \x00\x1b token " + fakeSecret)}
	h, users, sessions := errorsTestServer(t, api)
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors").Body.String()
	if !strings.Contains(body, "scan journal: bad line") {
		t.Error("list read error not shown")
	}
	if strings.Contains(body, fakeSecret) || strings.Contains(body, "\x00") || strings.Contains(body, "\x1b") {
		t.Error("list read error not sanitized")
	}
}

func TestErrorDetailAndCrashOnOldDaemon(t *testing.T) {
	old := &fakeErrorsAPI{err: errors.New(`control: unknown method "Errors.Get"`)}
	h, users, sessions := errorsTestServer(t, old)
	for _, target := range []string{"/errors/bbbbbbbbbbbb", "/errors/crash/crash-20261211T101010.000Z.json"} {
		rr := getAs(t, h, users, sessions, RoleAdmin, target)
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "The error journal is not available on this daemon.") {
			t.Errorf("old daemon %s: status %d", target, rr.Code)
		}
	}
}

func TestErrorDetailShowsOriginID(t *testing.T) {
	api := sampleErrors()
	d := api.details["bbbbbbbbbbbb"]
	d.Latest.Fields = map[string]string{"node_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "origin_err_id": "0123456789ab"}
	api.details["bbbbbbbbbbbb"] = d
	h, users, sessions := errorsTestServer(t, api)
	body := getAs(t, h, users, sessions, RoleAdmin, "/errors/bbbbbbbbbbbb").Body.String()
	if !strings.Contains(body, `origin id <span class="mono">0123456789ab</span>`) {
		t.Errorf("no origin id:\n%s", body)
	}
	d.Latest.Fields = map[string]string{"origin_err_id": "<b>x</b>"}
	api.details["bbbbbbbbbbbb"] = d
	if body := getAs(t, h, users, sessions, RoleAdmin, "/errors/bbbbbbbbbbbb").Body.String(); strings.Contains(body, "origin id <") {
		t.Errorf("invalid origin id shown")
	}
	api = sampleErrors()
	h, users, sessions = errorsTestServer(t, api)
	if body := getAs(t, h, users, sessions, RoleAdmin, "/errors/bbbbbbbbbbbb").Body.String(); strings.Contains(body, "origin id") {
		t.Errorf("origin id shown without one")
	}
}
