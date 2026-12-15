package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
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
	q.add("r", "a-v1.0.0")
	q.add("r", "b-v1.0.0")
	q.add("r", "c-v1.0.0")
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
	nilQ.add("r", "t")
	if err := nilQ.flush(&out); err != nil || len(*calls) != 0 {
		t.Fatalf("nil queue: %v %v", err, *calls)
	}
}

func TestSweepQueueRequiredFailureIsError(t *testing.T) {
	recordRun(t, func(string) bool { return true })
	q := &sweepQueue{}
	q.add("r", "a-v1.0.0")
	err := q.flush(io.Discard)
	if err == nil || !strings.Contains(err.Error(), "gh workflow run release.yml -R r -f tag=a-v1.0.0") {
		t.Fatalf("err = %v", err)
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
		id := args[2][:strings.Index(args[2], "-v")]
		return []byte(strings.Replace(trailerView(idBuildInfo(id)), "uptime-", id+"-", 1)), nil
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
				if a == "--dir" && strings.Contains(s, "--pattern build-info.json") {
					return os.WriteFile(filepath.Join(args[i+1], "build-info.json"), []byte(idBuildInfo(id)), 0o644)
				}
				if a == "--dir" {
					return os.WriteFile(filepath.Join(args[i+1], id+"-0.1.0-build.tgz"), buildTgz(t, m, pluginKey(1)), 0o644)
				}
			}
		}
		return nil
	}
	return &calls
}

func idBuildInfo(id string) string {
	return strings.Replace(okBuildInfo, `"id":"uptime"`, `"id":"`+id+`"`, 1)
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
	doc := `{"trinetra_ref":"v0.7.0\u001b[31m","trinetra_commit":"abc123","go":"go1.27.5","extra":{"x":1}}`
	f := &fakeGH{view: trailerView(doc), tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: doc}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err == nil {
		t.Fatal("schema 1 build-info co-signed without a typed confirmation")
	}
	if !strings.Contains(out.String(), "built from (reported by CI, unsigned): trinetra v0.7.0??31m (abc123), go1.27.5") {
		t.Fatalf("out = %q", out.String())
	}
	if strings.ContainsRune(out.String(), 0x1b) {
		t.Fatal("raw control byte printed")
	}
}

