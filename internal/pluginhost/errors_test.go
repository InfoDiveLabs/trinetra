package pluginhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/errlog/errlogtest"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type memJournal struct {
	mu   sync.Mutex
	recs []errlog.Record
}

func (m *memJournal) Write(r errlog.Record) {
	m.mu.Lock()
	m.recs = append(m.recs, r)
	m.mu.Unlock()
}

func (m *memJournal) Groups(errlog.Query) ([]errlog.Group, error) { return nil, nil }

func (m *memJournal) Get(string) (errlog.Detail, bool, error) { return errlog.Detail{}, false, nil }

func (m *memJournal) all() []errlog.Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]errlog.Record(nil), m.recs...)
}

type fileJournal struct{ *errlog.Journal }

func (f fileJournal) Groups(q errlog.Query) ([]errlog.Group, error) { return errlog.Groups(f.Dir(), q) }

func (f fileJournal) Get(id string) (errlog.Detail, bool, error) { return errlog.Get(f.Dir(), id) }

type errRig struct {
	h      *Host
	reg    *Registrar
	inv    *fakeInv
	logs   *LogSink
	lines  func() []errlogtest.Line
	mu     sync.Mutex
	now    time.Time
	timers []func()
}

func newErrRig(t *testing.T, j ErrorJournal) *errRig {
	t.Helper()
	r := &errRig{reg: NewRegistrar(control.NewTokens()), inv: newFakeInv(), now: fixedNow}
	clock := func() time.Time {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.now
	}
	log, lines := errlogtest.New(t)
	r.lines = lines
	r.logs = NewLogSink(log, clock)
	r.h = NewHost(HostDeps{Inventory: func() plugin.Inventory { return r.inv }, Registrar: r.reg, Logs: r.logs, Errors: j, Now: clock})
	r.h.errs.lim.after = func(_ time.Duration, fn func()) {
		r.mu.Lock()
		r.timers = append(r.timers, fn)
		r.mu.Unlock()
	}
	return r
}

func (r *errRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *errRig) fire() {
	r.mu.Lock()
	ts := r.timers
	r.timers = nil
	r.mu.Unlock()
	for _, fn := range ts {
		fn()
	}
}

