package pluginhost

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/control"
	"github.com/InfoDiveLabs/trinetra/internal/hostlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type logRig struct {
	h     *Host
	reg   *Registrar
	inv   *fakeInv
	root  string
	mu    sync.Mutex
	now   time.Time
	gate  chan struct{}
	enter chan struct{}
	openE error
}

func newLogRig(t *testing.T) *logRig {
	t.Helper()
	r := &logRig{reg: NewRegistrar(control.NewTokens()), inv: newFakeInv(), root: t.TempDir(), now: time.Unix(1_800_000_000, 0)}
	r.h = NewHost(HostDeps{
		Inventory: func() plugin.Inventory { return r.inv }, Registrar: r.reg,
		Now:      func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now },
		LogRoots: func() []string { return []string{r.root} },
		LogOpen: func(p hostlog.Policy, path string) (*os.File, os.FileInfo, error) {
			r.mu.Lock()
			gate, enter, oe := r.gate, r.enter, r.openE
			r.mu.Unlock()
			if enter != nil {
				enter <- struct{}{}
			}
			if gate != nil {
				<-gate
			}
			if oe != nil {
				return nil, nil, oe
			}
			if err := p.Allows(path); err != nil {
				return nil, nil, err
			}
			f, err := os.Open(path)
			if err != nil {
				return nil, nil, err
			}
			fi, err := f.Stat()
			if err != nil {
				f.Close()
				return nil, nil, err
			}
			return f, fi, nil
		},
	})
	return r
}

func (r *logRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func (r *logRig) enable(t *testing.T, id, hostAPI string, patterns []string, perms ...manifest.Permission) {
	t.Helper()
	p := enabledPlugin(id, perms...)
	p.Manifest.HostAPI = hostAPI
	p.GrantedScope = manifest.Scope{LogFiles: patterns}
	r.inv.add(p)
	if _, err := r.reg.Register(id, perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Hello(id, identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
}

func (r *logRig) write(t *testing.T, rel, body string) string {
	t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

var logsFiles = manifest.PermLogsFiles

func TestLogFilesNeedsPermission(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, manifest.PermMetricsRead)
	p := r.write(t, "a.log", "x")
	if _, err := r.h.LogFiles("probe"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("LogFiles: %v", err)
	}
	if _, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p}); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("ReadLogFile: %v", err)
	}
	for _, m := range []string{protocol.MethodLogFiles, protocol.MethodReadLogFile} {
		if protocol.AllowedMethods([]manifest.Permission{manifest.PermMetricsRead})[m] || !protocol.AllowedMethods([]manifest.Permission{logsFiles})[m] {
			t.Fatalf("MethodPermissions[%s] wrong", m)
		}
	}
}

func TestLogFilesNeedsHostAPI12(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "old", "^1.1", []string{r.root + "/*.log"}, logsFiles)
	p := r.write(t, "a.log", "x")
	_, err := r.h.LogFiles("old")
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "Plugin.LogFiles needs host_api ^1.2") {
		t.Fatal(err)
	}
	_, err = r.h.ReadLogFile("old", protocol.ReadLogFileRequest{Path: p})
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "Plugin.ReadLogFile needs host_api ^1.2") {
		t.Fatal(err)
	}
}