func TestBuildInfoLabelFirstAndBounded(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	pad := strings.Repeat(" ", 500) + "\\nco-signed OK"
	doc := `{"trinetra_ref":"` + pad + `","trinetra_commit":"abc","go":"` + strings.Repeat("g", 1000) + `"}`
	f := &fakeGH{view: trailerView(doc), tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: doc}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err == nil {
		t.Fatal("schema 1 build-info co-signed without a typed confirmation")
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
	if len(line) > len(buildInfoLabel)+len("trinetra  (), ")+3*64+2*len("...")+len(legacySuffix) || strings.Contains(line, "  ") {
		t.Fatalf("not bounded/clean (%d): %q", len(line), line)
	}
}

func TestBuildInfoMissingFields(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	doc := `{"go":"go1.27.5"}`
	f := &fakeGH{view: trailerView(doc), tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: doc}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err == nil {
		t.Fatal("schema 1 build-info co-signed without a typed confirmation")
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
	q.add("r", "a-v1.0.0")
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

func viewWithBody(body string) string {
	b, _ := json.Marshal(body)
	return `{"isDraft":true,"body":` + string(b) + `,"assets":[{"name":"uptime-0.1.0-build.tgz"},{"name":"build-info.json"}]}`
}

func trailerView(doc string) string {
	sum := sha256.Sum256([]byte(doc))
	return viewWithBody("x\n\ntrinetra-build: " + hex.EncodeToString(sum[:]) + "\n")
}

func cosignWithBuildInfo(t *testing.T, view, doc string) (string, *fakeGH, error) {
	t.Helper()
	f := &fakeGH{view: view, tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: doc}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out)
	return out.String(), f, err
}

func buildInfoOutput(t *testing.T, doc string) string {
	t.Helper()
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	out, _, err := cosignWithBuildInfo(t, trailerView(doc), doc)
	if err != nil && !strings.Contains(out, "\nwarning: ") {
		t.Fatal(err)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, buildInfoLabel) {
			return l
		}
	}
	t.Fatalf("no build-info line in %q", out)
	return ""
}

func schema2Fixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "build-info-schema2.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const legacySuffix = " (schema 1: no sdk or origin recorded)"

func TestBuildInfoLineSchema1Unchanged(t *testing.T) {
	cases := []struct{ doc, want string }{
		{`{"trinetra_ref":"v0.7.0","trinetra_commit":"abc123","go":"go1.27.5"}`,
			"built from (reported by CI, unsigned): trinetra v0.7.0 (abc123), go1.27.5" + legacySuffix},
		{`{"schema":1,"origin":"trinetra","trinetra_ref":"v0.7.0","trinetra_commit":"abc123","go":"go1.27.5","sdk":"v9.9.9"}`,
			"built from (reported by CI, unsigned): trinetra v0.7.0 (abc123), go1.27.5" + legacySuffix},
		{`{"trinetra_ref":"v0.7.0","trinetra_commit":"abc123"}`,
			"built from (reported by CI, unsigned): trinetra v0.7.0 (abc123)" + legacySuffix},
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
	fixture := schema2Fixture(t)
	want := "built from (reported by CI, unsigned): sdk v0.1.0, go1.27.5, origin first-party; signing tool trinetra v0.7.0 (18fdb8fe1c56f276e82bcc1da9d19b31798bd244)"
	if got := buildInfoOutput(t, fixture); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}

	hostile := strings.Replace(fixture, `"sdk":"v0.1.0"`, `"sdk":"v0.1.0\u001b[31m; rm"`, 1)
	want = "built from (reported by CI, unsigned): sdk v0.1.0??31m??rm, go1.27.5, origin first-party; signing tool trinetra v0.7.0 (18fdb8fe1c56f276e82bcc1da9d19b31798bd244)"
	if got := buildInfoOutput(t, hostile); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}

	long := strings.Replace(fixture, `"sdk":"v0.1.0"`, `"sdk":"v0.1.0\u001b[31m; rm`+strings.Repeat("x", 100)+`"`, 1)
	want = "built from (reported by CI, unsigned): sdk v0.1.0??31m??rm" + strings.Repeat("x", 49) + "..., go1.27.5, origin first-party; signing tool trinetra v0.7.0 (18fdb8fe1c56f276e82bcc1da9d19b31798bd244)"
	got := buildInfoOutput(t, long)
	if got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if strings.ContainsRune(got, 0x1b) {
		t.Fatal("raw control byte printed")
	}

	exact := strings.Replace(fixture, `"sdk":"v0.1.0"`, `"sdk":"`+strings.Repeat("y", 64)+`"`, 1)
	if got := buildInfoOutput(t, exact); !strings.Contains(got, "sdk "+strings.Repeat("y", 64)+", ") {
		t.Fatalf("64-byte value marked truncated: %q", got)
	}
}

func TestBuildInfoLineSchema2OriginAllowlist(t *testing.T) {
	fixture := schema2Fixture(t)
	for origin, shown := range map[string]string{
		`"community"`:                     "origin community;",
		`"trinetra"`:                      "origin unrecognised;",
		`"First-Party"`:                   "origin unrecognised;",
		`"first-party\r\u001b]0;x\u0007"`: "origin unrecognised;",
		`"first-party first-party"`:       "origin unrecognised;",
	} {
		doc := strings.Replace(fixture, `"origin":"first-party"`, `"origin":`+origin, 1)
		if got := buildInfoOutput(t, doc); !strings.Contains(got, ", "+shown+" signing tool") {
			t.Errorf("%s: got %q", origin, got)
		}
	}
}

