package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func recordRun(t *testing.T, fail func(string) bool) *[]string {
	t.Helper()
	orig := ghRun
	t.Cleanup(func() { ghRun = orig })
	var calls []string
	ghRun = func(args ...string) error {
		s := strings.Join(args, " ")
		calls = append(calls, s)
		if fail != nil && fail(s) {
			return errors.New("boom")
		}
		return nil
	}
	return &calls
}

func TestSweepQueueOneDispatchPerRepo(t *testing.T) {
	calls := recordRun(t, nil)
	q := &sweepQueue{}
	q.add("r", "a-v1.0.0", true)
	q.add("r", "b-v1.0.0", true)
	q.add("r", "c-v1.0.0", true)
	if err := q.flush(io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0] != "workflow run release.yml -R r -f tag=c-v1.0.0" {
		t.Fatalf("calls: %v", *calls)
	}
}

func TestSweepQueueEmptyFlushDoesNothing(t *testing.T) {
	calls := recordRun(t, nil)
	var out bytes.Buffer
	if err := (&sweepQueue{}).flush(&out); err != nil || len(*calls) != 0 || out.Len() != 0 {
		t.Fatalf("err=%v calls=%v out=%q", err, *calls, out.String())
	}
	var nilQ *sweepQueue
	nilQ.add("r", "t", true)
	if err := nilQ.flush(&out); err != nil || len(*calls) != 0 {
		t.Fatalf("nil queue: %v %v", err, *calls)
	}
}

func TestSweepQueueNoTagOmitsInput(t *testing.T) {
	calls := recordRun(t, nil)
	q := &sweepQueue{}
	q.add("x/y", "", false)
	q.add("x/y", "t-v1.0.0", true)
	q.add("x/y", "", false)
	q.add("p/q", "", false)
	if err := q.flush(io.Discard); err != nil {
		t.Fatal(err)
	}
	want := []string{"workflow run release.yml -R x/y -f tag=t-v1.0.0", "workflow run release.yml -R p/q"}
	if strings.Join(*calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls: %v", *calls)
	}
}

func TestSweepQueueRequiredFailureIsError(t *testing.T) {
	recordRun(t, func(string) bool { return true })
	q := &sweepQueue{}
	q.add("r", "a-v1.0.0", true)
	err := q.flush(io.Discard)
	if err == nil || !strings.Contains(err.Error(), "gh workflow run release.yml -R r -f tag=a-v1.0.0") {
		t.Fatalf("err = %v", err)
	}
}

func TestSweepQueueOptionalFailureIsWarning(t *testing.T) {
	recordRun(t, func(string) bool { return true })
	q := &sweepQueue{}
	q.add("r", "", false)
	var out bytes.Buffer
	if err := q.flush(&out); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out.String(), "warning") || !strings.Contains(out.String(), "gh workflow run release.yml -R r") {
		t.Fatalf("out = %q", out.String())
	}
}

func batchGH(t *testing.T, ids []string, failUpload string) *[]string {
	t.Helper()
	origRun, origOut := ghRun, ghOutput
	t.Cleanup(func() { ghRun, ghOutput = origRun, origOut })
	var calls []string
	ghOutput = func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[0] == "api" {
			var parts []string
			for _, id := range ids {
				parts = append(parts, `{"tag_name":"`+id+`-v0.1.0","draft":true,"created_at":"2026-01-01T00:00:00Z","assets":[]}`)
			}
			return []byte("[" + strings.Join(parts, ",") + "]"), nil
		}
		return []byte(`{"isDraft":true,"assets":[{"name":"` + args[2][:strings.Index(args[2], "-v")] + `-0.1.0-build.tgz"}]}`), nil
	}
	ghRun = func(args ...string) error {
		s := strings.Join(args, " ")
		calls = append(calls, s)
		if failUpload != "" && strings.Contains(s, "release upload "+failUpload) {
			return errors.New("boom")
		}
		if args[0] == "release" && args[1] == "download" {
			id := args[2][:strings.Index(args[2], "-v")]
			m := strings.Replace(cosignManifest, `"id":"uptime"`, `"id":"`+id+`"`, 1)
			for i, a := range args {
				if a == "--dir" {
					return os.WriteFile(filepath.Join(args[i+1], id+"-0.1.0-build.tgz"), buildTgz(t, m, pluginKey(1)), 0o644)
				}
			}
		}
		return nil
	}
	return &calls
}

