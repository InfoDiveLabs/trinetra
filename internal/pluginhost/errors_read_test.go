package pluginhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const ghToken = "ghp_aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3z"

type readJournal struct {
	mu      sync.Mutex
	groups  []errlog.Group
	details map[string]errlog.Detail
	reads   int
	queries []errlog.Query
	block   chan struct{}
	writes  chan errlog.Record
	delay   time.Duration
	active  int
	peak    int
}

func (j *readJournal) enter() {
	j.mu.Lock()
	j.reads++
	j.active++
	j.peak = max(j.peak, j.active)
	d := j.delay
	j.mu.Unlock()
	time.Sleep(d)
}

func (j *readJournal) leave() {
	j.mu.Lock()
	j.active--
	j.mu.Unlock()
}

func (j *readJournal) Write(r errlog.Record) {
	if j.writes != nil {
		j.writes <- r
	}
}

func (j *readJournal) Groups(q errlog.Query) ([]errlog.Group, error) {
	j.enter()
	defer j.leave()
	j.mu.Lock()
	j.queries = append(j.queries, q)
	block, all := j.block, j.groups
	j.mu.Unlock()
	if block != nil {
		<-block
	}
	if q == (errlog.Query{}) {
		return all[:min(len(all), 500)], nil
	}
	var gs []errlog.Group
	for _, g := range all {
		if g.Last.Before(q.Since) || q.Component != "" && g.Component != q.Component && !strings.HasPrefix(g.Component, q.Component+":") {
			continue
		}
		if q.Limit > 0 && len(gs) == q.Limit {
			break
		}
		gs = append(gs, g)
	}
	return gs, nil
}

func (j *readJournal) Get(id string) (errlog.Detail, bool, error) {
	j.enter()
	defer j.leave()
	j.mu.Lock()
	defer j.mu.Unlock()
	d, ok := j.details[id]
	return d, ok, nil
}

func (j *readJournal) readCount() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.reads
}

type readRig struct {
	h   *Host
	reg *Registrar
	inv *fakeInv
	mu  sync.Mutex
	now time.Time
}

func newReadRig(t *testing.T, j ErrorJournal) *readRig {
	t.Helper()
	r := &readRig{reg: NewRegistrar(control.NewTokens()), inv: newFakeInv(), now: fixedNow}
	clock := func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.now
	}
	r.h = NewHost(HostDeps{Inventory: func() plugin.Inventory { return r.inv }, Registrar: r.reg, Errors: j, Now: clock,
		CoreVersion: "0.8.0-test", Isolation: func() string { return "systemd" }})
	return r
}

func (r *readRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *readRig) add(t *testing.T, id, hostAPI string, perms ...manifest.Permission) {
	t.Helper()
	p := enabledPlugin(id, perms...)
	p.Manifest.HostAPI = hostAPI
	r.inv.add(p)
	if _, err := r.reg.Register(id, perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Hello(id, identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
}

func reader(t *testing.T, j *readJournal) *readRig {
	t.Helper()
	r := newReadRig(t, j)
	r.add(t, "issues", "^1.4", manifest.PermErrorsRead)
	return r
}

func group(id, component, msg string, last time.Time) errlog.Group {
	return errlog.Group{ErrID: id, Component: component, Level: errlog.LevelError, Msg: msg, Hosts: []string{"h1"}, Count: 1, First: last.Add(-time.Hour), Last: last}
}

func rec(id, component, msg string, at time.Time, fields map[string]string, stack string) errlog.Record {
	return errlog.Record{Time: at.UTC().Format(time.RFC3339Nano), Level: errlog.LevelError, Component: component, ErrID: id, Msg: msg,
		Fields: fields, Stack: stack, Host: "h1", Version: "v0.8.0", Count: 1}
}

func detailOf(g errlog.Group, recs ...errlog.Record) errlog.Detail {
	return errlog.Detail{Group: g, Latest: recs[0], Recent: recs}
}

func hexID(i int) string { return fmt.Sprintf("%012x", i) }

func TestErrorsNeedsPermission(t *testing.T) {
	j := &readJournal{groups: []errlog.Group{group(hexID(1), "daemon", "x", fixedNow)}}
	r := newReadRig(t, j)
	r.add(t, "nosy", "^1.4", manifest.PermMetricsRead)
	if _, err := r.h.Errors("nosy", protocol.ErrorsQuery{}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Errorf("Errors: %v", err)
	}
	if _, err := r.h.Error("nosy", protocol.ErrorRequest{ErrID: hexID(1)}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Errorf("Error: %v", err)
	}
	if n := j.readCount(); n != 0 {
		t.Errorf("journal read %d times", n)
	}
}

func TestErrorsNeedsHostAPI14(t *testing.T) {
	j := &readJournal{}
	r := newReadRig(t, j)
	r.add(t, "old", "^1.3", manifest.PermErrorsRead)
	if _, err := r.h.Errors("old", protocol.ErrorsQuery{}); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs host_api ^1.4") {
		t.Errorf("Errors for ^1.3: %v", err)
	}
	if _, err := r.h.Error("old", protocol.ErrorRequest{ErrID: hexID(1)}); !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "needs host_api ^1.4") {
		t.Errorf("Error for ^1.3: %v", err)
	}
	if n := j.readCount(); n != 0 {
		t.Errorf("journal read %d times", n)
	}
}

