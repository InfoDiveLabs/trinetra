package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func hasConfig(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, ".sdk-tool-version"))
	return err == nil && st.Mode().IsRegular()
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// findRoot returns the registry root at or above start: the outermost directory holding .sdk-tool-version that has the nearer ones under its plugins/.
func findRoot(start string) string {
	d, err := filepath.EvalSymlinks(start)
	if err != nil {
		return ""
	}
	root := ""
	for {
		if hasConfig(d) && (root == "" || within(filepath.Join(d, "plugins"), root)) {
			root = d
		}
		p := filepath.Dir(d)
		if p == d {
			return root
		}
		d = p
	}
}

func cwdRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return findRoot(wd)
}

// rootOfDir is the one place a plugin directory's registry is decided; the gate and the check both use it.
func rootOfDir(dir string) string { return findRoot(filepath.Dir(dir)) }

// resolveTarget turns a directory or, inside a registry, a bare plugin id into a real directory path.
func resolveTarget(arg string) (string, error) {
	croot := cwdRoot()
	if croot != "" && !strings.ContainsAny(arg, `/\`) && arg != "." && arg != ".." {
		p := filepath.Join(croot, "plugins", arg)
		if st, err := os.Lstat(p); err == nil {
			if !st.IsDir() {
				return "", fmt.Errorf("plugins/%s is not a plain directory", arg)
			}
			real, err := filepath.EvalSymlinks(p)
			if err != nil || real != p {
				return "", fmt.Errorf("plugins/%s does not resolve to itself", arg)
			}
			return p, nil
		}
	}
	abs, err := filepath.Abs(arg)
	if err != nil {
		return "", err
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s is not a directory", arg)
	}
	if croot != "" && !within(croot, abs) {
		return "", fmt.Errorf("%s is outside the registry checkout at %s", arg, croot)
	}
	return abs, nil
}

func resolveAll(pos []string) ([]string, error) {
	if len(pos) == 0 {
		pos = []string{"."}
	}
	var dirs []string
	for _, a := range pos {
		d, err := resolveTarget(a)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, d)
	}
	return dirs, nil
}

// gateRoot is the registry that decides which tool version runs a command.
func gateRoot(pos []string) string {
	if len(pos) == 0 {
		pos = []string{"."}
	}
	if d, err := resolveTarget(pos[0]); err == nil {
		return rootOfDir(d)
	}
	return cwdRoot()
}

// registryPlugins lists the plugin directories under root and a finding for each entry of plugins/ that is not a plain directory.
func registryPlugins(root string) (dirs, bad []string, err error) {
	ents, err := os.ReadDir(filepath.Join(root, "plugins"))
	if err != nil {
		return nil, nil, err
	}
	for _, e := range ents {
		name := e.Name()
		switch {
		case !e.Type().IsDir() && e.Type().IsRegular() && (name == ".DS_Store" || name == "README.md"):
		case !e.Type().IsDir():
			bad = append(bad, "plugins/"+name+" is not a plain directory")
		case !strings.HasPrefix(name, "_"):
			dirs = append(dirs, filepath.Join(root, "plugins", name))
		}
	}
	sort.Strings(dirs)
	return dirs, bad, nil
}

// nestedConfig lists .sdk-tool-version and .go-version files under root other than the root's own.
func nestedConfig(root string) []string {
	var out []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.IsDir() && (d.Name() == ".sdk-tool-version" || d.Name() == ".go-version") && filepath.Dir(p) != root {
			rel, _ := filepath.Rel(root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}