func runBatch(t *testing.T, ids []string, failUpload string) (*[]string, error) {
	t.Helper()
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	calls := batchGH(t, ids, failUpload)
	orig := openConfirmTTY
	t.Cleanup(func() { openConfirmTTY = orig })
	openConfirmTTY = func() (io.ReadWriteCloser, error) {
		return fakeTTY{r: strings.NewReader("a\n"), w: io.Discard}, nil
	}
	o := cosignOpts{keyFile: "k", repo: defaultPluginRepo}
	return calls, cosignInteractive(o, pluginKeys(), newSess(), io.Discard)
}

func TestInteractiveBatchDispatchesOnceAfterAllUploads(t *testing.T) {
	calls, err := runBatch(t, []string{"alpha", "beta", "gamma"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, c := range *calls {
		switch {
		case strings.HasPrefix(c, "release upload"):
			seq = append(seq, "upload")
		case strings.HasPrefix(c, "workflow run"):
			seq = append(seq, "dispatch")
		}
	}
	if strings.Join(seq, ",") != "upload,upload,upload,dispatch" {
		t.Fatalf("sequence %v in %v", seq, *calls)
	}
}

func TestBatchFlushesWhenOneItemFails(t *testing.T) {
	calls, err := runBatch(t, []string{"alpha", "beta", "gamma"}, "beta-v0.1.0")
	if err == nil {
		t.Fatal("expected failure")
	}
	var dispatches []string
	for _, c := range *calls {
		if strings.HasPrefix(c, "workflow run") {
			dispatches = append(dispatches, c)
		}
	}
	if len(dispatches) != 1 || !strings.HasSuffix(dispatches[0], "-f tag=gamma-v0.1.0") {
		t.Fatalf("dispatches: %v", dispatches)
	}
}

func TestCosignPluginShowsBuildInfo(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	view := `{"isDraft":true,"assets":[{"name":"uptime-0.1.0-build.tgz"},{"name":"build-info.json"}]}`
	f := &fakeGH{view: view, tgz: buildTgz(t, cosignManifest, pluginKey(1)),
		buildInfo: `{"trinetra_ref":"v0.7.0\u001b[31m","trinetra_commit":"abc123","go":"go1.27.5","extra":{"x":1}}`}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "built from (reported by CI, unsigned): trinetra v0.7.0??31m (abc123), go1.27.5") {
		t.Fatalf("out = %q", out.String())
	}
	if strings.ContainsRune(out.String(), 0x1b) {
		t.Fatal("raw control byte printed")
	}
}

func TestCosignPluginWithoutBuildInfo(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	f := &fakeGH{view: draftView, tgz: buildTgz(t, cosignManifest, pluginKey(1))}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "built from (reported by CI, unsigned): not recorded") {
		t.Fatalf("out = %q", out.String())
	}
}

func TestBuildInfoLabelFirstAndBounded(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	view := `{"isDraft":true,"assets":[{"name":"uptime-0.1.0-build.tgz"},{"name":"build-info.json"}]}`
	pad := strings.Repeat(" ", 500) + "\\nco-signed OK"
	f := &fakeGH{view: view, tgz: buildTgz(t, cosignManifest, pluginKey(1)),
		buildInfo: `{"trinetra_ref":"` + pad + `","trinetra_commit":"abc","go":"` + strings.Repeat("g", 1000) + `"}`}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, "built from") {
			line = l
		}
	}
	if !strings.HasPrefix(line, "built from (reported by CI, unsigned): trinetra ") {
		t.Fatalf("label not first: %q", out.String())
	}
	if len(line) > len(buildInfoLabel)+len("trinetra  (), ")+3*64 || strings.Contains(line, "  ") {
		t.Fatalf("not bounded/clean (%d): %q", len(line), line)
	}
}