func TestErrorNeverReturnsTailsOrArgv(t *testing.T) {
	dir := t.TempDir()
	jr := errlog.Open(errlog.Options{Dir: dir, Host: "h1", Version: "v9"})
	broker := map[string]string{"argv": "docker restart SECRETARGV", "stderr_tail": "SECRETERR", "stdout_tail": "SECRETOUT", "exit": "1"}
	crash := map[string]string{"stderr_tail": "SECRETCRASH", "exit": "2"}
	for i := 0; i < 3; i++ {
		jr.Write(errlog.Record{Level: errlog.LevelError, Component: "broker:docker.control", ErrID: hexID(1), Msg: "docker restart failed", Fields: broker})
		jr.Write(errlog.Record{Level: errlog.LevelError, Component: "plugin:other", ErrID: hexID(2), Msg: "plugin exited", Fields: crash})
	}
	jr.Close()
	r := newReadRig(t, fileJournal{jr})
	r.add(t, "issues", "^1.4", manifest.PermErrorsRead)
	var out []any
	gs, err := r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil || len(gs.Groups) != 2 {
		t.Fatalf("groups %+v %v", gs, err)
	}
	out = append(out, gs)
	for _, id := range []string{hexID(1), hexID(2)} {
		d, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: id})
		if err != nil {
			t.Fatal(err)
		}
		if len(d.Occurrences) == 0 {
			t.Fatalf("%s: no occurrences", id)
		}
		for _, o := range d.Occurrences {
			for _, k := range []string{"argv", "stderr_tail", "stdout_tail"} {
				if _, ok := o.Fields[k]; ok {
					t.Errorf("%s: occurrence has %s", id, k)
				}
			}
			if o.Fields["exit"] == "" {
				t.Errorf("%s: harmless field dropped: %v", id, o.Fields)
			}
		}
		out = append(out, d)
	}
	b, _ := json.Marshal(out)
	for _, s := range []string{"SECRETARGV", "SECRETERR", "SECRETOUT", "SECRETCRASH", "stderr_tail", "stdout_tail", "argv"} {
		if strings.Contains(string(b), s) {
			t.Errorf("reply contains %q: %s", s, b)
		}
	}
}

func TestErrorRedactsSecretShapes(t *testing.T) {
	g := group(hexID(1), "plugin:other", "auth failed with "+ghToken, fixedNow)
	latest := rec(hexID(1), "plugin:other", "auth failed with "+ghToken, fixedNow, map[string]string{"url": "https://x/?q=" + ghToken}, "goroutine 1:\nmain.f("+ghToken+")\n")
	j := &readJournal{groups: []errlog.Group{g}, details: map[string]errlog.Detail{hexID(1): detailOf(g, latest)}}
	r := reader(t, j)
	gs, err := r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	d, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal([]any{gs, d})
	if strings.Contains(string(b), ghToken) || strings.Contains(string(b), "aB3dE5fG7") {
		t.Fatalf("token leaked: %s", b)
	}
	for _, s := range []string{gs.Groups[0].Message, d.Message, d.Stack, d.Occurrences[0].Fields["url"]} {
		if !strings.Contains(s, "[redacted]") {
			t.Errorf("not redacted: %q", s)
		}
	}
}

