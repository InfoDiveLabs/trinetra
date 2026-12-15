package errlog

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func crashFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "crash-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func tmpFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestWriteCrashShape(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "errors")
	const cfgText = `{"telegram":{"token":"123456:SECRETSECRETSECRETSECRETSECRETSECRET"}}`
	c := CrashReport{
		Process:    "trinetra",
		Source:     "fatal",
		Record:     Record{Level: LevelError, Component: "daemon", Msg: "boom"},
		Stacks:     strings.Repeat("goroutine 1 [running]:\n", 3<<20/23+1),
		Version:    "v0.8.0",
		UptimeSec:  5,
		ConfigHash: strings.Repeat("a", 64),
	}
	name, err := WriteCrash(dir, c)
	if err != nil {
		t.Fatal(err)
	}
	if !crashNameRE.MatchString(name) {
		t.Fatalf("name %q", name)
	}
	p := filepath.Join(dir, name)
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
		t.Fatalf("mode %v", fi.Mode())
	}
	if di, _ := os.Lstat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode())
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), cfgText) || strings.Contains(string(raw), "SECRETSECRET") {
		t.Fatal("config text in report")
	}
	var got CrashReport
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Stacks) > MaxCrashStacks || len(got.Stacks) < MaxCrashStacks-64 {
		t.Fatalf("stacks %d", len(got.Stacks))
	}
	if cut := got.Stacks[:strings.LastIndex(got.Stacks, "\n")]; !strings.HasPrefix(c.Stacks, cut) {
		t.Fatal("stacks not the head")
	}
	if got.Process != "trinetra" || got.Source != "fatal" || got.Record.Msg != "boom" || got.Record.Level != LevelError ||
		got.Version != "v0.8.0" || got.UptimeSec != 5 || got.ConfigHash != c.ConfigHash || got.Time == "" {
		t.Fatalf("got %+v", got.Record)
	}
	back, err := ReadCrash(dir, name)
	if err != nil || back.Stacks != got.Stacks || back.Time != got.Time {
		t.Fatalf("ReadCrash %v", err)
	}
	if len(tmpFiles(t, dir)) != 0 {
		t.Fatal("tmp left")
	}
}

