package trinetra

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
)

type fakeErrorsAPI struct {
	groups  []core.ErrorGroup
	details map[string]core.ErrorDetail
	q       *core.ErrorQuery
	getID   string
}

func (f *fakeErrorsAPI) Groups(q core.ErrorQuery) ([]core.ErrorGroup, error) {
	f.q = &q
	return f.groups, nil
}

func (f *fakeErrorsAPI) Get(id string) (core.ErrorDetail, error) {
	f.getID = id
	d, ok := f.details[id]
	if !ok {
		return d, fmt.Errorf("%w: error %s", core.ErrNotFound, id)
	}
	return d, nil
}

func (f *fakeErrorsAPI) Crashes() ([]core.CrashInfo, error)     { return nil, nil }
func (f *fakeErrorsAPI) Crash(string) (core.CrashReport, error) { return core.CrashReport{}, nil }
func (f *fakeErrorsAPI) Report([]core.ErrorRecord) error        { return nil }

func useErrorsAPI(t *testing.T, api core.ErrorsAPI) {
	t.Helper()
	prev := errorsDialFn
	errorsDialFn = func() (core.ErrorsAPI, func(), error) { return api, func() {}, nil }
	t.Cleanup(func() { errorsDialFn = prev })
}

var (
	errT1 = time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	errT2 = time.Date(2026, 12, 11, 10, 0, 5, 0, time.UTC)
)

func twoGroups() []core.ErrorGroup {
	return []core.ErrorGroup{
		{ErrID: "bbbbbbbbbbbb", Component: "plugin:foo", Level: "ERROR", Hosts: []string{"web-1", "web-2"}, Count: 12, First: errT1, Last: errT2,
			Msg: "\x1b[31mboom\x1b[0m\nnext\t‮\x1b]0;title\x07" + strings.Repeat("é", 120)},
		{ErrID: "aaaaaaaaaaaa", Component: "daemon", Level: "WARN", Hosts: []string{"web-1"}, Count: 3, First: errT1, Last: errT1, Msg: "disk read failed"},
	}
}

var cleanMsg = "[31mboom[0m next ]0;title" + strings.Repeat("é", 120)

