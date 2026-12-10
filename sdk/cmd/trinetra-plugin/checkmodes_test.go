package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

func listRegistry(t *testing.T) (*harness, string) {
	t.Helper()
	h := install(t, "")
	root := registryWith(t, "v0.1.0\n", "alpha", "beta", "gamma")
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	chdir(t, root)
	return h, root
}

func TestListPrintsChangedIDs(t *testing.T) {
	h, root := listRegistry(t)
	put(t, root, "plugins/beta/main.go", mainGo+"\n// changed\n")
	put(t, root, "plugins/alpha/main.go", mainGo+"\n// changed\n")
	code, out, errOut := do("check", "--changed", "--list", "--base", "HEAD")
	if code != 0 || out != "alpha\nbeta\n" || len(h.checked) != 0 {
		t.Fatalf("%d %q %q %v", code, out, errOut, h.checked)
	}
}

func TestListEverythingOnSharedInput(t *testing.T) {
	h, root := listRegistry(t)
	put(t, root, ".go-version", goVer(t)+"\n\n")
	code, out, errOut := do("check", "--changed", "--list", "--base", "HEAD")
	if code != 0 || out != "alpha\nbeta\ngamma\n" || len(h.checked) != 0 {
		t.Fatalf("%d %q %q %v", code, out, errOut, h.checked)
	}
}

func TestListEmpty(t *testing.T) {
	h, _ := listRegistry(t)
	code, out, errOut := do("check", "--changed", "--list", "--base", "HEAD")
	if code != 0 || out != "" || !strings.Contains(errOut, "no plugin changed since the base") || len(h.checked) != 0 {
		t.Fatalf("%d %q %q %v", code, out, errOut, h.checked)
	}
}

func TestListSkipsDeletedPlugin(t *testing.T) {
	h, root := listRegistry(t)
	if err := os.RemoveAll(filepath.Join(root, "plugins", "beta")); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := do("check", "--changed", "--list", "--base", "HEAD")
	if code != 0 || out != "" || len(h.checked) != 0 {
		t.Fatalf("%d %q %q %v", code, out, errOut, h.checked)
	}
}

func TestListFailsClosed(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(t *testing.T, root string)
	}{
		{"stray file", "plugins/stray.txt", func(t *testing.T, root string) {
			put(t, root, "plugins/stray.txt", "x")
		}},
		{"bad id", "Bad_ID", func(t *testing.T, root string) {
			writePlugin(t, filepath.Join(root, "plugins", "Bad_ID"), "Bad_ID")
		}},
		{"nested config", "plugins/beta/.sdk-tool-version", func(t *testing.T, root string) {
			put(t, root, "plugins/beta/.sdk-tool-version", "v0.1.0\n")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, root := listRegistry(t)
			tc.setup(t, root)
			code, out, errOut := do("check", "--changed", "--list", "--base", "HEAD")
			if code != 1 || out != "" || !strings.Contains(errOut, tc.want) || len(h.checked) != 0 {
				t.Fatalf("%d %q %q %v", code, out, errOut, h.checked)
			}
		})
	}
}

func TestListFlagRules(t *testing.T) {
	h, _ := listRegistry(t)
	const needs, excludes = "--list needs --changed", "--list excludes --out, --sdk-dir and --build-only"
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--list"}, needs},
		{[]string{"--list", "--base", "HEAD"}, needs},
		{[]string{"--list", "--all"}, needs},
		{[]string{"--list", "--all", "--base", "HEAD"}, needs},
		{[]string{"--changed", "--list", "--base", "HEAD", "--out", "x"}, excludes},
		{[]string{"--changed", "--list", "--base", "HEAD", "--build-only"}, excludes},
		{[]string{"--changed", "--list", "--base", "HEAD", "--sdk-dir", "x"}, excludes},
	} {
		code, out, errOut := do(append([]string{"check"}, tc.args...)...)
		if code != 2 || out != "" || !strings.Contains(errOut, tc.want) || len(h.checked) != 0 {
			t.Fatalf("%v: %d %q %q", tc.args, code, out, errOut)
		}
	}
}

func TestListEntryNamesAreCleaned(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root string)
	}{
		{"plugins entry", func(t *testing.T, root string) {
			put(t, root, "plugins/x\n::warning::inj", "x")
		}},
		{"nested config", func(t *testing.T, root string) {
			put(t, root, "plugins/beta/x\n::warning::inj/.go-version", "1\n")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, root := listRegistry(t)
			tc.setup(t, root)
			code, out, errOut := do("check", "--changed", "--list", "--base", "HEAD")
			if code != 1 || out != "" || !strings.Contains(errOut, "x?::warning::inj") || len(h.checked) != 0 {
				t.Fatalf("%d %q %q", code, out, errOut)
			}
			for _, l := range strings.Split(errOut, "\n") {
				if strings.HasPrefix(strings.TrimLeft(l, " \t"), "::") {
					t.Fatalf("workflow command on stderr: %q", errOut)
				}
			}
		})
	}
}

func TestListPinFindingGoesToStderr(t *testing.T) {
	h := install(t, "v0.9.0")
	root := registryWith(t, "v0.2.0\n", "alpha")
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-q", "-m", "base")
	put(t, root, ".sdk-tool-version", "v0.1.0\n")
	chdir(t, root)
	code, out, errOut := do("check", "--changed", "--list", "--base", "HEAD")
	if code != 1 || out != "" || !strings.Contains(errOut, "registry: pin: .sdk-tool-version may not go down") || len(h.checked) != 0 {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
}

func TestBuildOnlySetsOption(t *testing.T) {
	h, _ := listRegistry(t)
	var got []bool
	h.checkFn = func(dir string, o plugincheck.Options) (plugincheck.Result, error) {
		got = append(got, o.BuildOnly)
		return plugincheck.Result{ID: filepath.Base(dir)}, nil
	}
	const note = "note: build only; tests, vet and the embedded-manifest run did not run"
	code, out, errOut := do("check", "--build-only", "alpha")
	if code != 0 || len(got) != 1 || !got[0] || strings.Count(errOut, note) != 1 {
		t.Fatalf("%d %q %q %v", code, out, errOut, got)
	}
	got = nil
	code, out, errOut = do("check", "--build-only", "--changed", "--base", "HEAD")
	if code != 0 || len(got) != 0 || strings.Contains(errOut, note) {
		t.Fatalf("nothing checked: %d %q %q %v", code, out, errOut, got)
	}
	code, out, errOut = do("check", "alpha")
	if code != 0 || len(got) != 1 || got[0] || strings.Contains(errOut, note) {
		t.Fatalf("%d %q %q %v", code, out, errOut, got)
	}
}