func TestBuildInfoLineAmbiguousKeys(t *testing.T) {
	fixture := schema2Fixture(t)
	docs := []string{
		`{"schema":2,"SDK":"v9.9.9","sdk":"v0.1.0","go":"go1.27.5","origin":"first-party","trinetra_ref":"v0.7.0","trinetra_commit":"abc123"}`,
		`{"SCHEMA":1,"schema":2,"sdk":"v0.1.0","go":"go1.27.5","Origin":"community","origin":"first-party","trinetra_ref":"v0.7.0","trinetra_commit":"abc123"}`,
		`{"Schema":2,"Sdk":"v0.1.0","Go":"go1.27.5","Origin":"first-party","Trinetra_Ref":"v0.7.0","Trinetra_Commit":"abc123"}`,
		strings.Replace(fixture, `"sdk":"v0.1.0"`, `"sdk":"v0.1.0","sdk":"v9.9.9"`, 1),
		`{"trinetra_ref":"v0.7.0","trinetra_commit":"abc123","trinetra_commit":"def456"}`,
		`{"trinetra_ref":"v0.7.0","trinetra_commit":"abc123","GO":"go1.27.5"}`,
		`{"schema":2,"sdk":"v0.1.0","go":"go1.27.5","origin":"first-party","trinetra_ref":"v0.7.0","trinetra_commit":"abc123","ſdk":"v9"}`,
	}
	for _, d := range docs {
		if got := buildInfoOutput(t, d); got != "built from (reported by CI, unsigned): unavailable (ambiguous keys)" {
			t.Errorf("%s: got %q", d, got)
		}
	}
	for _, d := range []string{fixture + "{}", `[]`, `null`} {
		if got := buildInfoOutput(t, d); got != "built from (reported by CI, unsigned): unavailable (not valid JSON)" {
			t.Errorf("%s: got %q", d, got)
		}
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

const fixtureSHA = "77a8eee426c471ef897b60c6d682be76d746d856feddcb6da625f345ee1c75e9"

func lineAfterBuildInfo(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, buildInfoLabel) && i+1 < len(lines) {
			return lines[i+1]
		}
	}
	t.Fatalf("no build-info line in %q", out)
	return ""
}

func TestBuildInfoTrailerMatch(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	body := "Plugin uptime 0.1.0, CI-signed.\n\ntrinetra-build: " + fixtureSHA + "\ntrinetra-source-v2: " + strings.Repeat("a", 64) + "\n"
	out, f, err := cosignWithBuildInfo(t, viewWithBody(body), schema2Fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := lineAfterBuildInfo(t, out); got != "build-info matches trailer" {
		t.Fatalf("got %q in %q", got, out)
	}
	if strings.Contains(out, "warning") || !f.ran("release upload") {
		t.Fatalf("out = %q", out)
	}
	if !f.ran("--json isDraft,assets,body") {
		t.Fatalf("release body not requested: %v", f.calls)
	}
}

func assertRefusedMismatch(t *testing.T, out string, f *fakeGH, err error) {
	t.Helper()
	if !strings.Contains(out, "\nwarning: ") {
		t.Fatalf("no warning line: %q", out)
	}
	if err == nil || f.ran("release upload") {
		t.Fatalf("automation co-signed a mismatched draft: err=%v out=%q", err, out)
	}
}

func TestBuildInfoTrailerUnrecognisedFailsClosed(t *testing.T) {
	cases := map[string]string{
		"empty body":   "",
		"no trailer":   "Plugin uptime 0.1.0, CI-signed.\n",
		"indented":     "x\n\n  trinetra-build: " + fixtureSHA + "\n",
		"quoted":       "x\n\n\"trinetra-build: " + fixtureSHA + "\"\n",
		"capitalised":  "x\n\nTrinetra-Build: " + fixtureSHA + "\n",
		"tab":          "x\n\ntrinetra-build:\t" + fixtureSHA + "\n",
		"two trailers": "x\n\ntrinetra-build: " + fixtureSHA + "\ntrinetra-build: " + fixtureSHA + "\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
			out, f, err := cosignWithBuildInfo(t, viewWithBody(body), schema2Fixture(t))
			want := "no trailer"
			if name == "two trailers" {
				want = "build-info DOES NOT MATCH trailer"
			}
			if got := lineAfterBuildInfo(t, out); got != want {
				t.Fatalf("got %q in %q", got, out)
			}
			assertRefusedMismatch(t, out, f, err)
		})
	}
}

func TestBuildInfoTrailerMismatch(t *testing.T) {
	bodies := []string{
		"x\n\ntrinetra-build: " + strings.Repeat("0", 64) + "\n",
		"x\n\ntrinetra-build: " + strings.ToUpper(fixtureSHA) + "\n",
		"x\n\ntrinetra-build: " + fixtureSHA + "\ntrinetra-build: " + strings.Repeat("0", 64) + "\n",
		"x\n\ntrinetra-build: not-a-hash\n",
	}
	for _, body := range bodies {
		t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
		out, f, err := cosignWithBuildInfo(t, viewWithBody(body), schema2Fixture(t))
		if got := lineAfterBuildInfo(t, out); got != "build-info DOES NOT MATCH trailer" {
			t.Fatalf("%q: got %q in %q", body, got, out)
		}
		assertRefusedMismatch(t, out, f, err)
	}
}