func TestErrorsListTable(t *testing.T) {
	out, _ := captureOut(t)
	useErrorsAPI(t, &fakeErrorsAPI{groups: twoGroups()})
	if code := Main([]string{"errors"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	l1 := errT2.Local().Format("2006-01-02 15:04:05")
	l2 := errT1.Local().Format("2006-01-02 15:04:05")
	want := "ERR_ID        LAST                 COUNT  COMPONENT   HOST      MESSAGE\n" +
		"bbbbbbbbbbbb  " + l1 + "  12     plugin:foo  web-1 +1  " + string([]rune(cleanMsg)[:100]) + "\n" +
		"aaaaaaaaaaaa  " + l2 + "  3      daemon      web-1     disk read failed\n"
	if out.String() != want {
		t.Fatalf("got\n%q\nwant\n%q", out.String(), want)
	}
}

func TestErrorsListEmpty(t *testing.T) {
	out, _ := captureOut(t)
	useErrorsAPI(t, &fakeErrorsAPI{})
	if code := Main([]string{"errors"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if out.String() != "no errors in the last 24h\n" {
		t.Fatalf("%q", out.String())
	}
}

func TestErrorsListFlags(t *testing.T) {
	captureOut(t)
	f := &fakeErrorsAPI{}
	useErrorsAPI(t, f)
	before := time.Now()
	if code := Main([]string{"errors", "--since", "7d", "--component", "plugin", "--host", "web-1"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if f.q == nil {
		t.Fatal("no query")
	}
	if f.q.Component != "plugin" || f.q.Host != "web-1" {
		t.Fatalf("%+v", *f.q)
	}
	want := before.Add(-7 * 24 * time.Hour)
	if d := f.q.Since.Sub(want); d < 0 || d > 5*time.Second {
		t.Fatalf("since %v, want about %v", f.q.Since, want)
	}
}

func TestErrorsListJSON(t *testing.T) {
	out, _ := captureOut(t)
	useErrorsAPI(t, &fakeErrorsAPI{groups: twoGroups()})
	if code := Main([]string{"errors", "--json"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var got []core.ErrorGroup
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err, out.String())
	}
	if len(got) != 2 || got[0].ErrID != "bbbbbbbbbbbb" || got[1].Count != 3 {
		t.Fatalf("%+v", got)
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Fatal("raw escape in JSON output")
	}

	out.Reset()
	useErrorsAPI(t, &fakeErrorsAPI{})
	if code := Main([]string{"errors", "--json"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("%q", out.String())
	}
}

func showDetail() core.ErrorDetail {
	g := twoGroups()[0]
	latest := core.ErrorRecord{Time: errT2.Format(time.RFC3339Nano), Level: "ERROR", Component: "plugin:foo", ErrID: g.ErrID, Msg: g.Msg,
		Fields: map[string]string{"zeta": "last", "alpha": "a\x1b[2Jb", "mid": "line1\nline2"},
		Stack:  "goroutine 1 [running]:\n\tmain.main()\x1b[1A\r\n", Host: "web-2", Count: 1}
	older := core.ErrorRecord{Time: errT1.Format(time.RFC3339Nano), Level: "ERROR", Component: "plugin:foo", ErrID: g.ErrID, Msg: "boom", Host: "web-1", Count: 11}
	recent := []core.ErrorRecord{latest}
	for i := 0; i < 6; i++ {
		recent = append(recent, older)
	}
	return core.ErrorDetail{Group: g, Latest: latest, Recent: recent}
}

func TestErrorsShow(t *testing.T) {
	out, _ := captureOut(t)
	f := &fakeErrorsAPI{details: map[string]core.ErrorDetail{"bbbbbbbbbbbb": showDetail()}}
	useErrorsAPI(t, f)
	if code := Main([]string{"errors", "show", "bbbbbbbbbbbb"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	l1 := errT2.Local().Format("2006-01-02 15:04:05")
	l2 := errT1.Local().Format("2006-01-02 15:04:05")
	msg := cleanMsg
	occ := "  " + l2 + "  web-1  x11  boom\n"
	want := "err_id     bbbbbbbbbbbb\n" +
		"component  plugin:foo\n" +
		"level      ERROR\n" +
		"count      12\n" +
		"first      " + l2 + "\n" +
		"last       " + l1 + "\n" +
		"hosts      web-1, web-2\n" +
		"panic      no\n" +
		"message    " + msg + "\n" +
		"fields\n" +
		"  alpha: a[2Jb\n" +
		"  mid: line1 line2\n" +
		"  zeta: last\n" +
		"stack\n" +
		"  goroutine 1 [running]:\n" +
		"  \tmain.main()[1A\n" +
		"recent\n" +
		"  " + l1 + "  web-2  x1  " + string([]rune(msg)[:100]) + "\n" +
		occ + occ + occ + occ
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}
}

func TestErrorsShowJSON(t *testing.T) {
	out, _ := captureOut(t)
	useErrorsAPI(t, &fakeErrorsAPI{details: map[string]core.ErrorDetail{"bbbbbbbbbbbb": showDetail()}})
	if code := Main([]string{"errors", "show", "bbbbbbbbbbbb", "--json"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var got core.ErrorDetail
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err, out.String())
	}
	if got.ErrID != "bbbbbbbbbbbb" || got.Latest.Fields["zeta"] != "last" || len(got.Recent) != 7 {
		t.Fatalf("%+v", got)
	}
}

func TestErrorsShowUnknown(t *testing.T) {
	for _, id := range []string{"cccccccccccc", "../journal", "\x1b[2Jbad"} {
		out, errb := captureOut(t)
		f := &fakeErrorsAPI{}
		useErrorsAPI(t, f)
		if code := Main([]string{"errors", "show", id}); code != 1 {
			t.Fatalf("%q: exit %d", id, code)
		}
		want := "no error with id " + termLine(id) + "\n"
		if errb.String() != want || out.Len() != 0 {
			t.Fatalf("%q: stderr %q stdout %q", id, errb.String(), out.String())
		}
		if strings.Contains(errb.String(), "\x1b") {
			t.Fatal("escape echoed")
		}
		if id != "cccccccccccc" && f.getID != "" {
			t.Fatalf("malformed id %q reached the API", id)
		}
	}
}

func writeJournal(t *testing.T, dir string, recs ...errlog.Record) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, errlog.FileName), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func journalRec(id, msg string, at time.Time, count int) errlog.Record {
	return errlog.Record{Time: at.UTC().Format(time.RFC3339Nano), Level: "ERROR", Component: "daemon", ErrID: id, Msg: msg, Host: "h1", Count: count}
}

func shortRuntimeDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "te")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	t.Setenv("RUNTIME_DIRECTORY", d)
	return d
}

func TestErrorsFallsBackToFiles(t *testing.T) {
	out, errb := captureOut(t)
	shortRuntimeDir(t)
	prev := stateDir
	stateDir = t.TempDir()
	t.Cleanup(func() { stateDir = prev })
	writeJournal(t, errlog.Dir(stateDir), journalRec("abcdefabcdef", "from the file", time.Now().Add(-time.Hour), 2))

	if code := Main([]string{"errors"}); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "abcdefabcdef") || !strings.Contains(out.String(), "from the file") {
		t.Fatalf("%q", out.String())
	}
	if !strings.Contains(errb.String(), "daemon not reachable") {
		t.Fatalf("stderr %q", errb.String())
	}

	out.Reset()
	if code := Main([]string{"errors", "show", "abcdefabcdef"}); code != 0 {
		t.Fatalf("show exit %d", code)
	}
	if !strings.Contains(out.String(), "count      2\n") {
		t.Fatalf("%q", out.String())
	}

	errb.Reset()
	if code := Main([]string{"errors", "show", "000000000000"}); code != 1 || errb.String() != "daemon not reachable; reading "+errlog.Dir(stateDir)+"\nno error with id 000000000000\n" {
		t.Fatalf("exit %d %q", code, errb.String())
	}
}

func TestErrorsUnreadableJournal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	_, errb := captureOut(t)
	shortRuntimeDir(t)
	prev := stateDir
	stateDir = t.TempDir()
	t.Cleanup(func() { stateDir = prev })
	dir := errlog.Dir(stateDir)
	writeJournal(t, dir, journalRec("abcdefabcdef", "m", time.Now(), 1))
	if err := os.Chmod(filepath.Join(dir, errlog.FileName), 0); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"errors"}); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errb.String(), "cannot read the error journal") || !strings.Contains(errb.String(), "sudo trinetra errors") {
		t.Fatalf("%q", errb.String())
	}
}

