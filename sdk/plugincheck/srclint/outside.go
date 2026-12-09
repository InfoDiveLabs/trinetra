package srclint

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

var outsideCalls = map[string]map[string]bool{
	"os":            {"Open": true, "OpenFile": true, "ReadFile": true, "ReadDir": true, "Stat": true, "DirFS": true, "Chdir": true},
	"path/filepath": {"Join": true, "Glob": true, "Abs": true, "WalkDir": true},
}

func leavesDir(v string) bool {
	return v == ".." || strings.HasPrefix(v, "../") || strings.Contains(v, "/../")
}

// Outside reports string-literal arguments of file calls that leave the plugin directory, in every Go file under dir including tests.
func Outside(dir string) ([]plugincheck.Finding, error) {
	var out []plugincheck.Finding
	err := walkGo(dir, 0, func(fset *token.FileSet, f *ast.File) {
		names := map[string]string{}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			if outsideCalls[p] == nil {
				continue
			}
			name := p[strings.LastIndex(p, "/")+1:]
			if im.Name != nil {
				name = im.Name.Name
			}
			names[name] = p
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || !outsideCalls[names[id.Name]][sel.Sel.Name] {
				return true
			}
			for _, a := range c.Args {
				bl, ok := a.(*ast.BasicLit)
				if !ok || bl.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(bl.Value)
				if err != nil || !leavesDir(v) {
					continue
				}
				pos := fset.Position(bl.Pos())
				rel, err := filepath.Rel(dir, pos.Filename)
				if err != nil {
					rel = filepath.Base(pos.Filename)
				}
				out = append(out, plugincheck.Finding{Rule: "outside-dir",
					Msg: rel + ":" + strconv.Itoa(pos.Line) + " " + id.Name + "." + sel.Sel.Name + "(" + strconv.Quote(v) + ") reaches outside the plugin directory"})
			}
			return true
		})
	})
	return out, err
}
