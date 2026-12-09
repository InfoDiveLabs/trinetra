package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakeProc struct {
	done     chan error
	signals  []os.Signal
	killed   bool
	ignore   bool
	exitCode int
}

func newFakeProc() *fakeProc { return &fakeProc{done: make(chan error, 1)} }

func (p *fakeProc) Signal(s os.Signal) error {
	p.signals = append(p.signals, s)
	if !p.ignore {
		p.done <- nil
	}
	return nil
}

func (p *fakeProc) Kill() error {
	p.killed = true
	p.done <- errors.New("killed")
	return nil
}

func (p *fakeProc) Done() <-chan error { return p.done }

type watchRig struct {
	mu       sync.Mutex
	s        *supervisor
	tick     chan time.Time
	sigs     chan os.Signal
	out      bytes.Buffer
	sig      string
	buildErr error
	builds   int
	procs    []*fakeProc
	result   chan int
}

func newRig(initial string) *watchRig {
	r := &watchRig{tick: make(chan time.Time), sigs: make(chan os.Signal, 1), sig: initial, result: make(chan int, 1)}
	r.s = &supervisor{
		build: func() error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.builds++
			return r.buildErr
		},
		start: func() (proc, error) {
			p := newFakeProc()
			r.procs = append(r.procs, p)
			return p, nil
		},
		scan: func() (string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.sig, nil
		},
		tick:  r.tick,
		sigs:  r.sigs,
		out:   &r.out,
		grace: 20 * time.Millisecond,
	}
	return r
}

func (r *watchRig) set(sig string, err error) {
	r.mu.Lock()
	r.sig, r.buildErr = sig, err
	r.mu.Unlock()
}

func (r *watchRig) begin() { go func() { r.result <- r.s.run() }() }

func (r *watchRig) step(t *testing.T) {
	t.Helper()
	select {
	case r.tick <- time.Time{}:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor stopped reading ticks")
	}
}

func (r *watchRig) finish(t *testing.T) int {
	t.Helper()
	select {
	case code := <-r.result:
		return code
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not return")
		return -1
	}
}

func TestWatchKeepsRunningOnBuildFailure(t *testing.T) {
	r := newRig("a")
	r.begin()
	r.step(t)
	r.set("b", errors.New("main.go:3: syntax error"))
	r.step(t)
	r.step(t)
	r.step(t)
	r.step(t)
	if len(r.procs) != 1 || len(r.procs[0].signals) != 0 {
		t.Fatalf("starts %d, signals %v", len(r.procs), r.procs[0].signals)
	}
	if n := strings.Count(r.out.String(), "syntax error"); n != 1 || r.builds != 1 {
		t.Fatalf("error printed %d times, %d builds: %q", n, r.builds, r.out.String())
	}
	r.set("c", nil)
	r.step(t)
	r.step(t)
	if len(r.procs) != 2 || len(r.procs[0].signals) != 1 || r.procs[0].signals[0] != syscall.SIGTERM || r.builds != 2 {
		t.Fatalf("starts %d builds %d signals %v", len(r.procs), r.builds, r.procs[0].signals)
	}
	r.sigs <- syscall.SIGTERM
	if code := r.finish(t); code != 0 {
		t.Fatalf("code %d", code)
	}
}

func TestWatchExitsOnManifestChange(t *testing.T) {
	r := newRig("main.go\t1\t1\nplugin.json\t5\t1\n")
	r.begin()
	r.step(t)
	r.set("main.go\t1\t1\nplugin.json\t6\t2\n", nil)
	r.step(t)
	if code := r.finish(t); code != 3 {
		t.Fatalf("code %d", code)
	}
	if r.builds != 0 || len(r.procs) != 1 || len(r.procs[0].signals) != 1 {
		t.Fatalf("builds %d procs %d", r.builds, len(r.procs))
	}
	if !strings.Contains(r.out.String(), "plugin.json changed: permissions may have changed; run again") {
		t.Fatalf("%q", r.out.String())
	}
}