func (r *errRig) register(t *testing.T, id, hostAPI string, hello bool) {
	t.Helper()
	p := enabledPlugin(id)
	p.Version, p.Manifest.Version, p.Manifest.HostAPI = "2.3.4", "2.3.4", hostAPI
	r.inv.add(p)
	if _, err := r.reg.Register(id, nil, false); err != nil {
		t.Fatal(err)
	}
	if hello {
		if _, err := r.h.Hello(id, identityReq(t, p.Manifest)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReportErrorComponentIsForced(t *testing.T) {
	dir := t.TempDir()
	j := errlog.Open(errlog.Options{Dir: dir, Host: "this-host", Version: "v9"})
	defer j.Close()
	r := newErrRig(t, fileJournal{j})
	r.register(t, "demo", "^1.4", true)
	err := r.h.ReportError("demo", protocol.ErrorReport{Message: "boom", Fields: map[string]string{
		"component": "daemon", "host": "x", "level": "WARN", "err_id": "000000000000", "count": "999"}})
	if err != nil {
		t.Fatal(err)
	}
	j.Flush(5 * time.Second)
	var got []errlog.Record
	if err := errlog.Scan(dir, func(rec errlog.Record) bool { got = append(got, rec); return true }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("records %+v", got)
	}
	rec := got[0]
	if rec.Component != "plugin:demo" || rec.Host != "this-host" || rec.Level != errlog.LevelError || rec.Count != 1 || rec.Version != "v9" {
		t.Fatalf("record %+v", rec)
	}
	if rec.ErrID != errlog.ErrID("plugin:demo", errlog.Template("boom"), "") {
		t.Fatalf("err_id %s", rec.ErrID)
	}
	if rec.Fields["component"] != "daemon" || rec.Fields["host"] != "x" || rec.Fields["err_id"] != "000000000000" {
		t.Fatalf("fields %v", rec.Fields)
	}
}

func TestReportErrorNeedsHello(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "early", "^1.4", false)
	for _, id := range []string{"ghost", "early"} {
		if err := r.h.ReportError(id, protocol.ErrorReport{Message: "x"}); !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Fatalf("%s: %v", id, err)
		}
		if err := r.h.Log(id, protocol.LogEntry{Level: "error", Message: "x"}); err == nil {
			t.Fatalf("%s: log accepted", id)
		}
	}
	if n := len(j.all()); n != 0 {
		t.Fatalf("%d records written", n)
	}
}

func TestReportErrorIgnoresDeclaredHostAPI(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "old", "^1.3", true)
	if err := r.h.ReportError("old", protocol.ErrorReport{Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if n := len(j.all()); n != 1 {
		t.Fatalf("%d records", n)
	}
}

func TestReportRateSharedAndFolded(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	r.register(t, "other", "^1.4", true)
	for i := range 100 {
		if err := r.h.ReportError("demo", protocol.ErrorReport{Message: fmt.Sprintf("report %d", i), Frame: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	for range 100 {
		r.advance(500 * time.Millisecond)
		if err := r.h.Log("demo", protocol.LogEntry{Level: "error", Message: "line"}); err != nil {
			t.Fatal(err)
		}
	}
	if d := r.logs.Dropped("demo"); d != 0 {
		t.Fatalf("log sink dropped %d", d)
	}
	if n := len(j.all()); n != protocol.ErrorReportsPerMinute {
		t.Fatalf("%d records in the minute", n)
	}
	if err := r.h.ReportError("other", protocol.ErrorReport{Message: "x"}); err != nil {
		t.Fatal(err)
	}
	if n := len(j.all()); n != 61 {
		t.Fatalf("other plugin limited: %d records", n)
	}
	r.advance(11 * time.Second)
	r.fire()
	recs := j.all()
	if len(recs) != 62 {
		t.Fatalf("%d records after the minute", len(recs))
	}
	last := recs[61]
	if last.Component != "plugin:demo" || last.Level != errlog.LevelWarn || last.Msg != "plugin demo: 140 records dropped (rate or size budget)" {
		t.Fatalf("drop record %+v", last)
	}
	if err := r.h.ReportError("demo", protocol.ErrorReport{Message: "again"}); err != nil {
		t.Fatal(err)
	}
	r.fire()
	if recs := j.all(); len(recs) != 63 || recs[62].Msg != "again" {
		t.Fatalf("after: %d records", len(recs))
	}
}

func TestDropRecordWrittenOnceByNextCall(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	for range 61 {
		_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "x"})
	}
	r.advance(time.Minute)
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "y"})
	r.fire()
	recs := j.all()
	if len(recs) != 62 || recs[60].Msg != "plugin demo: 1 records dropped (rate or size budget)" || recs[61].Msg != "y" {
		t.Fatalf("records %d %+v", len(recs), recs[60:])
	}
}

func TestReportCapsApplied(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	fields := map[string]string{"k\x1bx": "v", "": "empty", strings.Repeat("k", 65): "long", "aa": "v\x00\x1b[31mred"}
	for i := range 40 {
		fields[fmt.Sprintf("f%02d", i)] = strings.Repeat("v", 8<<10)
	}
	stack := strings.Repeat("main.f(\x00\x1b)\n\t/src/x.go:1\n", (1<<20)/20)
	err := r.h.ReportError("demo", protocol.ErrorReport{Message: "a\x00b\x1b[2Jc\u202ed " + strings.Repeat("m ", 1<<19), Stack: stack,
		Frame: strings.Repeat("f", 1<<20), Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	recs := j.all()
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	rec := recs[0]
	if len(rec.Stack) > errlog.MaxStack || len(rec.Stack) < 8<<10 {
		t.Fatalf("stack %d bytes", len(rec.Stack))
	}
	if n := encodedSize(rec); n > maxPluginRecord-pluginRecordSlack {
		t.Fatalf("record %d bytes encoded", n)
	}
	if len(rec.Msg) > errlog.MaxMsg || !strings.HasPrefix(rec.Msg, "ab[2Jcd") {
		t.Fatalf("msg %q", rec.Msg[:min(len(rec.Msg), 20)])
	}
	if len(rec.Fields) > errlog.MaxFields || len(rec.Fields) > protocol.MaxErrorFields+1 {
		t.Fatalf("%d fields", len(rec.Fields))
	}
	if rec.Fields["plugin_version"] != "2.3.4" {
		t.Fatalf("version dropped: %v", rec.Fields["plugin_version"])
	}
	for k, v := range rec.Fields {
		if k == "" || len(k) > errlog.MaxFieldKey || len(v) > errlog.MaxFieldValue || strings.ContainsAny(k+v, "\x00\x1b") {
			t.Fatalf("field %q=%q", k, v[:min(len(v), 20)])
		}
	}
	small := map[string]string{"aa": fields["aa"], "k\x1bx": "v"}
	for i := range 40 {
		small[fmt.Sprintf("f%02d", i)] = "v"
	}
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "small", Fields: small})
	if recs := j.all(); len(recs) != 2 || recs[1].Fields["aa"] != "v[31mred" || len(recs[1].Fields) != protocol.MaxErrorFields+1 {
		t.Fatalf("small report fields %d %q", len(recs[len(recs)-1].Fields), recs[len(recs)-1].Fields["aa"])
	}
	for _, s := range []string{rec.Msg, rec.Stack} {
		if strings.ContainsAny(s, "\x00\x1b\u202e") {
			t.Fatal("control character kept")
		}
	}
	if rec.ErrID != errlog.ErrID("plugin:demo", "panic", strings.Repeat("f", 256)) {
		t.Fatalf("frame not cut to 256: %s", rec.ErrID)
	}
}

func TestReportSecretsRedacted(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	tok := "ghp_" + strings.Repeat("A1b2", 9)
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "auth " + tok, Stack: "s " + tok, Fields: map[string]string{"x": tok}})
	_ = r.h.Log("demo", protocol.LogEntry{Level: "warn", Message: "line " + tok})
	for _, rec := range j.all() {
		if strings.Contains(rec.Msg+rec.Stack+rec.Fields["x"], tok) {
			t.Fatalf("secret kept: %+v", rec)
		}
	}
}