func TestErrorDropsSecretNamedFields(t *testing.T) {
	fields := map[string]string{"password": "p1", "api_key": "p2", "token": "p3", "env": "p4", "session_id": "p5", "Authorization": "p6", "page": "/a"}
	g := group(hexID(1), "daemon", "x", fixedNow)
	j := &readJournal{groups: []errlog.Group{g}, details: map[string]errlog.Detail{hexID(1): detailOf(g, rec(hexID(1), "daemon", "x", fixedNow, fields, ""))}}
	r := reader(t, j)
	d, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Occurrences[0].Fields; !reflect.DeepEqual(got, map[string]string{"page": "/a"}) {
		t.Errorf("fields = %v", got)
	}
}

func cloneDetail(d errlog.Detail) errlog.Detail {
	b, _ := json.Marshal(d)
	var c errlog.Detail
	_ = json.Unmarshal(b, &c)
	return c
}

func TestPluginReadDoesNotMutateSharedView(t *testing.T) {
	fields := map[string]string{"stderr_tail": "TAIL", "argv": "ARGV", "page": "/a", "password": "p"}
	g := group(hexID(1), "broker:docker.control", "failed "+ghToken, fixedNow)
	d := detailOf(g, rec(hexID(1), g.Component, g.Msg, fixedNow, fields, "stack "+ghToken))
	j := &readJournal{groups: []errlog.Group{g}, details: map[string]errlog.Detail{hexID(1): d}}
	wantGroups := []errlog.Group{group(hexID(1), "broker:docker.control", "failed "+ghToken, fixedNow)}
	wantDetail := cloneDetail(d)
	r := reader(t, j)
	if _, err := r.h.Errors("issues", protocol.ErrorsQuery{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j.groups, wantGroups) {
		t.Errorf("shared groups changed: %+v", j.groups)
	}
	if got := cloneDetail(j.details[hexID(1)]); !reflect.DeepEqual(got, wantDetail) {
		t.Errorf("shared detail changed:\n got %+v\nwant %+v", got, wantDetail)
	}
	for _, q := range j.queries {
		if q != (errlog.Query{}) {
			t.Errorf("plugin read bypassed the shared cache with %+v", q)
		}
	}
}

func TestErrIDShape(t *testing.T) {
	j := &readJournal{details: map[string]errlog.Detail{}}
	r := reader(t, j)
	for _, id := range []string{"../x", "0123456789a", "0123456789abc", "0123456789AB", "", "0123456789ab\n", "/etc/passwd\x00"} {
		_, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: id})
		want := fmt.Sprintf("invalid error id %.40q", id)
		if err == nil || err.Error() != want {
			t.Errorf("%q: err = %v, want %s", id, err, want)
		}
	}
	if n := j.readCount(); n != 0 {
		t.Errorf("journal read %d times", n)
	}
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(7)}); err == nil || err.Error() != "no error with id "+hexID(7) {
		t.Errorf("unknown id: %v", err)
	}
}

func TestErrorsCapsAt100AndTruncates(t *testing.T) {
	j := &readJournal{}
	for i := 0; i < 150; i++ {
		j.groups = append(j.groups, group(hexID(i), "daemon", "x", fixedNow.Add(-time.Duration(i)*time.Second)))
	}
	r := reader(t, j)
	for _, c := range []struct{ limit, want int }{{0, 100}, {500, 100}, {-1, 100}, {10, 10}, {150, 100}} {
		resp, err := r.h.Errors("issues", protocol.ErrorsQuery{Limit: c.limit})
		if err != nil || len(resp.Groups) != c.want || !resp.Truncated {
			t.Errorf("limit %d: %d groups truncated=%v %v", c.limit, len(resp.Groups), resp.Truncated, err)
		}
		if err == nil && resp.Groups[0].ErrID != hexID(0) {
			t.Errorf("limit %d: not newest first", c.limit)
		}
	}
	j.groups = j.groups[:5]
	if resp, _ := r.h.Errors("issues", protocol.ErrorsQuery{}); len(resp.Groups) != 5 || resp.Truncated {
		t.Errorf("5 groups: %d truncated=%v", len(resp.Groups), resp.Truncated)
	}
}

