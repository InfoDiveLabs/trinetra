package plugincheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
)

var buildArches = []string{"amd64", "arm64", "arm"}

func (c *checker) build(m manifest.Manifest, srcDir string, env []string) {
	dst := filepath.Join(c.stage, m.ID)
	for _, arch := range buildArches {
		bin := filepath.Join(dst, "bin", "linux-"+arch, manifest.BinaryName(m.ID))
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			c.add("build", "%v", err)
			return
		}
		benv := append(append([]string{}, env...), "GOOS=linux", "GOARCH="+arch, "GOARM=7")
		ctx, cancel := context.WithTimeout(c.ctx, 15*time.Minute)
		so, se, err := run(ctx, "go", []string{"build", "-trimpath", "-buildvcs=false", "-o", bin, "."}, benv, srcDir)
		cancel()
		c.stream(so, se)
		if err != nil {
			c.add("build", "linux/%s: %v: %s", arch, err, tail(append(append([]byte{}, so...), se...)))
			return
		}
	}
	if err := copyFile(filepath.Join(srcDir, "plugin.json"), filepath.Join(dst, "plugin.json")); err != nil {
		c.add("build", "%v", err)
		return
	}
	for _, sub := range []string{"files", "contracts"} {
		if err := copyTree(filepath.Join(srcDir, sub), filepath.Join(dst, sub)); err != nil {
			c.add("build", "%v", err)
			return
		}
	}
	if _, err := pack.FillHashes(dst, "plugin.json"); err != nil {
		c.add("hashes", "%v", err)
		return
	}
	rec, err := hashTree(dst)
	if err != nil {
		c.add("build", "%v", err)
		return
	}
	c.staged, c.record = dst, rec
}

func hashTree(root string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	return out, err
}

// verifyStage requires the staged build to still be what FillHashes hashed.
func (c *checker) verifyStage() {
	if c.staged == "" {
		return
	}
	now, err := hashTree(c.staged)
	if err == nil && maps.Equal(now, c.record) {
		return
	}
	var diff []string
	for rel, h := range now {
		if c.record[rel] != h {
			diff = append(diff, rel)
		}
	}
	for rel := range c.record {
		if _, ok := now[rel]; !ok {
			diff = append(diff, rel)
		}
	}
	slices.Sort(diff)
	c.add("output-modified", "the built artifact changed while the plugin's code ran (%s); nothing was written to the output directory", strings.Join(diff, ", "))
}

// publish copies the verified staged build to Out/<id>, hashing each file as it is copied.
func (c *checker) publish() {
	if c.o.Out == "" || c.staged == "" {
		return
	}
	dst := filepath.Join(c.o.Out, filepath.Base(c.staged))
	fail := func(format string, a ...any) {
		os.RemoveAll(dst)
		c.add("output-modified", format, a...)
	}
	if err := os.RemoveAll(dst); err != nil {
		c.add("build", "%v", err)
		return
	}
	for rel, want := range c.record {
		src := filepath.Join(c.staged, filepath.FromSlash(rel))
		st, err := os.Lstat(src)
		if err != nil || !st.Mode().IsRegular() {
			fail("%s is missing or not a regular file", rel)
			return
		}
		in, err := os.Open(src)
		if err != nil {
			fail("%v", err)
			return
		}
		out := filepath.Join(dst, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			in.Close()
			fail("%v", err)
			return
		}
		f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_EXCL, st.Mode().Perm())
		if err != nil {
			in.Close()
			fail("%v", err)
			return
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(f, h), in)
		in.Close()
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil || hex.EncodeToString(h.Sum(nil)) != want {
			fail("%s changed while it was copied", rel)
			return
		}
	}
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string) error {
	if _, err := os.Lstat(src); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		switch {
		case d.IsDir():
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		case d.Type().IsRegular():
			return copyFile(p, filepath.Join(dst, rel))
		}
		return fmt.Errorf("%s: only regular files are allowed", strings.TrimPrefix(p, src+string(filepath.Separator)))
	})
}
