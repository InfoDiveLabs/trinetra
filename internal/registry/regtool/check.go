package regtool

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck/srclint"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Check is CheckBasic plus the registry lint rules (warnings included) and the embedded-manifest comparison.
func Check(pluginDir string) error { return CheckWith(pluginDir, nil) }

// CheckWith is Check that also compares the plugin's capabilities with cat.
func CheckWith(pluginDir string, cat capability.Catalog) error {
	if err := CheckBasic(pluginDir); err != nil {
		return err
	}
	fs, err := plugincheck.Lint(pluginDir, plugincheck.ModeRegistry, plugincheck.Options{Catalog: cat, Source: srclint.Source})
	if err != nil {
		return err
	}
	if errs := plugincheck.Errors(fs, plugincheck.ModeRegistry); len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, f := range errs {
			msgs[i] = f.String()
		}
		return fmt.Errorf("lint: %s", strings.Join(msgs, "; "))
	}
	return checkEmbedded(pluginDir)
}

// CheckBasic validates the plugin source tree at pluginDir: manifest, host_api range, directory name,
// and that its non-test Go files import no internal packages.
func CheckBasic(pluginDir string) error {
	raw, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil {
		return err
	}
	m, err := manifest.DecodeLoose(raw)
	if err != nil {
		return err
	}
	if len(m.Binaries) == 0 {
		m.Binaries = []manifest.Binary{{OS: "linux", Arch: "amd64", SHA256: strings.Repeat("0", 64), Size: 1}}
	}
	if len(m.Contracts) == 0 && len(m.Provides) > 0 {
		m.Contracts = map[string]string{}
		for _, p := range m.Provides {
			m.Contracts[p] = strings.Repeat("0", 64)
		}
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if err := protocol.HostAPICompatible(m.HostAPI); err != nil {
		return err
	}
	if _, err := update.ParseVersion(m.Version); err != nil {
		return err
	}
	if m.MinTrinetra != "" {
		if _, err := update.ParseVersion(m.MinTrinetra); err != nil {
			return fmt.Errorf("manifest: min_trinetra: %w", err)
		}
	}
	dir := filepath.Base(filepath.Clean(pluginDir))
	if !strings.HasPrefix(dir, "_") && dir != m.ID {
		return fmt.Errorf("plugin directory %q must be named after the manifest id %q", dir, m.ID)
	}
	return checkImports(pluginDir)
}

// checkImports keeps plugins buildable outside the Trinetra module, where internal packages are unreachable.
func checkImports(pluginDir string) error {
	files, err := filepath.Glob(filepath.Join(pluginDir, "*.go"))
	if err != nil {
		return err
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, im := range af.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			if strings.Contains(p, "/internal/") || strings.HasSuffix(p, "/internal") {
				return fmt.Errorf("%s imports %s: plugins may use the standard library and pkg/pluginsdk only", filepath.Base(f), p)
			}
		}
	}
	return nil
}

// checkEmbedded builds the plugin for the host platform and requires its `manifest` output to equal the identity of plugin.json.
func checkEmbedded(pluginDir string) error {
	raw, err := os.ReadFile(filepath.Join(pluginDir, "plugin.json"))
	if err != nil {
		return err
	}
	m, err := manifest.DecodeSource(raw)
	if err != nil {
		return err
	}
	want, err := m.IdentityJSON()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "trinetra-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, manifest.BinaryName(m.ID))
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = pluginDir
	build.Env = append(os.Environ(), "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("embedded manifest: building %s: %v: %s", pluginDir, err, bytes.TrimSpace(out))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, bin, "manifest")
	run.Env = []string{}
	var stdout bytes.Buffer
	run.Stdout = &stdout
	if err := run.Run(); err != nil {
		return fmt.Errorf("embedded manifest: running `manifest`: %w", err)
	}
	if got := bytes.TrimSpace(stdout.Bytes()); !bytes.Equal(got, want) {
		return fmt.Errorf("embedded manifest differs from plugin.json (embed the same file with //go:embed plugin.json)")
	}
	return nil
}
