package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func TestClassifyTarget(t *testing.T) {
	cases := []struct {
		in                 string
		kind, id, ver, tag string
	}{
		{"v1.2.3", "release", "", "1.2.3", "v1.2.3"},
		{"v0.7.0-beta.1", "release", "", "0.7.0-beta.1", "v0.7.0-beta.1"},
		{"uptime-v0.1.0", "plugin", "uptime", "0.1.0", "uptime-v0.1.0"},
		{"uptime@0.1.0", "plugin", "uptime", "0.1.0", "uptime-v0.1.0"},
		{"my-plugin-v1.0.0-rc.1", "plugin", "my-plugin", "1.0.0-rc.1", "my-plugin-v1.0.0-rc.1"},
		{"my-v2-v1.0.0", "plugin", "my-v2", "1.0.0", "my-v2-v1.0.0"},
	}
	for _, c := range cases {
		got, err := classifyTarget(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if got.kind != c.kind || got.id != c.id || got.version != c.ver || got.tag != c.tag {
			t.Errorf("%s: got %+v", c.in, got)
		}
	}
	for _, bad := range []string{"", "uptime", "Uptime-v0.1.0", "uptime-v1.2", "uptime@v0.1.0", "x@1.0.0", "-v1.0.0", "a b@1.0.0", "1.2"} {
		if _, err := classifyTarget(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseCosignDispatchOptions(t *testing.T) {
	o, err := parseCosign([]string{"uptime-v0.1.0", "--key", "k", "--repo", "o/r", "--force-resign"})
	if err != nil || o.target != "uptime-v0.1.0" || o.keyFile != "k" || o.repo != "o/r" || !o.forceResign {
		t.Fatalf("%+v %v", o, err)
	}
	o, err = parseCosign([]string{"--pending"})
	if err != nil || !o.pending || o.target != "" {
		t.Fatalf("%+v %v", o, err)
	}
	if _, err := parseCosign([]string{"--pending", "v1.2.3"}); err == nil {
		t.Fatal("--pending with a target accepted")
	}
	if _, err := parseCosign([]string{"a", "b"}); err == nil {
		t.Fatal("two targets accepted")
	}
}

type ghCall []string

type fakeGH struct {
	calls     []ghCall
	view      string
	tgz       []byte
	failRun   string
	buildInfo string
	// emptyBuildInfo serves a 0-byte build-info.json; skipBuildInfo serves none.
	emptyBuildInfo, skipBuildInfo bool
}

func (f *fakeGH) install(t *testing.T) {
	origRun, origOut := ghRun, ghOutput
	t.Cleanup(func() { ghRun, ghOutput = origRun, origOut })
	ghOutput = func(args ...string) ([]byte, error) {
		f.calls = append(f.calls, args)
		return []byte(f.view), nil
	}
	ghRun = func(args ...string) error {
		f.calls = append(f.calls, args)
		if f.failRun != "" && strings.Contains(strings.Join(args, " "), f.failRun) {
			return errors.New("boom")
		}
		if len(args) > 1 && args[0] == "release" && args[1] == "download" {
			for i, a := range args {
				if a == "--dir" || a == "-D" {
					if strings.Contains(strings.Join(args, " "), "--pattern build-info.json") {
						if f.skipBuildInfo {
							return nil
						}
						doc := f.buildInfo
						if f.emptyBuildInfo {
							doc = ""
						} else if doc == "" {
							doc = okBuildInfo
						}
						return os.WriteFile(filepath.Join(args[i+1], "build-info.json"), []byte(doc), 0o644)
					}
					return os.WriteFile(filepath.Join(args[i+1], "uptime-0.1.0-build.tgz"), f.tgz, 0o644)
				}
			}
		}
		return nil
	}
}

func (f *fakeGH) ran(sub string) bool {
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c, " "), sub) {
			return true
		}
	}
	return false
}

func buildTgz(t *testing.T, manifest string, ciPriv ed25519.PrivateKey) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, b []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write(b)
	}
	add("./plugin.json", []byte(manifest))
	add("./"+plugin.ManifestCISigName, pluginSig(ciPriv, []byte(manifest)))
	add("./bin/big", []byte("ignored"))
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

const okBuildInfo = `{"go":"go1.27.5","id":"uptime","origin":"first-party","schema":2,"sdk":"v0.1.0","trinetra_commit":"18fdb8fe1c56f276e82bcc1da9d19b31798bd244","trinetra_ref":"v0.7.0","version":"0.1.0"}`

const bareDraftView = `{"isDraft":true,"assets":[{"name":"uptime-0.1.0-build.tgz"}]}`

var draftView = trailerView(okBuildInfo)