func TestErrorsSinceAndComponent(t *testing.T) {
	j := &readJournal{groups: []errlog.Group{
		group(hexID(1), "plugin:uptime", "a", fixedNow),
		group(hexID(2), "plugins", "b", fixedNow.Add(-time.Minute)),
		group(hexID(3), "daemon", "c", fixedNow.Add(-2*time.Hour)),
	}}
	r := reader(t, j)
	ids := func(q protocol.ErrorsQuery) []string {
		resp, err := r.h.Errors("issues", q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range resp.Groups {
			out = append(out, g.ErrID)
		}
		return out
	}
	if got := ids(protocol.ErrorsQuery{Since: fixedNow.Add(-time.Hour).Unix()}); !reflect.DeepEqual(got, []string{hexID(1), hexID(2)}) {
		t.Errorf("since: %v", got)
	}
	if got := ids(protocol.ErrorsQuery{Component: "plugin"}); !reflect.DeepEqual(got, []string{hexID(1)}) {
		t.Errorf("component plugin: %v", got)
	}
	if got := ids(protocol.ErrorsQuery{Component: "plugin:uptime", Since: fixedNow.Unix() + 1}); got != nil {
		t.Errorf("since after last: %v", got)
	}
	resp, _ := r.h.Errors("issues", protocol.ErrorsQuery{})
	if g := resp.Groups[0]; g.Last != fixedNow.Unix() || g.First != fixedNow.Add(-time.Hour).Unix() || g.Message != "a" || g.Count != 1 || g.Level != errlog.LevelError {
		t.Errorf("group %+v", g)
	}
}

func TestErrorOccurrencesAtMostFive(t *testing.T) {
	g := group(hexID(1), "daemon", "x", fixedNow)
	var recs []errlog.Record
	for i := 0; i < 8; i++ {
		recs = append(recs, rec(hexID(1), "daemon", "x", fixedNow.Add(-time.Duration(i)*time.Minute), map[string]string{"plugin_version": "1.2.3"}, "stack"))
	}
	j := &readJournal{details: map[string]errlog.Detail{hexID(1): detailOf(g, recs...)}}
	r := reader(t, j)
	d, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Occurrences) != protocol.MaxErrorOccurrences || d.Occurrences[0].Time != fixedNow.Unix() {
		t.Fatalf("occurrences %+v", d.Occurrences)
	}
	if d.Stack != "stack" || d.Version != "v0.8.0" || d.PluginVersion != "1.2.3" || d.Occurrences[0].Host != "h1" || d.Occurrences[0].Count != 1 {
		t.Errorf("detail %+v", d)
	}
}

func TestErrorsIncludesOtherPluginsRecords(t *testing.T) {
	j := &readJournal{groups: []errlog.Group{group(hexID(1), "plugin:other", "a", fixedNow), group(hexID(2), "daemon", "b", fixedNow), group(hexID(3), "plugin:issues", "c", fixedNow)}}
	r := reader(t, j)
	resp, err := r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil || len(resp.Groups) != 3 {
		t.Fatalf("%+v %v", resp, err)
	}
}

func TestErrorsEnv(t *testing.T) {
	r := reader(t, &readJournal{})
	resp, err := r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	want := protocol.ErrorEnv{Version: "0.8.0-test", OS: runtime.GOOS, Arch: runtime.GOARCH, Isolation: "systemd"}
	if resp.Env != want || resp.Groups == nil {
		t.Errorf("env %+v groups %v", resp.Env, resp.Groups)
	}
}

func TestErrorReadsRateLimited(t *testing.T) {
	g := group(hexID(1), "daemon", "x", fixedNow)
	j := &readJournal{groups: []errlog.Group{g}, details: map[string]errlog.Detail{hexID(1): detailOf(g, rec(hexID(1), "daemon", "x", fixedNow, nil, ""))}}
	r := reader(t, j)
	r.add(t, "second", "^1.4", manifest.PermErrorsRead)
	for i := 0; i < protocol.ErrorReadsPerMinute; i++ {
		var err error
		if i%2 == 0 {
			_, err = r.h.Errors("issues", protocol.ErrorsQuery{})
		} else {
			_, err = r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
		}
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	reads := j.readCount()
	if _, err := r.h.Errors("issues", protocol.ErrorsQuery{}); !errors.Is(err, protocol.ErrRateLimited) {
		t.Errorf("121st Errors: %v", err)
	}
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)}); !errors.Is(err, protocol.ErrRateLimited) {
		t.Errorf("121st Error: %v", err)
	}
	if j.readCount() != reads {
		t.Error("a refused call read the journal")
	}
	if _, err := r.h.Errors("second", protocol.ErrorsQuery{}); err != nil {
		t.Errorf("other plugin limited: %v", err)
	}
	r.advance(time.Minute)
	if _, err := r.h.Errors("issues", protocol.ErrorsQuery{}); err != nil {
		t.Errorf("next minute: %v", err)
	}
}

