package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// findRoot returns the nearest directory at or above start that holds .sdk-tool-version.
func findRoot(start string) string {
	d, err := filepath.EvalSymlinks(start)
	if err != nil {
		return ""
	}
	for {
		if st, err := os.Stat(filepath.Join(d, ".sdk-tool-version")); err == nil && st.Mode().IsRegular() {
			return d
		}
		if p := filepath.Dir(d); p != d {
			d = p
			continue
		}
		return ""
	}
}

func cwdRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return findRoot(wd)
}

func rootOfDir(dir string) string { return findRoot(filepath.Dir(dir)) }

// resolveTarget turns a directory or, inside a registry, a bare plugin id into a real directory path.
func resolveTarget(arg string) (string, error) {
	if !strings.ContainsAny(arg, `/\`) && arg != "." && arg != ".." {
		if root := cwdRoot(); root != "" {
			p := filepath.Join(root, "plugins", arg)
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				return filepath.EvalSymlinks(p)
			}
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
	if len(pos) > 0 {
		if d, err := resolveTarget(pos[0]); err == nil {
			return rootOfDir(d)
		}
	}
	return cwdRoot()
}

func registryPlugins(root string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(root, "plugins"))
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), "_") && !strings.HasPrefix(e.Name(), ".") {
			dirs = append(dirs, filepath.Join(root, "plugins", e.Name()))
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}