func pluginOpts() cosignOpts {
	return cosignOpts{target: "uptime-v0.1.0", repo: "InfoDiveLabs/trinetra-plugins", keyFile: "k", sweeps: &sweepQueue{}}
}

func newSess() *keySession {
	return newKeySession(func() (ed25519.PrivateKey, error) { return pluginKey(2), nil })
}

func TestCosignPluginHappyPath(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	f := &fakeGH{view: draftView, tgz: buildTgz(t, cosignManifest, pluginKey(1))}
	f.install(t)
	var out bytes.Buffer
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), &out); err != nil {
		t.Fatal(err)
	}
	if !f.ran("release upload uptime-v0.1.0") || !f.ran("--clobber") || f.ran("workflow run") {
		t.Fatalf("calls: %v", f.calls)
	}
	if !strings.Contains(out.String(), "co-signed uptime-v0.1.0") {
		t.Errorf("no confirmation: %s", out.String())
	}
}

func TestCosignPluginRefusals(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	good := buildTgz(t, cosignManifest, pluginKey(1))
	otherVer := strings.Replace(cosignManifest, `"version":"0.1.0"`, `"version":"0.2.0"`, 1)
	otherID := strings.Replace(cosignManifest, `"id":"uptime"`, `"id":"other"`, 1)
	cases := []struct {
		name, view, target, want string
		tgz                      []byte
	}{
		{"not draft", `{"isDraft":false,"assets":[{"name":"uptime-0.1.0-build.tgz"}]}`, "uptime-v0.1.0", "not a draft", good},
		{"already signed", `{"isDraft":true,"assets":[{"name":"uptime-0.1.0-build.tgz"},{"name":"plugin.json.maint.sig"}]}`, "uptime-v0.1.0", "already has a maintainer signature", good},
		{"version mismatch", draftView, "uptime-v0.1.0", "does not match", buildTgz(t, otherVer, pluginKey(1))},
		{"id mismatch", draftView, "uptime-v0.1.0", "does not match", buildTgz(t, otherID, pluginKey(1))},
		{"bad ci sig", draftView, "uptime-v0.1.0", "CI signature", buildTgz(t, cosignManifest, pluginKey(7))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeGH{view: c.view, tgz: c.tgz}
			f.install(t)
			tg, _ := classifyTarget(c.target)
			err := cosignPlugin(pluginOpts(), tg, pluginKeys(), newSess(), io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if f.ran("release upload") || f.ran("workflow run") {
				t.Fatalf("uploaded despite refusal: %v", f.calls)
			}
		})
	}
}

func TestCosignPluginForceResignAllowsSigned(t *testing.T) {
	t.Setenv("TRINETRA_MAINT_PASSPHRASE_FILE", "/unused")
	f := &fakeGH{view: strings.Replace(draftView, `{"name":"build-info.json"}`, `{"name":"build-info.json"},{"name":"plugin.json.maint.sig"}`, 1), tgz: buildTgz(t, cosignManifest, pluginKey(1))}
	f.install(t)
	o := pluginOpts()
	o.forceResign = true
	tg, _ := classifyTarget("uptime-v0.1.0")
	if err := cosignPlugin(o, tg, pluginKeys(), newSess(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if !f.ran("--clobber") {
		t.Fatal("no clobber upload")
	}
}

func TestCmdCosignPluginRejectsRebuild(t *testing.T) {
	f := &fakeGH{}
	f.install(t)
	err := cmdCosign([]string{"uptime-v0.1.0", "--key", "k", "--rebuild"})
	if err == nil || !strings.Contains(err.Error(), "release-only") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("gh called: %v", f.calls)
	}
}

func TestCmdCosignRejectsInvalidTarget(t *testing.T) {
	if err := cmdCosign([]string{"nonsense", "--key", "k"}); err == nil || !strings.Contains(err.Error(), "neither") {
		t.Fatalf("err = %v", err)
	}
}

const relJSON = `[
 {"tag_name":"v0.8.0","draft":true,"created_at":"2026-12-07T00:00:00Z","assets":[{"name":"manifest.json"},{"name":"manifest.ci.sig"}]},
 {"tag_name":"v0.7.0","draft":true,"created_at":"2026-12-07T00:00:00Z","assets":[{"name":"manifest.json"},{"name":"manifest.ci.sig"},{"name":"manifest.maint.sig"}]},
 {"tag_name":"v0.6.0","draft":false,"created_at":"2026-10-07T00:00:00Z","assets":[{"name":"manifest.ci.sig"}]},
 {"tag_name":"v0.9.0","draft":true,"created_at":"2026-12-07T00:00:00Z","assets":[{"name":"manifest.json"}]}]`

const plugJSON = `[
 {"tag_name":"uptime-v0.1.0","draft":true,"created_at":"2026-12-08T05:47:55Z","assets":[{"name":"uptime-0.1.0-build.tgz"}]},
 {"tag_name":"prometheus-v0.1.0","draft":true,"created_at":"2026-12-08T05:47:50Z","assets":[{"name":"prometheus-0.1.0-build.tgz"},{"name":"plugin.json.maint.sig"}]},
 {"tag_name":"uptime-v0.0.9","draft":false,"created_at":"2026-12-01T05:47:50Z","assets":[]},
 {"tag_name":"weird","draft":true,"created_at":"2026-12-08T05:47:50Z","assets":[]}]`

func TestListPending(t *testing.T) {
	orig := ghOutput
	t.Cleanup(func() { ghOutput = orig })
	ghOutput = func(args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "trinetra-plugins") {
			return []byte(plugJSON), nil
		}
		return []byte(relJSON), nil
	}
	items, err := listPending("InfoDiveLabs/trinetra", "InfoDiveLabs/trinetra-plugins")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].target != "v0.8.0" || items[0].kind != "release" || items[1].target != "uptime-v0.1.0" || items[1].repo != "InfoDiveLabs/trinetra-plugins" {
		t.Fatalf("%+v", items)
	}
	now := time.Date(2026, 12, 8, 7, 47, 55, 0, time.UTC)
	out := formatPending(items, now, "~/k")
	for _, want := range []string{"1)", "2)", "v0.8.0", "uptime-v0.1.0", "trinetra-release cosign uptime-v0.1.0 --key ~/k --repo InfoDiveLabs/trinetra-plugins", "2h"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "prometheus") {
		t.Errorf("signed draft listed:\n%s", out)
	}
}