func TestBuildInfoMissingFileWithTrailerFailsClosed(t *testing.T) {
	body := "x\n\ntrinetra-build: " + fixtureSHA + "\n"
	noAsset := `{"isDraft":true,"body":` + strconv.Quote(body) + `,"assets":[{"name":"uptime-0.1.0-build.tgz"}]}`
	cases := []struct {
		name, view, doc, failRun, line string
	}{
		{"absent", noAsset, "", "", "not recorded"},
		{"download failed", viewWithBody(body), schema2Fixture(t), "--pattern build-info.json", "unavailable (download failed)"},
		{"too large", viewWithBody(body), strings.Repeat(" ", maxBuildFileBytes+1), "", "unavailable (unreadable or too large)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
			f := &fakeGH{view: c.view, tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: c.doc, failRun: c.failRun}
			f.install(t)
			var out bytes.Buffer
			tg, _ := classifyTarget("uptime-v0.1.0")
			err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out)
			if !strings.Contains(out.String(), buildInfoLabel+c.line+"\n") {
				t.Fatalf("out = %q", out.String())
			}
			if got := lineAfterBuildInfo(t, out.String()); got != "build-info DOES NOT MATCH trailer" {
				t.Fatalf("got %q in %q", got, out.String())
			}
			assertRefusedMismatch(t, out.String(), f, err)
		})
	}
}

func TestBuildInfoMismatchRequiresTypedIDVersion(t *testing.T) {
	body := "x\n\ntrinetra-build: " + strings.Repeat("0", 64) + "\n"
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "")
	orig := openConfirmTTY
	t.Cleanup(func() { openConfirmTTY = orig })
	for _, in := range []string{"\n", "y\n", "yes\n", "Y\n", "uptime\n", "0.1.0\n"} {
		var tty bytes.Buffer
		openConfirmTTY = func() (io.ReadWriteCloser, error) {
			return fakeTTY{r: strings.NewReader(in), w: &tty}, nil
		}
		_, f, err := cosignWithBuildInfo(t, viewWithBody(body), schema2Fixture(t))
		if !errors.Is(err, errDeclined) || f.ran("release upload") {
			t.Fatalf("%q: err=%v", in, err)
		}
		if !strings.Contains(tty.String(), "uptime@0.1.0") || !strings.Contains(tty.String(), "[N]") {
			t.Fatalf("prompt = %q", tty.String())
		}
	}
	openConfirmTTY = func() (io.ReadWriteCloser, error) {
		return fakeTTY{r: strings.NewReader("uptime@0.1.0\n"), w: io.Discard}, nil
	}
	_, f, err := cosignWithBuildInfo(t, viewWithBody(body), schema2Fixture(t))
	if err != nil || !f.ran("release upload") {
		t.Fatalf("typed id@version refused: %v", err)
	}
}