func TestPanicReportsShareErrID(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "panic: index out of range", Stack: "s1", Frame: "main.handler"})
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "panic: nil map", Stack: "s2", Frame: "main.handler"})
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "panic: nil map", Stack: "s2", Frame: "main.other"})
	recs := j.all()
	if len(recs) != 3 || recs[0].ErrID != recs[1].ErrID || recs[1].ErrID == recs[2].ErrID {
		t.Fatalf("records %+v", recs)
	}
	if recs[0].ErrID != errlog.ErrID("plugin:demo", "panic", "main.handler") {
		t.Fatalf("err_id %s", recs[0].ErrID)
	}
}

func TestPluginVersionField(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "x", Fields: map[string]string{"plugin_version": "9.9.9", "a": "b"}})
	recs := j.all()
	if len(recs) != 1 || recs[0].Fields["plugin_version"] != "2.3.4" || recs[0].Fields["a"] != "b" {
		t.Fatalf("records %+v", recs)
	}
}

func TestReportErrorWithoutJournal(t *testing.T) {
	r := newErrRig(t, nil)
	r.register(t, "demo", "^1.4", true)
	if err := r.h.ReportError("demo", protocol.ErrorReport{Message: "x"}); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatal(err)
	}
	if err := r.h.Log("demo", protocol.LogEntry{Level: "error", Message: "x"}); err != nil {
		t.Fatal(err)
	}
}

func bigReport(i int) protocol.ErrorReport {
	fields := map[string]string{}
	for k := range 16 {
		fields[fmt.Sprintf("f%02d", k)] = strings.Repeat("\"<", 2<<10)
	}
	return protocol.ErrorReport{Message: fmt.Sprintf("panic: case %d", i) + strings.Repeat(" x", 1<<10),
		Stack: strings.Repeat("main.f()\n\t/src/x.go:1\n", 1<<10), Frame: fmt.Sprintf("main.f%d", i), Fields: fields}
}

func TestFloodStaysUnderByteBudget(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	seen := 0
	for minute := range 3 {
		for i := range 100 {
			_ = r.h.ReportError("demo", bigReport(minute*100+i))
		}
		r.advance(time.Minute)
		r.fire()
		recs := j.all()[seen:]
		seen += len(recs)
		bytes, drops := 0, 0
		for _, rec := range recs {
			b, _ := json.Marshal(rec)
			if len(b) > maxPluginRecord {
				t.Fatalf("record %d bytes", len(b))
			}
			if strings.HasSuffix(rec.Msg, "records dropped (rate or size budget)") {
				drops++
				continue
			}
			bytes += len(b)
		}
		if bytes > 256<<10 || drops != 1 || len(recs) < 10 {
			t.Fatalf("minute %d: %d records, %d bytes, %d drop records", minute, len(recs), bytes, drops)
		}
	}
}

