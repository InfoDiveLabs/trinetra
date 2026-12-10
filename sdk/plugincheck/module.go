package plugincheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	sdkModule        = "github.com/InfoDiveLabs/trinetra/sdk"
	pluginModuleBase = "github.com/InfoDiveLabs/trinetra-plugins/plugins/"
)

var sdkVersionRe = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

type goMod struct {
	Module struct {
		Path       string
		Deprecated string
	}
	Go      string
	Require []struct {
		Path, Version string
		Indirect      bool
	}
	Toolchain string
	GoDebug   []json.RawMessage
	Exclude   []json.RawMessage
	Replace   []json.RawMessage
	Retract   []json.RawMessage
	Tool      []json.RawMessage
	Ignore    []json.RawMessage
}

// moduleFindings applies the go.mod rules and returns the pinned SDK version when it is a tagged release.
func (c *checker) moduleFindings(id string) (pin string) {
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Minute)
	defer cancel()
	stdout, stderr, err := run(ctx, "go", []string{"mod", "edit", "-json"}, c.env, c.dir)
	var gm goMod
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(stdout))
		dec.DisallowUnknownFields()
		if err = dec.Decode(&gm); err != nil && strings.Contains(err.Error(), "unknown field") {
			c.add("module-directive", "go.mod has a directive this tool does not know (%s); only module, go and one require are allowed", tail([]byte(err.Error())))
			return ""
		}
	} else if len(stderr) > 0 {
		err = fmt.Errorf("%w: %s", err, tail(stderr))
	}
	if err != nil {
		c.add("module-file", "go.mod: %v", err)
		return ""
	}
	if c.registry != "" && gm.Module.Path != pluginModuleBase+id {
		c.add("module-path", "module path is %q, want %q", gm.Module.Path, pluginModuleBase+id)
	}
	switch {
	case len(gm.Require) != 1:
		c.add("module-require", "go.mod must require exactly the SDK, found %d requirements", len(gm.Require))
	case gm.Require[0].Path != sdkModule:
		c.add("module-require", "go.mod requires %s; the only requirement allowed is %s", gm.Require[0].Path, sdkModule)
	case !sdkVersionRe.MatchString(gm.Require[0].Version):
		c.add("module-require", "SDK version %q must be a tagged vX.Y.Z", gm.Require[0].Version)
	default:
		if raw, err := os.ReadFile(filepath.Join(c.dir, "go.mod")); err != nil {
			c.add("module-require", "go.mod: %v", err)
		} else if _, err := SDKRequire(raw); err != nil {
			c.add("module-require", "go.mod: %v", err)
		}
	}
	for _, r := range gm.Require {
		if r.Path == sdkModule && sdkVersionRe.MatchString(r.Version) {
			pin = r.Version
		}
	}
	for _, d := range []struct {
		name string
		n    int
	}{{"replace", len(gm.Replace)}, {"exclude", len(gm.Exclude)}, {"retract", len(gm.Retract)}, {"tool", len(gm.Tool)},
		{"godebug", len(gm.GoDebug)}, {"toolchain", len(gm.Toolchain)}, {"ignore", len(gm.Ignore)}} {
		if d.n > 0 {
			c.add("module-directive", "go.mod has a %s directive; replace, exclude, retract, tool, toolchain, godebug and ignore are not allowed", d.name)
		}
	}
	if c.registry != "" && gm.Go != c.goVersion {
		c.add("module-go", "go.mod says go %s, .go-version says %s", gm.Go, c.goVersion)
	}
	c.nestedFindings()
	if pin != "" {
		if _, ok := SDKHostAPI[pin]; !ok {
			c.add("sdk-version", "SDK %s is not known to this tool; update .sdk-tool-version", pin)
		}
	}
	return pin
}

func (c *checker) nestedFindings() {
	filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			c.add("module-nested", "cannot read %s: %v", p, err)
			return nil
		}
		if p == c.dir {
			return nil
		}
		rel, _ := filepath.Rel(c.dir, p)
		switch {
		case rel == "vendor":
			c.add("module-nested", "vendor is not allowed")
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case !d.IsDir() && d.Name() == "go.mod" && rel != "go.mod":
			c.add("module-nested", "%s: a plugin is one module", filepath.ToSlash(rel))
		}
		return nil
	})
}

func (c *checker) sumFindings() {
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Minute)
	defer cancel()
	stdout, stderr, err := run(ctx, "go", []string{"mod", "tidy", "-diff"}, c.env, c.dir)
	if err != nil {
		c.add("module-sum", "go mod tidy -diff: %v: %s", err, tail(append(append([]byte{}, stdout...), stderr...)))
	}
}

func goModPath(dir string) (string, bool) {
	for d := dir; ; d = filepath.Dir(d) {
		if st, err := os.Stat(filepath.Join(d, "go.mod")); err == nil && st.Mode().IsRegular() {
			return d, true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}
