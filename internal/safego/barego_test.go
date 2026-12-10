package safego_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var exempt = map[string]string{
	"internal/errlog/journal.go":                            "self",
	"cmd/trinetra-release/cosign_dispatch.go":               "cli",
	"cmd/trinetra-release/keyfile.go":                       "cli",
	"internal/plugin/plugintest/testdata/e2eplugin/main.go": "cli",
}

var pending = map[string]string{
	"cmd/trinetra-web/main.go":                   "task10",
	"internal/control/client.go":                 "task7",
	"internal/control/plugin_host.go":            "task9",
	"internal/control/server.go":                 "task7",
	"internal/fleet/child.go":                    "task8",
	"internal/pluginhost/brokererr.go":           "task9",
	"internal/pluginhost/caller.go":              "task9",
	"internal/pluginhost/host.go":                "task9",
	"internal/pluginhost/jobs.go":                "task9",
	"internal/pluginhost/ping.go":                "task9",
	"internal/pluginhost/service.go":             "task9",
	"internal/pluginsandbox/landlock_linux.go":   "task9",
	"internal/pluginsandbox/spawn_linux.go":      "task9",
	"internal/trinetra/companions.go":            "task7",
	"internal/trinetra/control_socket.go":        "task7",
	"internal/trinetra/coreapi_inproc.go":        "task7",
	"internal/trinetra/daemon.go":                "task7",
	"internal/trinetra/fleet_daemon.go":          "task8",
	"internal/trinetra/fleet_dispatch.go":        "task8",
	"internal/trinetra/fleet_plugins_child.go":   "task8",
	"internal/trinetra/fleet_rollout_child.go":   "task8",
	"internal/trinetra/fleet_rollout.go":         "task8",
	"internal/trinetra/fleet_rpc_child.go":       "task8",
	"internal/trinetra/logfollow.go":             "task7",
	"internal/trinetra/notifier.go":              "task7",
	"internal/trinetra/plugin_cmd_runtime.go":    "task9",
	"internal/trinetra/plugin_runtime_proc.go":   "task9",
	"internal/trinetra/plugins_wire_hostapi.go":  "task9",
	"internal/trinetra/plugins_wire_registry.go": "task9",
	"internal/trinetra/shutdown_hooks.go":        "task7",
	"internal/trinetra/slowcollector.go":         "task7",
	"internal/trinetra/update_guard.go":          "task7",
	"internal/trinetra/web_supervisor.go":        "task7",
	"internal/web/enroll_tokens.go":              "task10",
	"internal/web/plugin_render.go":              "task10",
	"internal/web/serving.go":                    "task10",
	"internal/web/session.go":                    "task10",
	"internal/web/statuspage_targets.go":         "task10",
}

func bareGo(t *testing.T) map[string][]int {
	t.Helper()
	root := filepath.Join("..", "..")
	found := map[string][]int{}
	fset := token.NewFileSet()
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/safego/") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Errorf("parse %s: %v", rel, err)
				return nil
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if g, ok := n.(*ast.GoStmt); ok {
					found[rel] = append(found[rel], fset.Position(g.Pos()).Line)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func TestNoBareGo(t *testing.T) {
	found := bareGo(t)
	var bad []string
	for path, lines := range found {
		if _, ok := exempt[path]; ok {
			continue
		}
		if _, ok := pending[path]; ok {
			continue
		}
		for _, l := range lines {
			bad = append(bad, path+":"+strconv.Itoa(l))
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("%s: bare go statement; use safego.Go or safego.Once", b)
	}
	for _, m := range []map[string]string{exempt, pending} {
		for path := range m {
			if len(found[path]) == 0 {
				t.Errorf("%s has no bare go statement; remove it from the map", path)
			}
		}
	}
	for path := range exempt {
		if _, ok := pending[path]; ok {
			t.Errorf("%s is in both maps", path)
		}
	}
}

func TestPendingIsEmpty(t *testing.T) {
	t.Skip("Task 21 unskips this once Tasks 7 to 10 have converted every pending file")
	if len(pending) != 0 {
		t.Fatalf("%d files still pending", len(pending))
	}
}