func TestParseSelection(t *testing.T) {
	ok := map[string][]int{"1": {0}, "1,3": {0, 2}, " 2 , 1 ": {1, 0}, "a": {0, 1, 2}, "A": {0, 1, 2}, "1,1": {0}}
	for in, want := range ok {
		got, quit, err := parseSelection(in, 3)
		if err != nil || quit || len(got) != len(want) {
			t.Fatalf("%q: %v %v %v", in, got, quit, err)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%q: %v", in, got)
			}
		}
	}
	if _, quit, err := parseSelection("q", 3); !quit || err != nil {
		t.Fatal("q not quit")
	}
	if _, quit, _ := parseSelection("", 3); !quit {
		t.Fatal("empty not quit")
	}
	for _, bad := range []string{"0", "4", "x", "1,,2", "1-2"} {
		if _, _, err := parseSelection(bad, 3); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRunItemsContinuesAndSummarizes(t *testing.T) {
	items := []pendingItem{{target: "v1.0.0"}, {target: "a-v1.0.0"}, {target: "b-v1.0.0"}, {target: "c-v1.0.0"}}
	var ran []string
	var out bytes.Buffer
	s := runItems(items, nil, func(it pendingItem) error {
		ran = append(ran, it.target)
		switch it.target {
		case "a-v1.0.0":
			return errors.New("kaput")
		case "b-v1.0.0":
			return errDeclined
		}
		return nil
	}, &out)
	if len(ran) != 4 {
		t.Fatalf("ran %v", ran)
	}
	if len(s.signed) != 2 || len(s.skipped) != 1 || len(s.failed) != 1 {
		t.Fatalf("%+v", s)
	}
	for _, want := range []string{"signed: v1.0.0, c-v1.0.0", "skipped: b-v1.0.0", "failed: a-v1.0.0"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %s", want, out.String())
		}
	}
}

func TestKeySessionAsksOnceAndZeroes(t *testing.T) {
	n := 0
	var held ed25519.PrivateKey
	s := newKeySession(func() (ed25519.PrivateKey, error) { n++; held = pluginKey(2); return held, nil })
	a, _ := s.load()
	b, _ := s.load()
	if n != 1 || !bytes.Equal(a, b) {
		t.Fatalf("loader ran %d times", n)
	}
	s.close()
	if !bytes.Equal(held, make([]byte, len(held))) {
		t.Fatal("key not zeroed")
	}
}

func TestInteractiveRefusesWithoutTTY(t *testing.T) {
	orig := openConfirmTTY
	t.Cleanup(func() { openConfirmTTY = orig })
	openConfirmTTY = func() (io.ReadWriteCloser, error) { return nil, errors.New("no tty") }
	err := cmdCosign([]string{"--key", "k"})
	if err == nil || !strings.Contains(err.Error(), "terminal") || !strings.Contains(err.Error(), "--pending") {
		t.Fatalf("err = %v", err)
	}
}