func TestBuildInfoMissingFields(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	view := `{"isDraft":true,"assets":[{"name":"uptime-0.1.0-build.tgz"},{"name":"build-info.json"}]}`
	f := &fakeGH{view: view, tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: `{"go":"go1.27.5"}`}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "built from (reported by CI, unsigned): not recorded (fields missing)") {
		t.Fatalf("out = %q", out.String())
	}
}

func TestCosignPluginRequiresQueue(t *testing.T) {
	f := &fakeGH{view: draftView, tgz: buildTgz(t, cosignManifest, pluginKey(1))}
	f.install(t)
	o := pluginOpts()
	o.sweeps = nil
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(o, tg, pluginKeys(), newSess(), io.Discard); err == nil || f.ran("release upload") {
		t.Fatalf("err=%v calls=%v", err, f.calls)
	}
}

func TestShellQuoteManualCommand(t *testing.T) {
	if got := shellQuote("a b'c"); got != `'a b'\''c'` {
		t.Fatalf("got %s", got)
	}
	if got := shellQuote("tag=x-v1.0.0+b"); got != "tag=x-v1.0.0+b" {
		t.Fatalf("got %s", got)
	}
}

func raiseInterrupt(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		if w := activeWatch.Load(); w != nil && w.interrupted() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("interrupt not recorded")
}

func TestInterruptMidBatchStopsBeforeNextItemAndDispatches(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	calls := batchGH(t, []string{"alpha", "beta", "gamma"}, "")
	inner := ghRun
	ghRun = func(args ...string) error {
		err := inner(args...)
		if len(args) > 2 && args[1] == "upload" && args[2] == "alpha-v0.1.0" {
			raiseInterrupt(t)
		}
		return err
	}
	orig := openConfirmTTY
	t.Cleanup(func() { openConfirmTTY = orig })
	openConfirmTTY = func() (io.ReadWriteCloser, error) {
		return fakeTTY{r: strings.NewReader("a\n"), w: io.Discard}, nil
	}
	out := &lockedBuffer{}
	err := cosignInteractive(cosignOpts{keyFile: "k", repo: defaultPluginRepo}, pluginKeys(), newSess(), out)
	if !errors.Is(err, errInterrupted) {
		t.Fatalf("err = %v", err)
	}
	var uploads, dispatches []string
	for _, c := range *calls {
		switch {
		case strings.HasPrefix(c, "release upload"):
			uploads = append(uploads, c)
		case strings.HasPrefix(c, "workflow run"):
			dispatches = append(dispatches, c)
		}
	}
	if len(uploads) != 1 || len(dispatches) != 1 || !strings.HasSuffix(dispatches[0], "-f tag=alpha-v0.1.0") {
		t.Fatalf("uploads %v dispatches %v", uploads, dispatches)
	}
	if !strings.Contains(out.String(), "interrupt received; abandoning the current item, then starting the registry workflow for signatures already uploaded") {
		t.Fatalf("out = %q", out.String())
	}
}

func TestInterruptDuringFinalDispatchPrintsManualCommand(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	batchGH(t, []string{"alpha"}, "")
	inner := ghRun
	ghRun = func(args ...string) error {
		if len(args) > 1 && args[0] == "workflow" {
			raiseInterrupt(t)
			return errors.New("killed")
		}
		return inner(args...)
	}
	tg, _ := classifyTarget("alpha-v0.1.0")
	o := cosignOpts{repo: defaultPluginRepo, keyFile: "k"}
	err := cosignSingle(o, tg, pluginKeys(), newSess(), io.Discard)
	if !errors.Is(err, errInterrupted) || err == nil || !strings.Contains(err.Error(), "gh workflow run release.yml -R InfoDiveLabs/trinetra-plugins -f tag=alpha-v0.1.0") {
		t.Fatalf("err = %v", err)
	}
}

func TestFlushKeepsFailedEntries(t *testing.T) {
	fail := true
	calls := recordRun(t, func(string) bool { return fail })
	q := &sweepQueue{}
	q.add("r", "a-v1.0.0", true)
	if err := q.flush(io.Discard); err == nil {
		t.Fatal("expected error")
	}
	fail = false
	if err := q.flush(io.Discard); err != nil || len(*calls) != 2 {
		t.Fatalf("err=%v calls=%v", err, *calls)
	}
}