type errorsOnlyAPI struct {
	core.API
	e core.ErrorsAPI
}

func (a errorsOnlyAPI) Errors() core.ErrorsAPI { return a.e }

func TestErrorsRefusesLimitedToken(t *testing.T) {
	out, errb := captureOut(t)
	rd := shortRuntimeDir(t)
	f := &fakeErrorsAPI{groups: twoGroups(), details: map[string]core.ErrorDetail{"bbbbbbbbbbbb": showDetail()}}
	ln, err := net.Listen("unix", filepath.Join(rd, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	tk := control.NewTokens()
	tk.Set("plugintok", control.Grant{PluginID: "p", Methods: map[string]bool{"Plugin.Hello": true}})
	tk.Set("admintok", control.Grant{Full: true})
	go func() { _ = control.ServeAuth(errorsOnlyAPI{e: f}, nil, ln, tk) }()

	if err := os.WriteFile(filepath.Join(rd, "token"), []byte("plugintok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"errors"}, {"errors", "show", "bbbbbbbbbbbb"}} {
		errb.Reset()
		out.Reset()
		if code := Main(args); code != 1 {
			t.Fatalf("%v: exit %d", args, code)
		}
		if errb.String() != errErrorsRefused+"\n" || out.Len() != 0 {
			t.Fatalf("%v: stderr %q stdout %q", args, errb.String(), out.String())
		}
	}
	if f.q != nil || f.getID != "" {
		t.Fatal("refused token reached the API")
	}

	if err := os.WriteFile(filepath.Join(rd, "token"), []byte("admintok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if code := Main([]string{"errors"}); code != 0 || !strings.Contains(out.String(), "bbbbbbbbbbbb") || errb.Len() != 0 {
		t.Fatalf("admin: exit %d out %q err %q", code, out.String(), errb.String())
	}
}

func TestErrorsUsageErrors(t *testing.T) {
	useErrorsAPI(t, &fakeErrorsAPI{})
	for _, args := range [][]string{
		{"errors", "--bogus"},
		{"errors", "show"},
		{"errors", "show", "a", "b"},
		{"errors", "show", "aaaaaaaaaaaa", "--bogus"},
		{"errors", "extra"},
		{"errors", "--since", "yesterday"},
		{"errors", "--since", "-1h"},
	} {
		out, errb := captureOut(t)
		if code := Main(args); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
		if !strings.Contains(errb.String(), usageErrors) || out.Len() != 0 {
			t.Fatalf("%v: stderr %q", args, errb.String())
		}
	}
}

func TestErrorsNotAStateWriter(t *testing.T) {
	if writesConfigOrState([]string{"errors"}) || writesConfigOrState([]string{"errors", "show", "x"}) {
		t.Fatal("errors is read-only")
	}
	if !strings.Contains(usage, "trinetra errors [--since 24h] [--component C] [--host H] [--json]") ||
		!strings.Contains(usage, "trinetra errors show <err_id> [--json]") {
		t.Fatal("usage missing errors")
	}
}

func TestParseSince(t *testing.T) {
	for in, want := range map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "90m": 90 * time.Minute, "1d12h": 0} {
		got, err := parseSince(in)
		if want == 0 {
			if err == nil {
				t.Errorf("%s: no error", in)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s = %v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "0h", "-2d", "0d", "d", "x"} {
		if _, err := parseSince(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAlertsSinceTakesDays(t *testing.T) {
	out, errb := captureOut(t)
	prev := stateDir
	stateDir = t.TempDir()
	t.Cleanup(func() { stateDir = prev })
	alog := NewAlertLog(filepath.Join(stateDir, "alertlog.jsonl"))
	if err := alog.AppendAlertEvent(AlertEvent{Time: time.Now().Add(-72 * time.Hour).Unix(), Key: "disk:/", Title: "three days old", Severity: "warning", Kind: "fire"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"alerts", "--since", "7d"}, {"alerts", "list", "--since", "7d"}, {"alerts", "--since", "24h"}} {
		out.Reset()
		if code := Main(args); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
		if shown := strings.Contains(out.String(), "three days old"); shown != (args[len(args)-1] == "7d") {
			t.Fatalf("%v: shown=%v\n%s", args, shown, out.String())
		}
	}
}

func TestTermLine(t *testing.T) {
	cases := map[string]string{
		"plain":              "plain",
		"\x1b[31mred\x1b[0m": "[31mred[0m",
		"a\u009b31mb":        "a31mb",
		"a\u202eb\u200bc":    "abc",
		"a\nb\tc\rd":         "a b cd",
		"bad\xffutf":         "bad\ufffdutf",
		"x\x7fy\x00z":        "xyz",
	}
	for in, want := range cases {
		if got := termLine(in); got != want {
			t.Errorf("termLine(%q) = %q, want %q", in, got, want)
		}
	}
	if got := termBlock("l1\n\tl2\r\n\x1b[1Al3\n"); got != "l1\n\tl2\n[1Al3" {
		t.Errorf("termBlock = %q", got)
	}
}

func TestErrorsDialMessages(t *testing.T) {
	_, errb := captureOut(t)
	rd := shortRuntimeDir(t)
	prev := stateDir
	stateDir = t.TempDir()
	t.Cleanup(func() { stateDir = prev })
	dir := errlog.Dir(stateDir)
	writeJournal(t, dir, journalRec("abcdefabcdef", "m", time.Now(), 1))

	ln, err := net.Listen("unix", filepath.Join(rd, "control.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	tk := control.NewTokens()
	tk.Set("admintok", control.Grant{Full: true})
	go func() { _ = control.ServeAuth(errorsOnlyAPI{e: &fakeErrorsAPI{}}, nil, ln, tk) }()

	tokPath := filepath.Join(rd, "token")
	if err := os.WriteFile(tokPath, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"errors"}); code != 0 || !strings.HasPrefix(errb.String(), "the daemon rejected the control token; reading "+dir+"\n") {
		t.Fatalf("exit %d %q", code, errb.String())
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(tokPath, 0); err != nil {
			t.Fatal(err)
		}
		errb.Reset()
		if code := Main([]string{"errors"}); code != 0 || !strings.HasPrefix(errb.String(), "cannot read the control token (run as root: sudo trinetra errors); reading "+dir+"\n") {
			t.Fatalf("exit %d %q", code, errb.String())
		}
	}
}
