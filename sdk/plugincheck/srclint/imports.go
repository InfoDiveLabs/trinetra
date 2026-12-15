package srclint

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
)

const sdkImportPrefix = "github.com/InfoDiveLabs/trinetra/sdk"

// walkGo parses every .go file under dir, skipping testdata directories, and calls fn for each.
func walkGo(dir string, mode parser.Mode, fn func(fset *token.FileSet, f *ast.File)) error {
	fset := token.NewFileSet()
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" && p != dir {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, mode)
		if err != nil {
			return err
		}
		fn(fset, f)
		return nil
	})
}

func under(path, root string) bool { return path == root || strings.HasPrefix(path, root+"/") }

// Imports reports imports outside the standard library, the SDK and importPath, in every Go file under dir including tests.
func Imports(dir, importPath string) ([]plugincheck.Finding, error) {
	var out []plugincheck.Finding
	err := walkGo(dir, parser.ImportsOnly, func(fset *token.FileSet, f *ast.File) {
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			pos := fset.Position(im.Pos())
			rel, err := filepath.Rel(dir, pos.Filename)
			if err != nil {
				rel = filepath.Base(pos.Filename)
			}
			if p == "C" {
				out = append(out, plugincheck.Finding{Rule: "imports", Msg: rel + ":" + strconv.Itoa(pos.Line) + " cgo is not allowed"})
				continue
			}
			if slices.Contains(strings.Split(p, "/"), "testdata") {
				out = append(out, plugincheck.Finding{Rule: "imports", Msg: rel + ":" + strconv.Itoa(pos.Line) + " imports " + p + "; testdata is never scanned, so it may not be imported"})
				continue
			}
			first, _, _ := strings.Cut(p, "/")
			if !strings.Contains(first, ".") || under(p, sdkImportPrefix) || under(p, importPath) {
				continue
			}
			out = append(out, plugincheck.Finding{Rule: "imports",
				Msg: rel + ":" + strconv.Itoa(pos.Line) + " imports " + p + "; a plugin may import only the standard library, the SDK and its own packages"})
		}
	})
	return out, err
}