func TestPassphraseInterruptRestoresEchoBeforeReturning(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	origTTY, origStty := openTTY, sttyEcho
	t.Cleanup(func() { openTTY, sttyEcho = origTTY, origStty })
	openTTY = func() (*os.File, error) { return r, nil }
	var mu sync.Mutex
	var echo []bool
	sttyEcho = func(_ *os.File, on bool) error {
		mu.Lock()
		defer mu.Unlock()
		echo = append(echo, on)
		return nil
	}
	sigs := make(chan os.Signal, 1)
	_, stop := watchInterrupt(io.Discard, sigs)
	defer stop()
	done := make(chan error, 1)
	go func() { _, err := readPassphrase("pw: "); done <- err }()
	time.Sleep(50 * time.Millisecond)
	sigs <- syscall.SIGINT
	select {
	case err := <-done:
		mu.Lock()
		defer mu.Unlock()
		if !errors.Is(err, errInterrupted) || len(echo) != 2 || echo[0] || !echo[1] {
			t.Fatalf("err=%v echo=%v", err, echo)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readPassphrase did not return")
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestInterruptAtConfirmPromptAbortsWithoutSigning(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "")
	calls := batchGH(t, []string{"alpha", "beta", "gamma"}, "")
	orig := openConfirmTTY
	t.Cleanup(func() { openConfirmTTY = orig })
	pr, pw := io.Pipe()
	defer pw.Close()
	n := 0
	openConfirmTTY = func() (io.ReadWriteCloser, error) {
		n++
		switch n {
		case 1, 2:
			return fakeTTY{r: strings.NewReader("a\n"), w: io.Discard}, nil
		case 3:
			return fakeTTY{r: strings.NewReader("y\n"), w: io.Discard}, nil
		}
		go func() {
			time.Sleep(50 * time.Millisecond)
			syscall.Kill(os.Getpid(), syscall.SIGINT)
		}()
		return fakeTTY{r: pr, w: io.Discard}, nil
	}
	out := &lockedBuffer{}
	err := cosignInteractive(cosignOpts{keyFile: "k", repo: defaultPluginRepo}, pluginKeys(), newSess(), out)
	if !errors.Is(err, errInterrupted) {
		t.Fatalf("err = %v", err)
	}
	var uploads, dispatches []string
	for _, c := range *calls {
		switch {
		case strings.HasPrefix(c, "release upload"):
			uploads = append(uploads, c)
		case strings.HasPrefix(c, "workflow run"):
			dispatches = append(dispatches, c)
		}
	}
	if len(uploads) != 1 || !strings.HasPrefix(uploads[0], "release upload alpha-v0.1.0") {
		t.Fatalf("uploads %v", uploads)
	}
	if len(dispatches) != 1 || !strings.HasSuffix(dispatches[0], "-f tag=alpha-v0.1.0") {
		t.Fatalf("dispatches %v", dispatches)
	}
}

func buildInfoOutput(t *testing.T, doc string) string {
	t.Helper()
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	view := `{"isDraft":true,"assets":[{"name":"uptime-0.1.0-build.tgz"},{"name":"build-info.json"}]}`
	f := &fakeGH{view: view, tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: doc}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, buildInfoLabel) {
			return l
		}
	}
	t.Fatalf("no build-info line in %q", out.String())
	return ""
}

func TestBuildInfoLineSchema1Unchanged(t *testing.T) {
	cases := []struct{ doc, want string }{
		{`{"trinetra_ref":"v0.7.0","trinetra_commit":"abc123","go":"go1.27.5"}`,
			"built from (reported by CI, unsigned): trinetra v0.7.0 (abc123), go1.27.5"},
		{`{"schema":1,"origin":"trinetra","trinetra_ref":"v0.7.0","trinetra_commit":"abc123","go":"go1.27.5","sdk":"v9.9.9"}`,
			"built from (reported by CI, unsigned): trinetra v0.7.0 (abc123), go1.27.5"},
		{`{"trinetra_ref":"v0.7.0","trinetra_commit":"abc123"}`,
			"built from (reported by CI, unsigned): trinetra v0.7.0 (abc123)"},
		{`{"trinetra_commit":"abc123","go":"go1.27.5"}`,
			"built from (reported by CI, unsigned): not recorded (fields missing)"},
	}
	for _, c := range cases {
		if got := buildInfoOutput(t, c.doc); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.doc, got, c.want)
		}
	}
}