func TestReadLogFileUsesGrantedScopeNotManifest(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/a/*.log"}, logsFiles)
	inst, _ := r.inv.Get("probe")
	inst.Manifest.LogFiles = []string{r.root + "/b/*.log"}
	r.inv.add(inst)
	r.write(t, "a/x.log", "xx")
	pb := r.write(t, "b/y.log", "secret")
	_, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: pb})
	if !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("manifest pattern honoured: %v", err)
	}
	if got, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: r.root + "/a/x.log"}); err != nil || string(got.Data) != "xx" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestReadLogFileBounds(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	big := strings.Repeat("0123456789", 40<<10)
	p := r.write(t, "a.log", big)
	read := func(req protocol.ReadLogFileRequest) protocol.ReadLogFileResponse {
		t.Helper()
		req.Path = p
		got, err := r.h.ReadLogFile("probe", req)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if g := read(protocol.ReadLogFileRequest{}); len(g.Data) != protocol.DefaultLogRead || g.EOF || g.Size != int64(len(big)) || g.Offset != 0 || g.ID == "" {
		t.Fatalf("default: %d eof=%v size=%d", len(g.Data), g.EOF, g.Size)
	}
	if g := read(protocol.ReadLogFileRequest{Max: 1 << 30}); len(g.Data) != protocol.MaxLogRead {
		t.Fatalf("clamp: %d", len(g.Data))
	}
	if g := read(protocol.ReadLogFileRequest{Offset: -100}); string(g.Data) != big[len(big)-100:] || g.Offset != int64(len(big)-100) || !g.EOF {
		t.Fatalf("tail: %q off=%d eof=%v", g.Data, g.Offset, g.EOF)
	}
	if g := read(protocol.ReadLogFileRequest{Offset: -(1 << 40)}); g.Offset != 0 || len(g.Data) != protocol.DefaultLogRead {
		t.Fatalf("far tail: off=%d n=%d", g.Offset, len(g.Data))
	}
	if g := read(protocol.ReadLogFileRequest{Offset: int64(len(big)) + 50}); len(g.Data) != 0 || !g.EOF || g.Size != int64(len(big)) {
		t.Fatalf("past end: %+v", g)
	}
	if g := read(protocol.ReadLogFileRequest{Offset: 5, Max: 3}); string(g.Data) != "567" || g.Offset != 5 {
		t.Fatalf("mid: %+v", g)
	}
	if _, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p, Max: -1}); err == nil {
		t.Fatal("negative max accepted")
	}
}

func TestReadLogFileBudget(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	r.enable(t, "other", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	p := r.write(t, "a.log", strings.Repeat("x", protocol.MaxLogRead+10))
	req := protocol.ReadLogFileRequest{Path: p, Max: protocol.MaxLogRead}
	for i := 0; i < protocol.LogBytesPerMinute/protocol.MaxLogRead; i++ {
		if _, err := r.h.ReadLogFile("probe", req); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}
	if _, err := r.h.ReadLogFile("probe", req); !errors.Is(err, protocol.ErrRateLimited) || !strings.Contains(err.Error(), "rate limited") || protocol.WireError(err.Error()) == nil || !errors.Is(protocol.WireError(err.Error()), protocol.ErrRateLimited) {
		t.Fatalf("over budget: %v", err)
	}
	if _, err := r.h.ReadLogFile("other", req); err != nil {
		t.Fatalf("other plugin: %v", err)
	}
	r.advance(61 * time.Second)
	if _, err := r.h.ReadLogFile("probe", req); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestReadLogFileBudgetChargesBytesReturned(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	p := r.write(t, "a.log", "tiny")
	for i := 0; i < 10; i++ {
		if _, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p, Max: protocol.MaxLogRead}); err != nil {
			t.Fatal(err)
		}
	}
	r.mu.Lock()
	used := r.h.logRead.used("probe", r.now)
	r.mu.Unlock()
	if used != 40 {
		t.Fatalf("charged %d bytes, want 40", used)
	}
}

func TestReadLogFileCallBudget(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	p := r.write(t, "a.log", "x")
	for i := 0; i < protocol.LogCallsPerMinute; i++ {
		if _, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p}); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p}); !errors.Is(err, protocol.ErrRateLimited) || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("%v", err)
	}
}

func TestReadLogFileInflight(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	p := r.write(t, "a.log", "x")
	r.mu.Lock()
	r.gate, r.enter = make(chan struct{}), make(chan struct{})
	gate, enter := r.gate, r.enter
	r.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxLogInflight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p})
		}()
		<-enter
	}
	if _, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p}); !errors.Is(err, protocol.ErrBusy) || !strings.Contains(err.Error(), "too many log reads in flight") || !errors.Is(protocol.WireError(err.Error()), protocol.ErrBusy) {
		t.Fatalf("%v", err)
	}
	close(gate)
	wg.Wait()
	r.mu.Lock()
	r.gate, r.enter = nil, nil
	r.mu.Unlock()
	if _, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p}); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestReadLogFileUnreadableNamesUser(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	p := r.write(t, "a.log", "x")
	r.mu.Lock()
	r.openE = &os.PathError{Op: "openat", Path: "/secret/elsewhere", Err: syscall.EACCES}
	r.mu.Unlock()
	_, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p})
	if err == nil || !strings.Contains(err.Error(), "Trinetra runs as") || !strings.Contains(err.Error(), p) || strings.Contains(err.Error(), "/secret/elsewhere") {
		t.Fatalf("%v", err)
	}
}

func TestReadLogFileErrorsDoNotLeakUngrantedPaths(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	denied := r.write(t, "auth.log", "secret")
	other := r.write(t, "notes.txt", "x")
	missing := filepath.Join(r.root, "missing.txt")
	var msgs []string
	for _, p := range []string{denied, other, missing, "/etc/shadow", "relative"} {
		_, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p})
		if !errors.Is(err, protocol.ErrPermissionDenied) {
			t.Fatalf("%s: %v", p, err)
		}
		msgs = append(msgs, err.Error())
	}
	for i, m := range msgs {
		if strings.Contains(m, "auth") || strings.Contains(m, "shadow") || strings.Contains(m, "notes") {
			t.Errorf("%d leaks a path: %s", i, m)
		}
		if m != msgs[0] {
			t.Errorf("refusal %d differs: %q vs %q", i, m, msgs[0])
		}
	}
}

func TestReadLogFileMissingGrantedFileIsNotFound(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	_, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: r.root + "/gone.log"})
	if !errors.Is(err, protocol.ErrNoLogFile) || !strings.Contains(err.Error(), "does not exist") || errors.Is(err, protocol.ErrPermissionDenied) || !errors.Is(protocol.WireError(err.Error()), protocol.ErrNoLogFile) {
		t.Fatalf("%v", err)
	}
}

func TestRotationChangesID(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/access.log*"}, logsFiles)
	p := r.write(t, "access.log", "old\n")
	first, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p, p+".1"); err != nil {
		t.Fatal(err)
	}
	r.write(t, "access.log", "new\n")
	next, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p})
	if err != nil || next.ID == first.ID || string(next.Data) != "new\n" {
		t.Fatalf("%+v %v", next, err)
	}
	rotated, err := r.h.ReadLogFile("probe", protocol.ReadLogFileRequest{Path: p + ".1"})
	if err != nil || rotated.ID != first.ID || string(rotated.Data) != "old\n" {
		t.Fatalf("%+v %v", rotated, err)
	}
}

func TestLogFilesUsesInjectedList(t *testing.T) {
	r := newLogRig(t)
	r.enable(t, "probe", "^1.2", []string{r.root + "/*.log"}, logsFiles)
	var got hostlog.Policy
	var gotMax int
	r.h.d.LogList = func(p hostlog.Policy, max int) ([]protocol.LogFileInfo, bool, error) {
		got, gotMax = p, max
		return []protocol.LogFileInfo{{Path: "/x", ID: "1:2"}}, true, nil
	}
	resp, err := r.h.LogFiles("probe")
	if err != nil || !resp.Truncated || len(resp.Files) != 1 || gotMax != protocol.MaxLogFilesListed ||
		len(got.Patterns) != 1 || got.Patterns[0] != r.root+"/*.log" || len(got.Roots) != 1 || got.Roots[0] != r.root {
		t.Fatalf("%+v %v %+v %d", resp, err, got, gotMax)
	}
	r.h.d.LogList = func(hostlog.Policy, int) ([]protocol.LogFileInfo, bool, error) { return nil, false, nil }
	if resp, err := r.h.LogFiles("probe"); err != nil || resp.Files == nil {
		t.Fatalf("an empty list must be [] not null: %+v %v", resp, err)
	}
}
