package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// batchGH stubs gh for a batch of plugin drafts named <id>-v0.1.0.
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

func TestReleaseCosignStartsRegistry(t *testing.T) {
	calls := recordRun(t, nil)
	q := &sweepQueue{}
	queueRegistryAfterRelease(cosignOpts{repo: defaultReleaseRepo, sweeps: q})
	if err := q.flush(io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0] != "workflow run release.yml -R InfoDiveLabs/trinetra-plugins" {
		t.Fatalf("calls: %v", *calls)
	}
	*calls = nil
	q = &sweepQueue{}
	queueRegistryAfterRelease(cosignOpts{repo: "x/y", testkeys: true, sweeps: q})
	queueRegistryAfterRelease(cosignOpts{repo: "x/y", sweeps: q})
	if err := q.flush(io.Discard); err != nil || len(*calls) != 0 {
		t.Fatalf("err=%v calls=%v", err, *calls)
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
	if !strings.Contains(out.String(), "built from:  trinetra v0.7.0?[31m (abc123), go1.27.5  [reported by CI, unsigned]") {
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
	if !strings.Contains(out.String(), "built from:  not recorded") {
		t.Fatalf("out = %q", out.String())
	}
}