func TestBuildInfoLineSchema2(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "build-info-schema2.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := "built from (reported by CI, unsigned): sdk v0.1.0, go1.27.5, origin first-party; signing tool trinetra v0.7.0 (abc123)"
	if got := buildInfoOutput(t, string(fixture)); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}

	hostile := strings.Replace(string(fixture), `"sdk":"v0.1.0"`, `"sdk":"v0.1.0\u001b[31m; rm"`, 1)
	want = "built from (reported by CI, unsigned): sdk v0.1.0??31m??rm, go1.27.5, origin first-party; signing tool trinetra v0.7.0 (abc123)"
	if got := buildInfoOutput(t, hostile); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}

	long := strings.Replace(string(fixture), `"sdk":"v0.1.0"`, `"sdk":"v0.1.0\u001b[31m; rm`+strings.Repeat("x", 100)+`"`, 1)
	want = "built from (reported by CI, unsigned): sdk v0.1.0??31m??rm" + strings.Repeat("x", 49) + ", go1.27.5, origin first-party; signing tool trinetra v0.7.0 (abc123)"
	got := buildInfoOutput(t, long)
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if strings.ContainsRune(got, 0x1b) {
		t.Fatal("raw control byte printed")
	}

	origin := strings.Replace(string(fixture), `"origin":"first-party"`, `"origin":"first-party\r\u001b]0;x\u0007"`, 1)
	want = "built from (reported by CI, unsigned): sdk v0.1.0, go1.27.5, origin first-party???0?x?; signing tool trinetra v0.7.0 (abc123)"
	if got := buildInfoOutput(t, origin); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestBuildInfoLineSchema2AbsentFields(t *testing.T) {
	got := buildInfoOutput(t, `{"schema":2,"id":"uptime","version":"0.1.0","sdk":"","origin":null}`)
	want := "built from (reported by CI, unsigned): sdk absent, go absent, origin absent; signing tool trinetra absent (commit absent)"
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestBuildInfoLineUnknownSchema(t *testing.T) {
	got := buildInfoOutput(t, `{"schema":3,"sdk":"v0.1.0","go":"go1.27.5","origin":"first-party","trinetra_ref":"v0.7.0","trinetra_commit":"abc123"}`)
	if got != "built from (reported by CI, unsigned): unavailable (unsupported schema 3)" {
		t.Fatalf("got %q", got)
	}
}

func TestTrinetraReleaseDoesNotDispatchRegistry(t *testing.T) {
	calls := recordRun(t, nil)
	origFn := cosignReleaseFn
	t.Cleanup(func() { cosignReleaseFn = origFn })
	cosignReleaseFn = func(cosignOpts, string, update.KeySet, *keySession) error { return nil }
	tg, _ := classifyTarget("v0.7.0")
	o := cosignOpts{target: "v0.7.0", repo: defaultReleaseRepo, keyFile: "k"}
	if err := cosignSingle(o, tg, pluginKeys(), newSess(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Fatalf("release co-sign ran: %v", *calls)
	}
	q := &sweepQueue{}
	o.sweeps = q
	if err := cosignOne(o, tg, pluginKeys(), newSess(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(q.order) != 0 {
		t.Fatalf("release co-sign queued: %v", q.order)
	}

	pcalls, err := runBatch(t, []string{"alpha", "beta"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var dispatches []string
	for _, c := range *pcalls {
		if strings.HasPrefix(c, "workflow run") {
			dispatches = append(dispatches, c)
		}
	}
	if len(dispatches) != 1 || dispatches[0] != "workflow run release.yml -R InfoDiveLabs/trinetra-plugins -f tag=beta-v0.1.0" {
		t.Fatalf("plugin dispatches: %v", dispatches)
	}
}