func worstText(n int) string { return strings.Repeat("<", n) }

func TestErrorDetailUnderMessageLimit(t *testing.T) {
	fields := map[string]string{}
	for i := 0; i < errlog.MaxFields; i++ {
		fields[fmt.Sprintf("%s%02d", strings.Repeat("k", errlog.MaxFieldKey-2), i)] = worstText(errlog.MaxFieldValue)
	}
	hosts := make([]string, 20)
	for i := range hosts {
		hosts[i] = fmt.Sprintf("%s%02d", worstText(254), i)
	}
	var groups []errlog.Group
	for i := 0; i < 150; i++ {
		g := group(hexID(i), worstText(256), worstText(errlog.MaxMsg), fixedNow)
		g.Hosts = hosts
		groups = append(groups, g)
	}
	var recs []errlog.Record
	for i := 0; i < 5; i++ {
		r := rec(hexID(0), worstText(256), worstText(errlog.MaxMsg), fixedNow, fields, worstText(errlog.MaxStack))
		r.Host, r.Version = worstText(256), worstText(256)
		recs = append(recs, r)
	}
	j := &readJournal{groups: groups, details: map[string]errlog.Detail{hexID(0): detailOf(groups[0], recs...)}}
	r := reader(t, j)
	resp, err := r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	d, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(0)})
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"groups": resp, "detail": d} {
		b, err := json.Marshal(protocol.Response{ID: 1, Result: mustRaw(t, v)})
		if err != nil || len(b) >= protocol.MaxMessageBytes {
			t.Errorf("%s: %d bytes %v", name, len(b), err)
		}
	}
	if len(resp.Groups) == 0 || !resp.Truncated {
		t.Errorf("groups %d truncated=%v", len(resp.Groups), resp.Truncated)
	}
	if len(d.Occurrences) == 0 || len(d.Stack) < errlog.MaxStack/2 {
		t.Errorf("detail lost too much: %d occurrences, %d stack", len(d.Occurrences), len(d.Stack))
	}
}

func mustRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestErrorReadDoesNotBlockWrites(t *testing.T) {
	j := &readJournal{block: make(chan struct{}), writes: make(chan errlog.Record, 1)}
	r := reader(t, j)
	r.add(t, "noisy", "^1.4")
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.h.Errors("issues", protocol.ErrorsQuery{})
	}()
	for j.readCount() == 0 {
		runtime.Gosched()
	}
	if err := r.h.ReportError("noisy", protocol.ErrorReport{Message: "boom"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-j.writes:
	case <-time.After(5 * time.Second):
		t.Fatal("write blocked behind a read")
	}
	close(j.block)
	<-done
}

func TestErrorReadsSlidingWindow(t *testing.T) {
	r := reader(t, &readJournal{})
	r.advance(59 * time.Second)
	for i := 0; i < protocol.ErrorReadsPerMinute; i++ {
		if _, err := r.h.Errors("issues", protocol.ErrorsQuery{}); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}
	r.advance(2 * time.Second)
	if _, err := r.h.Errors("issues", protocol.ErrorsQuery{}); !errors.Is(err, protocol.ErrRateLimited) {
		t.Fatalf("burst across a minute edge allowed: %v", err)
	}
	r.advance(58 * time.Second)
	if _, err := r.h.Errors("issues", protocol.ErrorsQuery{}); err != nil {
		t.Fatalf("a minute after the burst: %v", err)
	}
}