func TestOtherComponentsSurviveFlood(t *testing.T) {
	dir := t.TempDir()
	jl := errlog.Open(errlog.Options{Dir: dir, Host: "h", MaxBytes: 256 << 10, Keep: 3})
	defer jl.Close()
	jl.Write(errlog.Record{Level: errlog.LevelError, Component: "daemon", Msg: "daemon keepsake"})
	r := newErrRig(t, fileJournal{jl})
	r.register(t, "demo", "^1.4", true)
	for minute := range 3 {
		for i := range 100 {
			_ = r.h.ReportError("demo", bigReport(minute*100+i))
		}
		r.advance(time.Minute)
		r.fire()
		jl.Flush(5 * time.Second)
	}
	kept := false
	if err := errlog.Scan(dir, func(rec errlog.Record) bool {
		kept = kept || rec.Component == "daemon" && rec.Msg == "daemon keepsake"
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if !kept {
		t.Fatal("daemon record rotated out by a plugin flood")
	}
}

func TestReportFieldSecretsRedacted(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	tokKey := "ghp_" + strings.Repeat("A1b2", 9)
	fields := map[string]string{
		"password": "hunter2", "db_token": "plain", "Authorization": "Bearer abc", "api_key": "k1",
		"client_secret": "c1", tokKey: "v", "stderr_tail": "tail", "stdout_tail": "tail", "argv": "a b",
		"note": "token=S3cr3tValue " + strings.Repeat("x ", 5<<10/2), "plain": "fine",
	}
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "m", Fields: fields})
	recs := j.all()
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	f := recs[0].Fields
	for _, k := range []string{"password", "db_token", "Authorization", "api_key", "client_secret"} {
		if f[k] != "[redacted]" {
			t.Fatalf("%s = %q", k, f[k])
		}
	}
	for _, k := range []string{tokKey, "stderr_tail", "stdout_tail", "argv"} {
		if _, ok := f[k]; ok {
			t.Fatalf("key %q kept", k)
		}
	}
	note := f["note"]
	if !strings.HasPrefix(note, "token=[redacted]") || strings.Contains(note, "S3cr3tValue") || len(note) > errlog.MaxFieldValue {
		t.Fatalf("note %q (%d bytes)", note[:min(len(note), 30)], len(note))
	}
	if f["plain"] != "fine" {
		t.Fatalf("plain %q", f["plain"])
	}
}

func TestConcurrentReportsBoundBuilds(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = r.h.ReportError("demo", bigReport(i))
		}()
	}
	wg.Wait()
	built := r.h.errs.built.Load()
	if built > pluginBytesPerMin/(maxPluginRecord-pluginRecordSlack) {
		t.Fatalf("%d full builds for 200 concurrent reports", built)
	}
	if n := len(j.all()); int64(n) != built {
		t.Fatalf("%d records, %d builds", n, built)
	}
	for i := range 5 {
		_ = r.h.ReportError("demo", bigReport(900+i))
	}
	built = r.h.errs.built.Load()
	_ = r.h.ReportError("demo", bigReport(999))
	if r.h.errs.built.Load() != built {
		t.Fatal("refused report was built")
	}
}

func TestEscapedStackNotOverCut(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "panic: x", Stack: strings.Repeat("<", 16<<10), Frame: "f"})
	recs := j.all()
	if len(recs) != 1 {
		t.Fatalf("%d records", len(recs))
	}
	limit := maxPluginRecord - pluginRecordSlack
	if n := encodedSize(recs[0]); n > limit || n < limit-16 {
		t.Fatalf("encoded %d bytes, stack %d bytes, limit %d", n, len(recs[0].Stack), limit)
	}
}

func TestFieldKeyRulesMatchErrlog(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	keys := []string{"authorization", "Authorization", "x-api-key", "db_password", "token", "client_secret", "apikey", "key",
		"signature", "private.key", "pwd", "credentials", "session_id", "cookie", "dsn", "host", "count", "keyboard", "path", "user", "status"}
	for i := 0; i < len(keys); i += protocol.MaxErrorFields {
		part := map[string]string{}
		for _, k := range keys[i:min(i+protocol.MaxErrorFields, len(keys))] {
			part[k] = "v"
		}
		_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "m", Fields: part})
	}
	got := map[string]string{}
	for _, rec := range j.all() {
		for k, v := range rec.Fields {
			got[k] = v
		}
	}
	for _, k := range keys {
		want := "v"
		if errlog.SecretKey(k) {
			want = "[redacted]"
		}
		if got[k] != want {
			t.Errorf("%s: ingest %q, errlog.SecretKey=%v", k, got[k], errlog.SecretKey(k))
		}
	}
	for _, k := range []string{"authorization", "x-api-key", "db_password", "token", "client_secret", "session_id", "cookie", "dsn"} {
		if !errlog.SecretKey(k) {
			t.Errorf("errlog does not treat %s as secret", k)
		}
	}
}

func TestPluginCannotStampFleetFields(t *testing.T) {
	j := &memJournal{}
	r := newErrRig(t, j)
	r.register(t, "demo", "^1.4", true)
	_ = r.h.ReportError("demo", protocol.ErrorReport{Message: "x", Fields: map[string]string{"node_id": "n", "Origin_Err_ID": "0123456789ab", "a": "b"}})
	recs := j.all()
	if len(recs) != 1 || len(recs[0].Fields) != 2 || recs[0].Fields["a"] != "b" {
		t.Fatalf("records %+v", recs)
	}
}
