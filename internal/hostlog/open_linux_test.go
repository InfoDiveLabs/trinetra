//go:build linux

package hostlog

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

func tmpRoot(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func pol(root string, pats ...string) Policy {
	return Policy{Patterns: pats, Roots: []string{root}}
}

func TestOpenReadsRegularFile(t *testing.T) {
	root := tmpRoot(t)
	write(t, filepath.Join(root, "a.log"), "hello\n")
	f, fi, err := Open(pol(root, root+"/*.log"), root+"/a.log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	b, _ := io.ReadAll(f)
	if string(b) != "hello\n" || fi.Size() != 6 || !fi.Mode().IsRegular() {
		t.Fatalf("%q %v", b, fi)
	}
}

func TestOpenRefusesSymlinkFile(t *testing.T) {
	root := tmpRoot(t)
	if err := os.Symlink("/etc/hostname", filepath.Join(root, "access.log")); err != nil {
		t.Fatal(err)
	}
	f, _, err := Open(pol(root, root+"/*.log"), root+"/access.log")
	if err == nil || !errors.Is(err, syscall.ELOOP) || f != nil {
		t.Fatalf("%v %v", f, err)
	}
}

func TestOpenRefusesSymlinkDir(t *testing.T) {
	root := tmpRoot(t)
	real := filepath.Join(root, "real")
	os.Mkdir(real, 0o755)
	write(t, filepath.Join(real, "a.log"), "x")
	os.Symlink(real, filepath.Join(root, "link"))
	if f, _, err := Open(pol(root, root+"/link/*.log"), root+"/link/a.log"); err == nil {
		f.Close()
		t.Fatal("opened through a symlinked directory")
	}
}

func TestOpenRefusesSymlinkAncestor(t *testing.T) {
	root := tmpRoot(t)
	real := filepath.Join(root, "real", "sub")
	os.MkdirAll(real, 0o755)
	write(t, filepath.Join(real, "a.log"), "x")
	os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link"))
	if f, _, err := Open(pol(root, root+"/link/sub/*.log"), root+"/link/sub/a.log"); err == nil {
		f.Close()
		t.Fatal("opened through a symlinked ancestor")
	}
}

func TestOpenRefusesHardLink(t *testing.T) {
	root := tmpRoot(t)
	write(t, filepath.Join(root, "a.log"), "x")
	if err := os.Link(filepath.Join(root, "a.log"), filepath.Join(root, "b.log")); err != nil {
		t.Fatal(err)
	}
	f, _, err := Open(pol(root, root+"/*.log"), root+"/a.log")
	if err == nil || !strings.Contains(err.Error(), "hard-linked") || f != nil {
		t.Fatalf("%v", err)
	}
}

func TestOpenRefusesFIFO(t *testing.T) {
	root := tmpRoot(t)
	if err := syscall.Mkfifo(filepath.Join(root, "a.log"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		f, _, err := Open(pol(root, root+"/*.log"), root+"/a.log")
		if f != nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Open blocked on a FIFO")
	}
}

func TestOpenRefusesDirectory(t *testing.T) {
	root := tmpRoot(t)
	os.Mkdir(filepath.Join(root, "x.log"), 0o755)
	if f, _, err := Open(pol(root, root+"/*.log"), root+"/x.log"); err == nil {
		f.Close()
		t.Fatal("opened a directory")
	}
}

func TestOpenRefusesDeniedEvenWhenPatternMatches(t *testing.T) {
	root := tmpRoot(t)
	write(t, filepath.Join(root, "auth.log"), "secret")
	if f, _, err := Open(pol(root, root+"/*.log"), root+"/auth.log"); err == nil || !errors.Is(err, ErrNotGranted) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("%v", err)
	}
}

func TestOpenRefusesUngrantedPathBeforeTouchingTheFilesystem(t *testing.T) {
	root := tmpRoot(t)
	_, _, e1 := Open(pol(root, root+"/*.log"), root+"/nothere.txt")
	write(t, filepath.Join(root, "there.txt"), "x")
	_, _, e2 := Open(pol(root, root+"/*.log"), root+"/there.txt")
	if !errors.Is(e1, ErrNotGranted) || !errors.Is(e2, ErrNotGranted) || e1.Error() != e2.Error() {
		t.Fatalf("%v %v", e1, e2)
	}
}

func TestOpenSwapRace(t *testing.T) {
	root := tmpRoot(t)
	secret := filepath.Join(t.TempDir(), "secret")
	write(t, secret, "TOPSECRET")
	path := filepath.Join(root, "access.log")
	write(t, path, "public")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			os.Remove(path)
			if i%2 == 0 {
				os.Symlink(secret, path)
			} else {
				write(t, path, "public")
			}
		}
		close(stop)
	}()
	p := pol(root, root+"/*.log")
	for done := false; !done; {
		select {
		case <-stop:
			done = true
		default:
		}
		f, _, err := Open(p, path)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(f)
		f.Close()
		if strings.Contains(string(b), "TOPSECRET") {
			t.Fatal("read the secret through the swapped symlink")
		}
	}
	wg.Wait()
}