func TestBuildInfoMatchStillAcceptsY(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "")
	orig := openConfirmTTY
	t.Cleanup(func() { openConfirmTTY = orig })
	openConfirmTTY = func() (io.ReadWriteCloser, error) {
		return fakeTTY{r: strings.NewReader("y\n"), w: io.Discard}, nil
	}
	body := "x\n\ntrinetra-build: " + fixtureSHA + "\n"
	if _, f, err := cosignWithBuildInfo(t, viewWithBody(body), schema2Fixture(t)); err != nil || !f.ran("release upload") {
		t.Fatalf("err=%v", err)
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

func TestBuildInfoSDKWriterGolden(t *testing.T) {
	// testdata/build-info-sdk-writer.json is uptime.json from, in a trinetra-plugins checkout:
	// go build -o tp ./sdk/cmd/trinetra-plugin && tp build-info --out bi --tool-ref v0.7.0 --tool-commit 18fdb8fe1c56f276e82bcc1da9d19b31798bd244
	b, err := os.ReadFile(filepath.Join("testdata", "build-info-sdk-writer.json"))
	if err != nil {
		t.Fatal(err)
	}
	bi, err := decodeBuildInfo(b)
	if err != nil {
		t.Fatal(err)
	}
	want := buildInfo{Schema: 2, SDK: "v0.1.0", Origin: "first-party", Ref: "v0.7.0", Commit: "18fdb8fe1c56f276e82bcc1da9d19b31798bd244", Go: "go1.27.5", ID: "uptime", Version: "0.4.1"}
	if bi != want {
		t.Fatalf("got %+v\nwant %+v", bi, want)
	}
	got := buildInfoOutput(t, strings.Replace(string(b), `"version":"0.4.1"`, `"version":"0.1.0"`, 1))
	if got != buildInfoLabel+"sdk v0.1.0, go1.27.5, origin first-party; signing tool trinetra v0.7.0 (18fdb8fe1c56f276e82bcc1da9d19b31798bd244)" {
		t.Fatalf("got %q", got)
	}
}

func TestBuildInfoUnreadableWithoutTrailerFailsClosed(t *testing.T) {
	body := "Plugin uptime 0.1.0, CI-signed.\n"
	noAsset := `{"isDraft":true,"body":` + strconv.Quote(body) + `,"assets":[{"name":"uptime-0.1.0-build.tgz"}]}`
	cases := []struct {
		name, view, doc, failRun, line string
	}{
		{"absent", noAsset, "", "", "not recorded"},
		{"no body", bareDraftView, "", "", "not recorded"},
		{"download failed", viewWithBody(body), schema2Fixture(t), "--pattern build-info.json", "unavailable (download failed)"},
		{"too large", viewWithBody(body), strings.Repeat(" ", maxBuildFileBytes+1), "", "unavailable (unreadable or too large)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
			f := &fakeGH{view: c.view, tgz: buildTgz(t, cosignManifest, pluginKey(1)), buildInfo: c.doc, failRun: c.failRun}
			f.install(t)
			var out bytes.Buffer
			tg, _ := classifyTarget("uptime-v0.1.0")
			err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out)
			if !strings.Contains(out.String(), buildInfoLabel+c.line+"\n") {
				t.Fatalf("out = %q", out.String())
			}
			if got := lineAfterBuildInfo(t, out.String()); got != "no build-info and no trailer" {
				t.Fatalf("got %q in %q", got, out.String())
			}
			assertRefusedMismatch(t, out.String(), f, err)
		})
	}
}

func TestBuildInfoUnavailableRequiresTyped(t *testing.T) {
	docs := map[string]string{
		"not json":           `[]`,
		"ambiguous":          `{"schema":2,"sdk":"v0.1.0","SDK":"v9"}`,
		"unsupported schema": `{"schema":3,"sdk":"v0.1.0"}`,
	}
	for name, doc := range docs {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
			out, f, err := cosignWithBuildInfo(t, trailerView(doc), doc)
			if !strings.Contains(out, buildInfoLabel+"unavailable (") {
				t.Fatalf("out = %q", out)
			}
			if strings.Contains(out, "matches trailer") {
				t.Fatalf("unreadable build-info reported as matching: %q", out)
			}
			assertRefusedMismatch(t, out, f, err)

			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "")
			orig := openConfirmTTY
			t.Cleanup(func() { openConfirmTTY = orig })
			openConfirmTTY = func() (io.ReadWriteCloser, error) {
				return fakeTTY{r: strings.NewReader("y\n"), w: io.Discard}, nil
			}
			if _, f, err := cosignWithBuildInfo(t, trailerView(doc), doc); !errors.Is(err, errDeclined) || f.ran("release upload") {
				t.Fatalf("plain y accepted: %v", err)
			}
			openConfirmTTY = func() (io.ReadWriteCloser, error) {
				return fakeTTY{r: strings.NewReader("uptime@0.1.0\n"), w: io.Discard}, nil
			}
			if _, f, err := cosignWithBuildInfo(t, trailerView(doc), doc); err != nil || !f.ran("release upload") {
				t.Fatalf("typed id@version refused: %v", err)
			}
		})
	}
}