func TestJournalScansOneAtATime(t *testing.T) {
	j := &readJournal{delay: 5 * time.Millisecond, details: map[string]errlog.Detail{}}
	g := group(hexID(1), "daemon", "x", fixedNow)
	j.groups = []errlog.Group{g}
	for i := 0; i < 40; i++ {
		j.details[hexID(i)] = detailOf(g, rec(hexID(i), "daemon", "x", fixedNow, nil, ""))
	}
	r := reader(t, j)
	r.add(t, "second", "^1.4", manifest.PermErrorsRead)
	var wg sync.WaitGroup
	errs := make(chan error, 80)
	for i := 0; i < 40; i++ {
		for _, id := range []string{"issues", "second"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var err error
				if i%2 == 0 {
					_, err = r.h.Error(id, protocol.ErrorRequest{ErrID: hexID(i)})
				} else {
					_, err = r.h.Errors(id, protocol.ErrorsQuery{Component: "daemon"})
				}
				errs <- err
			}()
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if j.peak != 1 {
		t.Errorf("%d journal scans ran at once", j.peak)
	}
}

func TestJournalBusyRefused(t *testing.T) {
	j := &readJournal{block: make(chan struct{})}
	r := reader(t, j)
	r.h.jreads.wait = 20 * time.Millisecond
	r.add(t, "second", "^1.4", manifest.PermErrorsRead)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = r.h.Errors("issues", protocol.ErrorsQuery{})
	}()
	for j.readCount() == 0 {
		runtime.Gosched()
	}
	if _, err := r.h.Errors("second", protocol.ErrorsQuery{}); !errors.Is(err, protocol.ErrRateLimited) || !strings.Contains(err.Error(), "busy") {
		t.Errorf("second scan while busy: %v", err)
	}
	close(j.block)
	<-done
}

func TestErrorDetailCached(t *testing.T) {
	g := group(hexID(1), "daemon", "x", fixedNow)
	j := &readJournal{details: map[string]errlog.Detail{hexID(1): detailOf(g, rec(hexID(1), "daemon", "x", fixedNow, nil, ""))}}
	r := reader(t, j)
	r.add(t, "second", "^1.4", manifest.PermErrorsRead)
	a, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.h.Error("second", protocol.ErrorRequest{ErrID: hexID(1)})
	if err != nil || !reflect.DeepEqual(a, b) || j.readCount() != 1 {
		t.Fatalf("second read: %v reads=%d", err, j.readCount())
	}
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(9)}); err == nil {
		t.Fatal("unknown id found")
	}
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(9)}); err == nil || j.readCount() != 2 {
		t.Fatalf("unknown id not cached: reads=%d", j.readCount())
	}
	r.advance(31 * time.Second)
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)}); err != nil || j.readCount() != 3 {
		t.Fatalf("expired entry not re-read: %v reads=%d", err, j.readCount())
	}
	for i := 0; i < 3*maxDetailCache; i++ {
		_, _ = r.h.Error("second", protocol.ErrorRequest{ErrID: hexID(100 + i)})
		r.advance(time.Second)
	}
	if n := r.h.jreads.cacheLen(); n > maxDetailCache {
		t.Errorf("detail cache holds %d entries", n)
	}
}

func TestErrorsFilterReachesPastFlood(t *testing.T) {
	j := &readJournal{}
	for i := 0; i < 600; i++ {
		j.groups = append(j.groups, group(hexID(1000+i), "plugin:noisy", "flood", fixedNow.Add(-time.Duration(i)*time.Millisecond)))
	}
	j.groups = append(j.groups, group(hexID(1), "daemon", "real", fixedNow.Add(-time.Hour)))
	r := reader(t, j)
	resp, err := r.h.Errors("issues", protocol.ErrorsQuery{Component: "daemon"})
	if err != nil || len(resp.Groups) != 1 || resp.Groups[0].ErrID != hexID(1) || resp.Truncated {
		t.Fatalf("component behind a flood: %+v %v", resp, err)
	}
	resp, err = r.h.Errors("issues", protocol.ErrorsQuery{Since: fixedNow.Add(-2 * time.Hour).Unix()})
	if err != nil || len(resp.Groups) != protocol.MaxErrorGroups || !resp.Truncated {
		t.Fatalf("since over a flood: %d truncated=%v %v", len(resp.Groups), resp.Truncated, err)
	}
	resp, err = r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil || !resp.Truncated {
		t.Fatalf("unfiltered over a flood: truncated=%v %v", resp.Truncated, err)
	}
}

