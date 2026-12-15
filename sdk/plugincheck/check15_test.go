package plugincheck_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck/srclint"
)

func lint15(t *testing.T, hostAPI, perms, slots, src string, mode plugincheck.Mode) []plugincheck.Finding {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"plugin.json": `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"` + hostAPI +
			`","permissions":[` + perms + `],"binaries":[],"contributes":{"slots":[` + slots + `]}}`,
		"main.go": "package main\n\nimport (\n\t\"context\"\n\n\t\"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk\"\n)\n\nvar p = pluginsdk.New(pluginsdk.Options{})\n\nvar _ = context.Background\n\n" + src,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := plugincheck.Lint(dir, mode, plugincheck.Options{Source: srclint.Source})
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func findings(fs []plugincheck.Finding, rule string) []plugincheck.Finding {
	var out []plugincheck.Finding
	for _, f := range fs {
		if f.Rule == rule {
			out = append(out, f)
		}
	}
	return out
}

func TestCheckFlags15BelowFloor(t *testing.T) {
	srcs := map[string]string{
		"TypedTable": "var w = pluginsdk.TypedTable(\"t\", []pluginsdk.Column{pluginsdk.Col(\"a\")}, nil)\n",
		"HandleRows": "func init() { p.HandleRows(\"c\", nil) }\n",
		"RefCore":    "var r = pluginsdk.RefCore(\"alerts\")\n",
		"Code":       "var w = pluginsdk.Compact(pluginsdk.Code(\"t\", \"x\"))\n",
	}
	for name, src := range srcs {
		fs := findings(lint15(t, "^1.4", "", "", src, plugincheck.ModeAuthor), "sdk-api")
		found := false
		for _, f := range fs {
			found = found || (strings.Contains(f.Msg, "pluginsdk "+name+" needs host_api ^1.5") && !f.Warn)
		}
		if !found {
			t.Errorf("%s: %v", name, fs)
		}
		if fs := findings(lint15(t, "^1.5", "", "", src, plugincheck.ModeAuthor), "sdk-api"); len(fs) != 0 {
			t.Errorf("%s at ^1.5: %v", name, fs)
		}
	}
	local := "type S struct{}\n\nfunc (S) HandleRows() {}\n\nfunc init() { S{}.HandleRows() }\n"
	if fs := findings(lint15(t, "^1.4", "", "", local, plugincheck.ModeAuthor), "sdk-api"); len(fs) != 0 {
		t.Errorf("local method flagged: %v", fs)
	}
	if fs := findings(lint15(t, "^1.4", "", "", "var w = pluginsdk.Table(\"t\", nil, nil)\n", plugincheck.ModeAuthor), "sdk-api"); len(fs) != 0 {
		t.Errorf("1.0 API flagged: %v", fs)
	}
}

func TestCheckColumnSlotUsesReadPerm(t *testing.T) {
	col := `{"slot":"container.column","id":"cost","title":"Cost"}`
	sec := `{"slot":"alert.section","id":"why","title":"Why"}`
	fs := lint15(t, "^1.5", `"docker.read","alerts.read"`, col+","+sec, "", plugincheck.ModeAuthor)
	if u := findings(fs, "perm-unused"); len(u) != 0 {
		t.Errorf("read gate reported unused: %v", u)
	}
	fs = lint15(t, "^1.5", "", col+","+sec, "", plugincheck.ModeAuthor)
	u := findings(fs, "perm-undeclared")
	if len(u) != 2 || !strings.Contains(u[0].Msg+u[1].Msg, "docker.read") || !strings.Contains(u[0].Msg+u[1].Msg, "alerts.read") {
		t.Errorf("missing read gate not reported: %v", fs)
	}
}