func TestWriteCrashCapsFields(t *testing.T) {
	dir := t.TempDir()
	long := strings.Repeat("x", 10000)
	name, err := WriteCrash(dir, CrashReport{
		Time: long, Process: long, Source: long, Version: long, ConfigHash: long,
		Record: Record{Msg: long, Stack: strings.Repeat("s", 100<<10), Fields: map[string]string{"k": "v\x1b[31m"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadCrash(dir, name)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{got.Time, got.Process, got.Source, got.Version, got.ConfigHash} {
		if len(s) > maxShort {
			t.Fatalf("len %d", len(s))
		}
	}
	if len(got.Record.Msg) > MaxMsg || len(got.Record.Stack) > MaxStack || strings.Contains(got.Record.Fields["k"], "\x1b") {
		t.Fatal("record not cleaned")
	}
}

func TestCrashLoopKeepsTen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "errors")
	j := Open(Options{Dir: dir})
	defer j.Close()
	out := filepath.Join(dir, "crash-output-trinetra.txt")
	for i := 0; i < 50; i++ {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, []byte("fatal error: round\n\ngoroutine 1 [running]:\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ok, err := AdoptCrashOutput(dir, "trinetra", j, "v1")
		if err != nil || !ok {
			t.Fatalf("round %d: %v %v", i, ok, err)
		}
	}
	if n := len(crashFiles(t, dir)); n != MaxCrashReports {
		t.Fatalf("%d crash reports", n)
	}
	outs, _ := filepath.Glob(filepath.Join(dir, "crash-output-*"))
	if len(outs) != 1 {
		t.Fatalf("outputs %v", outs)
	}
	if fi, err := os.Stat(out); err != nil || fi.Size() != 0 {
		t.Fatalf("output not empty: %v", err)
	}
	if len(tmpFiles(t, dir)) != 0 {
		t.Fatal("tmp left")
	}
	list, err := Crashes(dir)
	if err != nil || len(list) != MaxCrashReports {
		t.Fatalf("Crashes %d %v", len(list), err)
	}
}

func TestCrashReportIsAtomic(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	var sawTmp bool
	crashBeforeRename = func(tmp string) {
		if _, err := os.Lstat(tmp); err == nil {
			sawTmp = true
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { crashBeforeRename = nil }()
	_, err := WriteCrash(dir, CrashReport{Process: "trinetra", Source: "fatal", Stacks: "goroutine 1"})
	if err == nil || !sawTmp {
		t.Fatalf("err %v sawTmp %v", err, sawTmp)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if n := len(crashFiles(t, dir)); n != 0 {
		t.Fatalf("%d crash files after failed write", n)
	}
	crashBeforeRename = nil
	if err := os.WriteFile(filepath.Join(dir, ".crash-killed.tmp"), []byte(`{"time":"x","stac`), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := Crashes(dir)
	if err != nil || len(list) != 0 {
		t.Fatalf("partial listed: %v %v", list, err)
	}
	name, err := WriteCrash(dir, CrashReport{Process: "trinetra", Source: "fatal", Stacks: "goroutine 1"})
	if err != nil {
		t.Fatal(err)
	}
	if tmps := tmpFiles(t, dir); len(tmps) != 0 {
		t.Fatalf("tmp survives: %v", tmps)
	}
	files := crashFiles(t, dir)
	if len(files) != 1 || filepath.Base(files[0]) != name {
		t.Fatalf("files %v", files)
	}
	if _, err := ReadCrash(dir, name); err != nil {
		t.Fatal(err)
	}
}

func TestWriteCrashUniqueNames(t *testing.T) {
	dir := t.TempDir()
	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		name, err := WriteCrash(dir, CrashReport{Process: "trinetra", Source: "fatal"})
		if err != nil {
			t.Fatal(err)
		}
		if seen[name] {
			t.Fatalf("name reused %s", name)
		}
		seen[name] = true
	}
	if n := len(crashFiles(t, dir)); n != 5 {
		t.Fatalf("%d files", n)
	}
}

func TestWriteCrashDoesNotFollowPlantedSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for d := -200 * time.Millisecond; d <= 200*time.Millisecond; d += time.Millisecond {
		if err := os.Symlink(target, filepath.Join(dir, crashName(now.Add(d)))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := WriteCrash(dir, CrashReport{Process: "trinetra", Source: "fatal", Stacks: "x"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("victim changed: %q", b)
	}
	if n := len(crashFiles(t, dir)); n > MaxCrashReports {
		t.Fatalf("%d entries kept", n)
	}
}

func TestWriteCrashRefusesSymlinkDir(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "errors")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteCrash(link, CrashReport{Process: "trinetra"}); err == nil {
		t.Fatal("wrote through a symlinked directory")
	}
	if err := ArmCrashOutput(link, "trinetra"); err == nil {
		t.Fatal("armed through a symlinked directory")
	}
	if ents, _ := os.ReadDir(real); len(ents) != 0 {
		t.Fatalf("wrote %d entries", len(ents))
	}
}

func TestWriteCrashTightensDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteCrash(dir, CrashReport{Process: "trinetra"}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode())
	}
}

func TestReadCrashRefusesOtherNames(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "errors")
	if err := os.MkdirAll(filepath.Join(dir, "crash-x.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "journal.jsonl"), []byte(`{"time":"1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "journal.jsonl"), []byte(`{"time":"1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"../journal.jsonl", "crash-x.json/../../etc/passwd", "journal.jsonl", "", "crash-1.json/", "/crash-1.json", "crash-1.json\x00", "crash-../1.json"} {
		if _, err := ReadCrash(dir, n); !errors.Is(err, ErrCrashName) {
			t.Fatalf("%q: %v", n, err)
		}
	}
}

func TestReadCrashRefusesSymlinkAndNonRegular(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(target, []byte(`{"process":"trinetra"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "crash-20260101T000000.000Z.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCrash(dir, "crash-20260101T000000.000Z.json"); err == nil {
		t.Fatal("followed symlink")
	}
	if err := os.Mkdir(filepath.Join(dir, "crash-20260101T000001.000Z.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCrash(dir, "crash-20260101T000001.000Z.json"); err == nil {
		t.Fatal("read a directory")
	}
	list, err := Crashes(dir)
	if err != nil || len(list) != 0 {
		t.Fatalf("listed %v %v", list, err)
	}
}

func TestReadCrashRefusesHuge(t *testing.T) {
	dir := t.TempDir()
	name := "crash-20260101T000000.000Z.json"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"stacks":"`+strings.Repeat("a", maxCrashFile)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCrash(dir, name); err == nil {
		t.Fatal("read an oversized report")
	}
}

func TestArmRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(victim, []byte("secret config"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "crash-output-trinetra.txt")
	if err := os.Symlink(victim, out); err != nil {
		t.Fatal(err)
	}
	if err := ArmCrashOutput(dir, "trinetra"); err == nil {
		t.Fatal("armed through a symlink")
	}
	if ok, err := AdoptCrashOutput(dir, "trinetra", nil, "v1"); err == nil || ok {
		t.Fatalf("adopted through a symlink: %v %v", ok, err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "secret config" {
		t.Fatalf("victim changed: %q", b)
	}
	if n := len(crashFiles(t, dir)); n != 0 {
		t.Fatalf("%d reports from a symlink", n)
	}
}

func TestArmRefusesHardLink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("secret config"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victim, filepath.Join(dir, "crash-output-trinetra.txt")); err != nil {
		t.Skip(err)
	}
	if err := ArmCrashOutput(dir, "trinetra"); err == nil {
		t.Fatal("armed a hard link")
	}
	if ok, err := AdoptCrashOutput(dir, "trinetra", nil, "v1"); err == nil || ok {
		t.Fatalf("adopted a hard link: %v %v", ok, err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "secret config" {
		t.Fatalf("victim changed: %q", b)
	}
}

func TestCrashOutputRefusesBadProcess(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"", "../x", "trinetra/../../x", "web", "trinetra.txt"} {
		if err := ArmCrashOutput(dir, p); err == nil {
			t.Fatalf("armed %q", p)
		}
		if _, err := AdoptCrashOutput(dir, p, nil, ""); err == nil {
			t.Fatalf("adopted %q", p)
		}
	}
}

func TestArmCreatesPrivateEmptyFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "errors")
	t.Cleanup(func() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) })
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "crash-output-trinetra-web.txt")
	if err := os.WriteFile(out, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ArmCrashOutput(dir, "trinetra-web"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(out)
	if err != nil || fi.Size() != 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi.Mode(), err)
	}
}

func TestAdoptEmptyIsNoop(t *testing.T) {
	dir := t.TempDir()
	j := Open(Options{Dir: dir})
	defer j.Close()
	if ok, err := AdoptCrashOutput(dir, "trinetra", j, "v1"); ok || err != nil {
		t.Fatalf("missing: %v %v", ok, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "crash-output-trinetra.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := AdoptCrashOutput(dir, "trinetra", j, "v1"); ok || err != nil {
		t.Fatalf("empty: %v %v", ok, err)
	}
	if n := len(crashFiles(t, dir)); n != 0 {
		t.Fatalf("%d reports", n)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Fatalf("journal written: %v", err)
	}
}

func TestAdoptWritesJournalRecord(t *testing.T) {
	dir := t.TempDir()
	j := Open(Options{Dir: dir, Host: "h"})
	defer j.Close()
	content := "panic: boom\n\ngoroutine 1 [running]:\nmain.main()\n" + strings.Repeat("\t/src/main.go:12 +0x1d\n", 2000)
	if err := os.WriteFile(filepath.Join(dir, "crash-output-trinetra-web.txt"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, err := AdoptCrashOutput(dir, "trinetra-web", j, "v9")
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var r Record
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &r); err != nil {
		t.Fatal(err)
	}
	if r.Msg != "previous run crashed" || r.Level != LevelError || r.Component != "web" || len(r.Stack) > MaxStack || len(r.Stack) < MaxStack-64 || !strings.HasPrefix(r.Stack, "panic: boom") || r.Version != "v9" {
		t.Fatalf("record %+v", r.Msg)
	}
	list, err := Crashes(dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	c, err := ReadCrash(dir, list[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	if c.Source != "runtime" || c.Process != "trinetra-web" || c.Stacks != content || c.Version != "v9" || c.Record.Msg != "previous run crashed" {
		t.Fatalf("report %+v", c.Record)
	}
}

func TestAdoptCapsHugeOutput(t *testing.T) {
	dir := t.TempDir()
	big := "fatal error: x\n" + strings.Repeat("main.f(0x1, 0x2)\n", 3<<20/17)
	if err := os.WriteFile(filepath.Join(dir, "crash-output-trinetra.txt"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := AdoptCrashOutput(dir, "trinetra", nil, ""); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	list, _ := Crashes(dir)
	c, err := ReadCrash(dir, list[0].Name)
	if err != nil || len(c.Stacks) > MaxCrashStacks || len(c.Stacks) < MaxCrashStacks-64 || !strings.HasPrefix(c.Stacks, "fatal error: x") {
		t.Fatalf("%d %v", len(c.Stacks), err)
	}
}

func TestCrashesNewestFirst(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"crash-20260101T000000.000Z.json", "crash-20260301T000000.000Z.json", "crash-20260201T000000.000Z.json"} {
		b, _ := json.Marshal(CrashReport{Time: n[6:25], Process: "trinetra", Source: "panic", Record: Record{Msg: "m" + n[10:12]}})
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "journal.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := Crashes(dir)
	if err != nil || len(list) != 3 {
		t.Fatalf("%v %v", list, err)
	}
	if list[0].Name != "crash-20260301T000000.000Z.json" || list[2].Name != "crash-20260101T000000.000Z.json" {
		t.Fatalf("order %v", list)
	}
	if list[0].Process != "trinetra" || list[0].Source != "panic" || list[0].Msg != "m03" || list[0].Time == "" {
		t.Fatalf("info %+v", list[0])
	}
	if l, err := Crashes(filepath.Join(dir, "missing")); err != nil || len(l) != 0 {
		t.Fatalf("missing dir: %v %v", l, err)
	}
}

func runCrashHelperWith(t *testing.T, test, mode, want string, before func(dir string)) CrashReport {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+test+"$", "-test.timeout=0")
	cmd.Env = append(os.Environ(), "ERRLOG_CRASH_HELPER="+mode, "ERRLOG_CRASH_DIR="+dir)
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if ctx.Err() != nil {
		t.Fatalf("helper hung: %v\n%s", ctx.Err(), out)
	}
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), want) {
		t.Fatalf("helper output: %s", out)
	}
	if before != nil {
		before(dir)
	}
	ok, err := AdoptCrashOutput(dir, "trinetra", nil, "v1")
	if err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	list, _ := Crashes(dir)
	if len(list) != 1 {
		t.Fatalf("%v", list)
	}
	c, err := ReadCrash(dir, list[0].Name)
	if err != nil || c.Source != "runtime" || !strings.Contains(c.Stacks, "goroutine ") {
		t.Fatalf("%v %q", err, c.Stacks)
	}
	return c
}

func runCrashHelper(t *testing.T, test, mode, want string) CrashReport {
	t.Helper()
	return runCrashHelperWith(t, test, mode, want, nil)
}

func crashHelper(mode string) {
	if os.Getenv("ERRLOG_CRASH_HELPER") != mode {
		return
	}
	if err := ArmCrashOutput(os.Getenv("ERRLOG_CRASH_DIR"), "trinetra"); err != nil {
		os.Exit(3)
	}
	if mode == "quit" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGQUIT)
	}
	if mode == "panic" {
		done := make(chan struct{})
		go func() { panic("helper boom") }()
		<-done
	}
	if mode == "fatal" {
		var mu sync.Mutex
		mu.Unlock()
	}
	select {}
}

func TestRuntimeFatalIsKept(t *testing.T) {
	crashHelper("fatal")
	var raw string
	c := runCrashHelperWith(t, "TestRuntimeFatalIsKept", "fatal", "fatal error: sync: unlock of unlocked mutex", func(dir string) {
		b, err := os.ReadFile(filepath.Join(dir, "crash-output-trinetra.txt"))
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	})
	if !strings.HasPrefix(raw, "\ngoroutine ") || strings.Contains(raw, "fatal error") {
		t.Fatalf("runtime file changed shape: %q", raw)
	}
	if c.Stacks != runtimeHeader+raw {
		t.Fatalf("%q", c.Stacks)
	}
	if strings.Contains(c.Stacks, "fatal error") {
		t.Fatal("report claims a kind it cannot see")
	}
}

func TestRuntimeSignalKeepsItsLine(t *testing.T) {
	crashHelper("quit")
	c := runCrashHelperWith(t, "TestRuntimeSignalKeepsItsLine", "quit", "SIGQUIT", nil)
	if !strings.HasPrefix(c.Stacks, "SIGQUIT") {
		t.Fatalf("%q", c.Stacks[:min(len(c.Stacks), 200)])
	}
}

func TestRuntimePanicIsKept(t *testing.T) {
	crashHelper("panic")
	c := runCrashHelper(t, "TestRuntimePanicIsKept", "panic", "panic: helper boom")
	if !strings.HasPrefix(c.Stacks, "panic: helper boom") {
		t.Fatalf("%q", c.Stacks)
	}
}

func TestCrashReportRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	const tok = "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	big := strings.Repeat("main.f()\n", MaxCrashStacks/9) + tok
	name, err := WriteCrash(dir, CrashReport{
		Process: "trinetra",
		Record:  Record{Msg: "panic: password=hunter2 " + tok, Stack: "x " + tok, Fields: map[string]string{"argv": "a", "k": tok}},
		Stacks:  "panic: " + tok + "\n" + big,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "ABCDEFGHIJ") || strings.Contains(string(raw), "hunter2") || strings.Contains(string(raw), `"argv"`) {
		t.Fatalf("secret kept: %s", raw[:300])
	}
	if strings.Contains(string(raw), "ghp_ABC") {
		t.Fatal("token cut at the cap kept its head")
	}
}

func TestAdoptRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	j := Open(Options{Dir: dir})
	defer j.Close()
	if err := os.WriteFile(filepath.Join(dir, "crash-output-trinetra.txt"), []byte("panic: token=SuperSecretValue123\n\ngoroutine 1 [running]:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := AdoptCrashOutput(dir, "trinetra", j, ""); !ok || err != nil {
		t.Fatal(ok, err)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		if strings.Contains(string(b), "SuperSecretValue123") {
			t.Fatalf("%s keeps the secret", e.Name())
		}
	}
}

func TestPruneIgnoresFutureNames(t *testing.T) {
	dir := t.TempDir()
	planted := []string{"crash-99990.json", "crash-99991.json"}
	for y := 2090; y < 2100; y++ {
		planted = append(planted, crashName(time.Date(y, 1, 1, 0, 0, 0, 0, time.UTC)))
	}
	for _, n := range planted {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var real []string
	for i := 0; i < MaxCrashReports+3; i++ {
		name, err := WriteCrash(dir, CrashReport{Process: "trinetra"})
		if err != nil {
			t.Fatal(err)
		}
		real = append(real, name)
	}
	for _, n := range real[3:] {
		if _, err := os.Lstat(filepath.Join(dir, n)); err != nil {
			t.Fatalf("real report %s pushed out: %v", n, err)
		}
	}
	for _, n := range real[:3] {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			t.Fatalf("old report %s kept beyond the cap", n)
		}
	}
}

func TestAdoptKeepsFileWhenBothWritesFail(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	j := Open(Options{Dir: filepath.Join(blocker, "errors"), Stderr: io.Discard})
	defer j.Close()
	out := filepath.Join(dir, "crash-output-trinetra.txt")
	if err := os.WriteFile(out, []byte("panic: x\n\ngoroutine 1 [running]:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	crashBeforeRename = func(string) { _ = os.Chmod(dir, 0o500) }
	defer func() { crashBeforeRename = nil; _ = os.Chmod(dir, 0o700) }()
	if ok, err := AdoptCrashOutput(dir, "trinetra", j, ""); !ok || err == nil {
		t.Fatalf("%v %v", ok, err)
	}
	if fi, err := os.Stat(out); err != nil || fi.Size() == 0 {
		t.Fatalf("only copy truncated: %v", err)
	}
	crashBeforeRename = nil
	_ = os.Chmod(dir, 0o700)
	if ok, err := AdoptCrashOutput(dir, "trinetra", nil, ""); !ok || err != nil {
		t.Fatalf("retry %v %v", ok, err)
	}
	if fi, _ := os.Stat(out); fi.Size() != 0 {
		t.Fatal("not truncated after the report was kept")
	}
}