func TestListMatchesOnlyPatternAndSkipsBad(t *testing.T) {
	root := tmpRoot(t)
	write(t, filepath.Join(root, "a.log"), "aa")
	write(t, filepath.Join(root, "b.txt"), "b")
	os.Symlink("/etc/hostname", filepath.Join(root, "c.log"))
	syscall.Mkfifo(filepath.Join(root, "d.log"), 0o644)
	write(t, filepath.Join(root, "e.log"), "e")
	os.Link(filepath.Join(root, "e.log"), filepath.Join(root, "e.hard"))
	os.Mkdir(filepath.Join(root, "f.log"), 0o755)
	got, trunc, err := List(pol(root, root+"/*.log"), 256)
	if err != nil || trunc {
		t.Fatalf("%v %v", err, trunc)
	}
	if len(got) != 1 || got[0].Path != root+"/a.log" || got[0].Size != 2 || got[0].ID == "" || got[0].ModTime == 0 {
		t.Fatalf("%+v", got)
	}
}

func TestListCapAndTruncated(t *testing.T) {
	root := tmpRoot(t)
	for i := 0; i < 300; i++ {
		write(t, filepath.Join(root, fmt.Sprintf("f%03d.log", i)), "x")
	}
	got, trunc, err := List(pol(root, root+"/*.log"), plugin.MaxLogFilesListed)
	if err != nil || !trunc || len(got) != 256 {
		t.Fatalf("%d %v %v", len(got), trunc, err)
	}
	if got[0].Path != root+"/f000.log" || got[255].Path != root+"/f255.log" {
		t.Fatalf("%s %s", got[0].Path, got[255].Path)
	}
}

func TestListMultiplePatternsSortedAndDeduped(t *testing.T) {
	root := tmpRoot(t)
	os.Mkdir(filepath.Join(root, "app"), 0o755)
	write(t, filepath.Join(root, "z.log"), "z")
	write(t, filepath.Join(root, "app", "a.log"), "a")
	write(t, filepath.Join(root, "auth.log"), "denied")
	got, _, err := List(pol(root, root+"/*.log", root+"/z.log", root+"/app/*.log"), 256)
	if err != nil || len(got) != 2 || got[0].Path != root+"/app/a.log" || got[1].Path != root+"/z.log" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestListMissingDirectoryIsEmpty(t *testing.T) {
	root := tmpRoot(t)
	got, trunc, err := List(pol(root, root+"/gone/*.log"), 256)
	if err != nil || trunc || len(got) != 0 {
		t.Fatalf("%v %v %v", got, trunc, err)
	}
}

func TestListRefusesSymlinkedDirectory(t *testing.T) {
	root := tmpRoot(t)
	os.Mkdir(filepath.Join(root, "real"), 0o755)
	write(t, filepath.Join(root, "real", "a.log"), "x")
	os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "link"))
	got, _, _ := List(pol(root, root+"/link/*.log"), 256)
	if len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestOpenFileUsesNoPathHelpers(t *testing.T) {
	banned := map[string]bool{
		"os.Open": true, "os.OpenFile": true, "os.Stat": true, "os.Lstat": true, "os.ReadDir": true, "os.ReadFile": true,
		"filepath.EvalSymlinks": true, "filepath.Glob": true, "filepath.Walk": true, "filepath.WalkDir": true,
	}
	f, err := parser.ParseFile(token.NewFileSet(), "open_linux.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && banned[id.Name+"."+sel.Sel.Name] {
				t.Errorf("open_linux.go uses %s.%s", id.Name, sel.Sel.Name)
			}
		}
		return true
	})
}

func TestListWalksEachDirectoryOnce(t *testing.T) {
	root := tmpRoot(t)
	os.Mkdir(filepath.Join(root, "app"), 0o755)
	for i := 0; i < 40; i++ {
		write(t, filepath.Join(root, fmt.Sprintf("f%02d.log", i)), "x")
	}
	write(t, filepath.Join(root, "app", "a.log"), "x")
	walks := 0
	walkHook = func() { walks++ }
	defer func() { walkHook = nil }()
	got, _, err := List(pol(root, root+"/*.log", root+"/app/*.log"), 256)
	if err != nil || len(got) != 41 {
		t.Fatalf("%d %v", len(got), err)
	}
	if walks != 2 {
		t.Fatalf("%d walks for 41 files in 2 directories", walks)
	}
}

func TestListTruncatedWhenDirectoryHasTooManyNames(t *testing.T) {
	root := tmpRoot(t)
	for i := 0; i < maxNames+50; i++ {
		write(t, filepath.Join(root, fmt.Sprintf("n%05d.txt", i)), "")
	}
	write(t, filepath.Join(root, "a.log"), "x")
	got, trunc, err := List(pol(root, root+"/*.log"), 256)
	if err != nil || !trunc || len(got) > 1 {
		t.Fatalf("%d %v %v", len(got), trunc, err)
	}
}
