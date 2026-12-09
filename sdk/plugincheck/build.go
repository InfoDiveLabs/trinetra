package plugincheck

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
)

var buildArches = []string{"amd64", "arm64", "arm"}

func (c *checker) build(m manifest.Manifest, srcDir string, env []string) {
	out := c.o.Out
	if out == "" {
		tmp, err := os.MkdirTemp("", "plugincheck-build-")
		if err != nil {
			c.add("build", "%v", err)
			return
		}
		defer os.RemoveAll(tmp)
		out = tmp
	}
	dst := filepath.Join(out, m.ID)
	if err := os.RemoveAll(dst); err != nil {
		c.add("build", "%v", err)
		return
	}
	c.builtOut = dst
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