func TestWatchKillsAfterGrace(t *testing.T) {
	r := newRig("a")
	r.s.start = func() (proc, error) {
		p := newFakeProc()
		p.ignore = len(r.procs) == 0
		r.procs = append(r.procs, p)
		return p, nil
	}
	r.begin()
	r.step(t)
	r.set("b", nil)
	r.step(t)
	r.step(t)
	if !r.procs[0].killed || len(r.procs) != 2 {
		t.Fatalf("killed %v starts %d", r.procs[0].killed, len(r.procs))
	}
	r.sigs <- syscall.SIGINT
	r.finish(t)
	if len(r.procs[1].signals) != 1 || r.procs[1].signals[0] != syscall.SIGINT {
		t.Fatalf("%v", r.procs[1].signals)
	}
}

func TestWatchWaitsAfterCrash(t *testing.T) {
	r := newRig("a")
	r.begin()
	r.step(t)
	r.procs[0].done <- errors.New("exit status 1")
	r.step(t)
	r.step(t)
	if len(r.procs) != 1 || !strings.Contains(r.out.String(), "plugin exited: exit status 1") {
		t.Fatalf("starts %d %q", len(r.procs), r.out.String())
	}
	r.set("b", nil)
	r.step(t)
	r.step(t)
	if len(r.procs) != 2 {
		t.Fatalf("starts %d", len(r.procs))
	}
	r.sigs <- syscall.SIGTERM
	r.finish(t)
}

func TestWatchScanFileSet(t *testing.T) {
	dir := t.TempDir()
	for rel, body := range map[string]string{
		"main.go": "a", "plugin.json": "{}", "go.mod": "m", "sub/x.go": "x",
		"main_test.go": "t", "README.md": "r", "meta.json": "m",
		"testdata/f": "f", "sub/testdata/g": "g", "dist/demo/bin": "b",
	} {
		put(t, dir, rel, body)
	}
	a, err := scanFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"main.go\t", "plugin.json\t", "go.mod\t", "sub/x.go\t"} {
		if !strings.Contains(a, want) {
			t.Fatalf("%q missing from %q", want, a)
		}
	}
	for _, no := range []string{"_test.go", "README", "meta.json", "testdata", "dist"} {
		if strings.Contains(a, no) {
			t.Fatalf("%q in %q", no, a)
		}
	}
	put(t, dir, "README.md", "changed")
	put(t, dir, "dist/demo/bin", "changed")
	if b, _ := scanFiles(dir); b != a {
		t.Fatal("ignored files changed the scan")
	}
	put(t, dir, "main.go", "aa")
	if b, _ := scanFiles(dir); b == a {
		t.Fatal("size change not seen")
	}
}

func TestRunNeedsTrinetra(t *testing.T) {
	goVer(t)
	install(t, "")
	oldLook, oldGo := lookPath, goCmd
	t.Cleanup(func() { lookPath, goCmd = oldLook, oldGo })
	lookPath = func(string) (string, error) { return "", errors.New("not found") }
	goCmd = func(string, []string, io.Writer, io.Writer, ...string) error {
		t.Fatal("built before looking for trinetra")
		return nil
	}
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	code, _, stderr := do("run", dir)
	if code != 1 || !strings.Contains(stderr, "trinetra") || !strings.Contains(stderr, "install") {
		t.Fatalf("%d %q", code, stderr)
	}
}

func TestRunAttachesToDaemon(t *testing.T) {
	goVer(t)
	h := install(t, "")
	oldLook, oldGo := lookPath, goCmd
	t.Cleanup(func() { lookPath, goCmd = oldLook, oldGo })
	lookPath = func(string) (string, error) { return "/opt/bin/trinetra", nil }
	goCmd = func(_ string, _ []string, _, _ io.Writer, args ...string) error {
		for i, a := range args {
			if a == "-o" {
				return os.WriteFile(args[i+1], []byte("bin"), 0o755)
			}
		}
		return nil
	}
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	dist := filepath.Join(mustReal(t, dir), "dist", "demo")

	if code, _, stderr := do("run", dir); code != 0 {
		t.Fatalf("%d %q", code, stderr)
	}
	if got := strings.Join(h.execCalls[0], " "); got != "plugin dev "+dist || h.execBin[0] != "/opt/bin/trinetra" {
		t.Fatalf("%q %q", got, h.execBin[0])
	}

	sdk := sdkRoot(t)
	if code, _, stderr := do("run", "--watch", "--sdk-dir", sdk, dir); code != 0 {
		t.Fatalf("%d %q", code, stderr)
	}
	self, _ := os.Executable()
	args := h.execCalls[1]
	if len(args) != 5 || args[2] != dist || args[3] != "--bin" || args[4] != self {
		t.Fatalf("%q", args)
	}
	env := strings.Join(h.execEnv[1], "\n") + "\n"
	if !strings.Contains(env, "TRINETRA_PLUGIN_WATCH_DIR="+mustReal(t, dir)+"\n") || !strings.Contains(env, "TRINETRA_PLUGIN_WATCH_SDK="+mustReal(t, sdk)+"\n") {
		t.Fatalf("watch variables missing from the environment")
	}
}

