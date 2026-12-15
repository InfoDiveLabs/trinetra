package plugincheck_test

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

func noRun(t *testing.T) {
	t.Cleanup(plugincheck.SetRun(func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
		return nil, nil, nil
	}))
}

func contractJSON(key string, minor int, pad int) string {
	var series []string
	for i := 0; i < pad; i++ {
		series = append(series, fmt.Sprintf(`{"pattern":"s%d.<name>.x","description":%q}`, i, strings.Repeat("d", 190)))
	}
	if pad == 0 {
		series = []string{`{"pattern":"s.<name>.x"}`}
	}
	return fmt.Sprintf(`{"capability":%q,"minor":%d,"title":"C","series":[%s]}`, key, minor, strings.Join(series, ","))
}

func TestCatalogLimitsFailCheck(t *testing.T) {
	type tree func(t *testing.T, root string)
	for name, build := range map[string]tree{
		"entries": func(t *testing.T, root string) {
			var keys []string
			for i := 0; i <= capability.MaxCapEntries; i++ {
				k := fmt.Sprintf("c%d@1", i)
				keys = append(keys, fmt.Sprintf("%q", k))
				put(t, root, "capabilities/"+k+"/0.json", contractJSON(k, 0, 0))
				put(t, root, "capabilities/"+k+"/meta.json", `{"default_provider":"prov"}`)
			}
			put(t, root, "plugins/prov/plugin.json", `{"id":"prov","provides":[`+strings.Join(keys, ",")+`]}`)
		},
		"providers": func(t *testing.T, root string) {
			put(t, root, "capabilities/checks@1/0.json", contractJSON("checks@1", 0, 0))
			put(t, root, "capabilities/checks@1/meta.json", `{"default_provider":"prov0"}`)
			for i := 0; i <= capability.MaxCapProviders; i++ {
				put(t, root, fmt.Sprintf("plugins/prov%d/plugin.json", i), fmt.Sprintf(`{"id":"prov%d","provides":["checks@1"]}`, i))
			}
		},
		"minors": func(t *testing.T, root string) {
			put(t, root, "capabilities/checks@1/meta.json", `{"default_provider":"prov"}`)
			put(t, root, "plugins/prov/plugin.json", `{"id":"prov","provides":["checks@1"]}`)
			for i := 0; i <= capability.MaxCapMinors; i++ {
				put(t, root, fmt.Sprintf("capabilities/checks@1/%d.json", i), contractJSON("checks@1", i, 0))
			}
		},
		"bytes": func(t *testing.T, root string) {
			var keys []string
			for e := 0; e < 6; e++ {
				k := fmt.Sprintf("big%c@1", 'a'+e)
				keys = append(keys, fmt.Sprintf("%q", k))
				put(t, root, "capabilities/"+k+"/meta.json", `{"default_provider":"prov"}`)
				for m := 0; m < capability.MaxCapMinors; m++ {
					put(t, root, fmt.Sprintf("capabilities/%s/%d.json", k, m), contractJSON(k, m, 60))
				}
			}
			put(t, root, "plugins/prov/plugin.json", `{"id":"prov","provides":[`+strings.Join(keys, ",")+`]}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, dir := registry(t)
			build(t, root)
			noRun(t)
			o := opts(t)
			o.Static = true
			r := check(t, dir, o)
			want := map[string]string{"entries": "more than 256 capabilities", "providers": "between 1 and 64 providers",
				"minors": "between 1 and 64 contract minors", "bytes": "larger than 4194304 bytes"}[name]
			found := false
			for _, f := range r.Findings {
				found = found || (f.Rule == "catalog" && strings.Contains(f.Msg, want))
			}
			if !found {
				t.Fatalf("no catalog finding: %+v", r.Findings)
			}
		})
	}
}

func TestHostAPIFloorUsesTheTable(t *testing.T) {
	_, dir := registry(t)
	put(t, dir, "plugin.json", strings.Replace(pluginJSON, `"^1.0"`, `"^1.4"`, 1))
	t.Cleanup(plugincheck.SetRun(func(ctx context.Context, name string, args, env []string, d string) ([]byte, []byte, error) {
		if len(args) >= 2 && args[0] == "mod" && args[1] == "edit" {
			return plugincheck.DefaultRun(ctx, name, args, env, d)
		}
		return nil, nil, nil
	}))
	o := opts(t)
	o.SDKDir = ""
	r := check(t, dir, o)
	for _, f := range r.Findings {
		if f.Rule == "host-api" && strings.Contains(f.Msg, "1.3") {
			return
		}
	}
	t.Fatalf("%+v", r.Findings)
}

func TestBumpRule(t *testing.T) {
	root, dir := registry(t)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	put(t, dir, "main.go", mainGo+"\n// changed\n")
	o := opts(t)
	o.Base = base
	if r := check(t, dir, o); ruleList(r) != "bump" {
		t.Fatalf("%+v", r.Findings)
	}
	put(t, dir, "plugin.json", strings.Replace(pluginJSON, `"1.0.0"`, `"1.0.1"`, 1))
	if r := check(t, dir, o); len(r.Findings) != 0 {
		t.Fatalf("%+v", r.Findings)
	}
}

func TestCapCatalogSkippedOutsideRegistry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "demo")
	put(t, dir, "plugin.json", strings.Replace(strings.Replace(pluginJSON, `"^1.0"`, `"^1.2"`, 1), `"contributes": {}`, `"requires": [{"capability": "checks@1", "optional": true}], "contributes": {}`, 1))
	put(t, dir, "main.go", mainGo)
	put(t, dir, "go.mod", goMod(t, "demo", ""))
	put(t, dir, "README.md", "# Demo\n\n## Permissions\n\n<!-- trinetra:permissions -->\n<!-- /trinetra:permissions -->\n")
	r := check(t, dir, opts(t))
	if strings.Contains(ruleList(r), "cap-catalog") {
		t.Fatalf("%+v", r.Findings)
	}
	if !strings.Contains(strings.Join(r.Skipped, "\n"), "cap-catalog") {
		t.Fatalf("skipped = %q findings %+v", r.Skipped, r.Findings)
	}
}