func TestErrorRedactsEveryStringAndDropsFreeText(t *testing.T) {
	g := group(hexID(1), "web:"+ghToken, "x", fixedNow)
	g.Hosts = []string{"host-" + ghToken}
	latest := rec(hexID(1), g.Component, "x", fixedNow, map[string]string{"error": "stderr: boom", "out": "o", "body": "b", "Response_Body": "r", "exit": "1"}, "")
	latest.Host, latest.Version = "host-"+ghToken, "v-"+ghToken
	j := &readJournal{groups: []errlog.Group{g}, details: map[string]errlog.Detail{hexID(1): detailOf(g, latest)}}
	r := reader(t, j)
	gs, err := r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	d, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal([]any{gs, d})
	if strings.Contains(string(b), "aB3dE5fG7") {
		t.Errorf("token leaked: %s", b)
	}
	if got := d.Occurrences[0].Fields; !reflect.DeepEqual(got, map[string]string{"exit": "1"}) {
		t.Errorf("fields = %v", got)
	}
}

func TestErrorsSinceKeepsWholeGroups(t *testing.T) {
	var mu sync.Mutex
	now := fixedNow.Add(-2 * time.Hour)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	jr := errlog.Open(errlog.Options{Dir: t.TempDir(), Host: "h1", Now: clock})
	for i := 0; i < 3; i++ {
		jr.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", ErrID: hexID(1), Msg: "boom", Stack: "goroutine 1"})
		mu.Lock()
		now = now.Add(2 * time.Minute)
		mu.Unlock()
	}
	mu.Lock()
	now = fixedNow
	mu.Unlock()
	jr.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", ErrID: hexID(1), Msg: "boom"})
	jr.Close()
	r := newReadRig(t, fileJournal{jr})
	r.add(t, "issues", "^1.4", manifest.PermErrorsRead)
	whole, err := r.h.Errors("issues", protocol.ErrorsQuery{})
	if err != nil || len(whole.Groups) != 1 {
		t.Fatalf("unfiltered %+v %v", whole, err)
	}
	want := whole.Groups[0]
	if !want.Panic || want.First != fixedNow.Add(-2*time.Hour).Unix() {
		t.Fatalf("setup: %+v", want)
	}
	for _, q := range []protocol.ErrorsQuery{{Since: fixedNow.Add(-time.Hour).Unix()}, {Since: fixedNow.Add(-time.Hour).Unix(), Component: "daemon"}} {
		resp, err := r.h.Errors("issues", q)
		if err != nil || len(resp.Groups) != 1 || !reflect.DeepEqual(resp.Groups[0], want) {
			t.Errorf("%+v: %+v %v, want %+v", q, resp.Groups, err, want)
		}
	}
	resp, err := r.h.Errors("issues", protocol.ErrorsQuery{Since: fixedNow.Unix() + 1})
	if err != nil || len(resp.Groups) != 0 {
		t.Errorf("since after last: %+v %v", resp, err)
	}
}

func TestErrorNotFoundCachedBriefly(t *testing.T) {
	j := &readJournal{details: map[string]errlog.Detail{}}
	r := reader(t, j)
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)}); err == nil {
		t.Fatal("found")
	}
	g := group(hexID(1), "daemon", "x", fixedNow)
	j.mu.Lock()
	j.details[hexID(1)] = detailOf(g, rec(hexID(1), "daemon", "x", fixedNow, nil, ""))
	j.mu.Unlock()
	r.advance(3 * time.Second)
	if _, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)}); err != nil {
		t.Fatalf("not-found cached too long: %v", err)
	}
}

func TestCachedDetailNotSharedWithCallers(t *testing.T) {
	g := group(hexID(1), "daemon", "x", fixedNow)
	j := &readJournal{details: map[string]errlog.Detail{hexID(1): detailOf(g, rec(hexID(1), "daemon", "x", fixedNow, map[string]string{"page": "/a"}, ""))}}
	r := reader(t, j)
	a, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(a)
	a.Hosts[0] = "changed"
	a.Occurrences[0].Fields["page"] = "changed"
	a.Occurrences[0].Host = "changed"
	a.Occurrences = append(a.Occurrences[:0], protocol.ErrorOccurrence{Host: "x"})
	b, err := r.h.Error("issues", protocol.ErrorRequest{ErrID: hexID(1)})
	if got, _ := json.Marshal(b); err != nil || string(got) != string(want) || j.readCount() != 1 {
		t.Errorf("cached detail changed by a caller:\n got %s\nwant %s (reads %d)", got, want, j.readCount())
	}
}