func typedTTY(t *testing.T, in string) {
	t.Helper()
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "")
	orig := openConfirmTTY
	t.Cleanup(func() { openConfirmTTY = orig })
	openConfirmTTY = func() (io.ReadWriteCloser, error) {
		return fakeTTY{r: strings.NewReader(in), w: io.Discard}, nil
	}
}

func assertNeedsTyped(t *testing.T, view, doc string) {
	t.Helper()
	typedTTY(t, "y\n")
	if _, f, err := cosignWithBuildInfo(t, view, doc); !errors.Is(err, errDeclined) || f.ran("release upload") {
		t.Fatalf("plain y accepted: %v", err)
	}
	typedTTY(t, "uptime@0.1.0\n")
	if _, f, err := cosignWithBuildInfo(t, view, doc); err != nil || !f.ran("release upload") {
		t.Fatalf("typed id@version refused: %v", err)
	}
}

func TestBuildInfoSchemaBelow2RequiresTyped(t *testing.T) {
	for _, doc := range []string{
		`{}`,
		`{"trinetra_ref":"v0.7.0","trinetra_commit":"abc123","go":"go1.27.5"}`,
		`{"schema":1,"id":"uptime","version":"0.1.0","trinetra_ref":"v0.7.0","trinetra_commit":"abc123"}`,
	} {
		t.Run(doc, func(t *testing.T) {
			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
			out, f, err := cosignWithBuildInfo(t, trailerView(doc), doc)
			if strings.Contains(out, "matches trailer") {
				t.Fatalf("schema below 2 reported as matching: %q", out)
			}
			assertRefusedMismatch(t, out, f, err)
			assertNeedsTyped(t, trailerView(doc), doc)
		})
	}
}

func TestBuildInfoIDVersionMustMatchTarget(t *testing.T) {
	fixture := schema2Fixture(t)
	cases := map[string]struct{ doc, named string }{
		"other id":       {strings.Replace(fixture, `"id":"uptime"`, `"id":"other"`, 1), "other@0.1.0"},
		"other version":  {strings.Replace(fixture, `"version":"0.1.0"`, `"version":"0.2.0"`, 1), "uptime@0.2.0"},
		"id absent":      {strings.Replace(fixture, `"id":"uptime",`, ``, 1), "absent@0.1.0"},
		"version absent": {strings.Replace(fixture, `,"version":"0.1.0"`, ``, 1), "uptime@absent"},
		"hostile id":     {strings.Replace(fixture, `"id":"uptime"`, `"id":"up\u001b[2Jtime"`, 1), "up??2Jtime@0.1.0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if c.doc == fixture {
				t.Fatal("fixture not changed")
			}
			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
			out, f, err := cosignWithBuildInfo(t, trailerView(c.doc), c.doc)
			if !strings.Contains(out, "warning: build-info.json names "+c.named+", not uptime@0.1.0") {
				t.Fatalf("out = %q", out)
			}
			if strings.ContainsRune(out, 0x1b) {
				t.Fatal("raw control byte printed")
			}
			assertRefusedMismatch(t, out, f, err)
			assertNeedsTyped(t, trailerView(c.doc), c.doc)
		})
	}
}

func TestBuildInfoEmptyOrNotDownloaded(t *testing.T) {
	body := "x\n\ntrinetra-build: " + fixtureSHA + "\n"
	for _, c := range []struct {
		name        string
		empty, skip bool
		line        string
	}{
		{"empty", true, false, "unavailable (not valid JSON)"},
		{"not downloaded", false, true, "unavailable (not downloaded)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
			f := &fakeGH{view: viewWithBody(body), tgz: buildTgz(t, cosignManifest, pluginKey(1)), emptyBuildInfo: c.empty, skipBuildInfo: c.skip}
			f.install(t)
			var out bytes.Buffer
			tg, _ := classifyTarget("uptime-v0.1.0")
			err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out)
			if !strings.Contains(out.String(), buildInfoLabel+c.line+"\n") {
				t.Fatalf("out = %q", out.String())
			}
			assertRefusedMismatch(t, out.String(), f, err)
		})
	}
}

func TestBatchServesPerIDBuildInfo(t *testing.T) {
	calls, err := runBatch(t, []string{"alpha", "beta"}, "")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range *calls {
		if strings.HasPrefix(c, "release upload") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("uploads %d in %v", n, *calls)
	}
}