func mustReal(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return p
	}
	return r
}

func TestWatchEndsWhenChildExitsCleanly(t *testing.T) {
	r := newRig("a")
	r.begin()
	r.step(t)
	r.procs[0].done <- nil
	if code := r.finish(t); code != 0 {
		t.Fatalf("code %d", code)
	}
}

func TestManifestChangeIsByContent(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "plugin.json", "{}")
	put(t, dir, "main.go", "a")
	a, _ := scanFiles(dir)
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "plugin.json"), later, later); err != nil {
		t.Fatal(err)
	}
	if b, _ := scanFiles(dir); b != a {
		t.Fatal("touching plugin.json changed the scan")
	}
	put(t, dir, "plugin.json", "{ }")
	b, _ := scanFiles(dir)
	if manifestLine(b) == manifestLine(a) {
		t.Fatal("content change not seen")
	}
}

func TestMaybeSupervise(t *testing.T) {
	t.Setenv(envWatchDir, "")
	t.Setenv(protocol.EnvPluginID, "")
	var errb bytes.Buffer
	if _, ok := maybeSupervise(&errb); ok {
		t.Fatal("ran without the environment")
	}
	dir := t.TempDir()
	put(t, dir, "plugin.json", "{}")
	t.Setenv(envWatchDir, dir)
	t.Setenv(protocol.EnvPluginID, "../evil")
	if code, ok := maybeSupervise(&errb); !ok || code != 1 || !strings.Contains(errb.String(), "not valid") {
		t.Fatalf("%d %v %q", code, ok, errb.String())
	}
	old := procStart
	t.Cleanup(func() { procStart = old })
	var got string
	procStart = func(bin string) (proc, error) {
		got = bin
		p := newFakeProc()
		p.done <- nil
		return p, nil
	}
	t.Setenv(protocol.EnvPluginID, "demo")
	if code, ok := maybeSupervise(&errb); !ok || code != 0 {
		t.Fatalf("%d %v", code, ok)
	}
	want := filepath.Join(dir, "dist", "demo", "bin", runtime.GOOS+"-"+runtime.GOARCH, "trinetra-plugin-demo")
	if got != want {
		t.Fatalf("%q != %q", got, want)
	}
}

func TestRebuildRefreshesAssets(t *testing.T) {
	goVer(t)
	oldGo := goCmd
	t.Cleanup(func() { goCmd = oldGo })
	goCmd = func(_ string, _ []string, _, _ io.Writer, args ...string) error {
		for i, a := range args {
			if a == "-o" {
				return os.WriteFile(args[i+1], []byte("bin"), 0o755)
			}
		}
		return nil
	}
	dir := filepath.Join(t.TempDir(), "demo")
	writePlugin(t, dir, "demo")
	put(t, dir, "files/a.txt", "one")
	put(t, dir, "contracts/c.json", "{}")
	dist := filepath.Join(dir, "dist", "demo")
	bin := filepath.Join(dist, "bin", runtime.GOOS+"-"+runtime.GOARCH, "trinetra-plugin-demo")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, dir, "files/a.txt", "two")
	os.Remove(filepath.Join(dir, "contracts/c.json"))
	if err := rebuild(dir, "", dist, bin); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dist, "files", "a.txt")); string(b) != "two" {
		t.Fatalf("files not copied: %q", b)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatal(err)
	}
}
