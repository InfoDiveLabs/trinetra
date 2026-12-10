package safego_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type allow struct {
	why string
	n   int
}

var exempt = map[string]allow{
	"cmd/trinetra-release/cosign_dispatch.go":               {"cli", 2},
	"cmd/trinetra-release/keyfile.go":                       {"cli", 2},
	"internal/errlog/journal.go":                            {"self", 1},
	"internal/plugin/plugintest/testdata/e2eplugin/main.go": {"cli", 1},
}

var pending = map[string]allow{
	"cmd/trinetra-web/main.go":                   {"task10", 1},
	"internal/control/client.go":                 {"task7", 4},
	"internal/control/plugin_host.go":            {"task9", 2},
	"internal/control/server.go":                 {"task7", 3},
	"internal/fleet/child.go":                    {"task8", 5},
	"internal/icmpecho/echo_linux.go":            {"task7", 1},
	"internal/pluginhost/brokererr.go":           {"task9", 1},
	"internal/pluginhost/caller.go":              {"task9", 2},
	"internal/pluginhost/host.go":                {"task9", 1},
	"internal/pluginhost/jobs.go":                {"task9", 3},
	"internal/pluginhost/ping.go":                {"task9", 1},
	"internal/pluginhost/service.go":             {"task9", 1},
	"internal/pluginsandbox/landlock_linux.go":   {"task9", 1},
	"internal/pluginsandbox/spawn_linux.go":      {"task9", 1},
	"internal/trinetra/companions.go":            {"task7", 2},
	"internal/trinetra/control_socket.go":        {"task7", 1},
	"internal/trinetra/coreapi_inproc.go":        {"task7", 3},
	"internal/trinetra/daemon.go":                {"task7", 11},
	"internal/trinetra/exec_kill.go":             {"task7", 1},
	"internal/trinetra/fleet_daemon.go":          {"task8", 6},
	"internal/trinetra/fleet_dispatch.go":        {"task8", 2},
	"internal/trinetra/fleet_plugins_child.go":   {"task8", 3},
	"internal/trinetra/fleet_rollout.go":         {"task8", 2},
	"internal/trinetra/fleet_rollout_child.go":   {"task8", 1},
	"internal/trinetra/fleet_rpc_child.go":       {"task8", 2},
	"internal/trinetra/logfollow.go":             {"task7", 4},
	"internal/trinetra/notifier.go":              {"task7", 2},
	"internal/trinetra/plugin_cmd_runtime.go":    {"task9", 1},
	"internal/trinetra/plugin_runtime_proc.go":   {"task9", 2},
	"internal/trinetra/plugins_wire_hostapi.go":  {"task9", 1},
	"internal/trinetra/plugins_wire_registry.go": {"task9", 1},
	"internal/trinetra/shutdown_hooks.go":        {"task7", 1},
	"internal/trinetra/slowcollector.go":         {"task7", 1},
	"internal/trinetra/update_guard.go":          {"task7", 1},
	"internal/trinetra/web_supervisor.go":        {"task7", 1},
	"internal/web/enroll_tokens.go":              {"task10", 1},
	"internal/web/plugin_render.go":              {"task10", 1},
	"internal/web/serving.go":                    {"task10", 4},
	"internal/web/session.go":                    {"task10", 1},
	"internal/web/statuspage_targets.go":         {"task10", 1},
}

func starts(fset *token.FileSet, f *ast.File) []int {
	var lines []int
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.GoStmt:
			lines = append(lines, fset.Position(n.Pos()).Line)
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				break
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "safego" {
				break
			}
			if sel.Sel.Name == "AfterFunc" || sel.Sel.Name == "Go" {
				lines = append(lines, fset.Position(n.Pos()).Line)
			}
		}
		return true
	})
	return lines
}

func scan(t *testing.T) map[string][]int {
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
			if lines := starts(fset, f); len(lines) > 0 {
				found[rel] = lines
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func problems(found map[string][]int, exempt, pending map[string]allow) []string {
	var out []string
	for path, lines := range found {
		a, inE := exempt[path]
		p, inP := pending[path]
		switch {
		case inE && inP:
			out = append(out, path+" is in both maps")
		case !inE && !inP:
			out = append(out, fmt.Sprintf("%s: goroutine start at lines %v; use safego.Go or safego.Once", path, lines))
		case inP:
			a = p
		}
		if (inE || inP) && len(lines) != a.n {
			out = append(out, fmt.Sprintf("%s: %d goroutine starts at lines %v, map allows %d; convert the new one or update the count", path, len(lines), lines, a.n))
		}
	}
	for _, m := range []map[string]allow{exempt, pending} {
		for path := range m {
			if len(found[path]) == 0 {
				out = append(out, path+" has no goroutine start; remove it from the map")
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestNoBareGo(t *testing.T) {
	for _, p := range problems(scan(t), exempt, pending) {
		t.Error(p)
	}
}

func TestStartsDetected(t *testing.T) {
	src := `package x

func f(ctx context.Context, wg *sync.WaitGroup) {
	go f(ctx, wg)
	wg.Go(func() {})
	time.AfterFunc(time.Second, func() {})
	context.AfterFunc(ctx, func() {})
	safego.Go("c", nil)
	safego.Once("c", nil)
	fmt.Println()
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	if got := starts(fset, f); fmt.Sprint(got) != "[4 5 6 7]" {
		t.Fatalf("starts = %v", got)
	}
}

func TestProblemsCountsPerFile(t *testing.T) {
	found := map[string][]int{"a.go": {3, 9}}
	cases := []struct {
		name    string
		ex, pe  map[string]allow
		wantBad bool
	}{
		{"exact exempt", map[string]allow{"a.go": {"cli", 2}}, nil, false},
		{"exact pending", nil, map[string]allow{"a.go": {"task7", 2}}, false},
		{"one more than exempt", map[string]allow{"a.go": {"cli", 1}}, nil, true},
		{"one more than pending", nil, map[string]allow{"a.go": {"task7", 1}}, true},
		{"one fewer", map[string]allow{"a.go": {"cli", 3}}, nil, true},
		{"unlisted", nil, nil, true},
		{"stale", map[string]allow{"a.go": {"cli", 2}, "b.go": {"cli", 1}}, nil, true},
		{"both", map[string]allow{"a.go": {"cli", 2}}, map[string]allow{"a.go": {"task7", 2}}, true},
	}
	for _, c := range cases {
		if bad := len(problems(found, c.ex, c.pe)) > 0; bad != c.wantBad {
			t.Errorf("%s: problems %v", c.name, problems(found, c.ex, c.pe))
		}
	}
}

func TestPendingIsEmpty(t *testing.T) {
	t.Skip("Task 21 unskips this once Tasks 7 to 10 have converted every pending file")
	if len(pending) != 0 {
		t.Fatalf("%d files still pending", len(pending))
	}
}
