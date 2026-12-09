// Command trinetra-registry signs and assembles the Trinetra plugin registry.
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/registry"
	"github.com/InfoDiveLabs/trinetra/internal/registry/regtool"
	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
)

const usage = `usage: trinetra-registry <command> [flags]

commands:
  keygen   -out <file>
  hash     -dir <build> -manifest plugin.json
  package  -dir <build> -os <os> -arch <arch> -out <tgz> [-unsigned]
  sign     -key <file> -kind manifest|index|capabilities -in <f> -out <f.sig>
  index    -packages <dir> -base-url <url> -serial <n> -lifetime 21d [-prev <index.json>] [-revoked <revoked.json>] -out index.json
  catalog  -dir <capabilities> -plugins <plugins> -serial <n> -index-serial <n> -lifetime 720h -out capabilities.json
  verify   -pubkey <b64> -kind manifest|index|capabilities -in <f> -sig <f.sig>
  check    -dir <plugin dir> [-catalog <capabilities> -plugins <plugins>]
  source-digest -dir <plugin dir> -gomod <go.mod>
  bump-check -base <dir> -head <dir> [-ids]

A registry package needs plugin.json.ci.sig (sign -kind manifest with the release CI key) and
plugin.json.maint.sig (trinetra-release plugin-cosign); the index and capabilities.json are signed with the release pointer key.`

var commands = map[string]func(args []string, stdout, stderr io.Writer) error{
	"keygen":        cmdKeygen,
	"hash":          cmdHash,
	"package":       cmdPackage,
	"sign":          cmdSign,
	"index":         cmdIndex,
	"catalog":       cmdCatalog,
	"verify":        cmdVerify,
	"check":         cmdCheck,
	"source-digest": cmdSourceDigest,
	"bump-check":    cmdBumpCheck,
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "trinetra-registry: unknown command %q\n%s\n", args[0], usage)
		return 2
	}
	if err := cmd(args[1:], stdout, stderr); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintf(stderr, "trinetra-registry %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func need(fs *flag.FlagSet, vals map[string]string) error {
	for name, v := range vals {
		if v == "" {
			return fmt.Errorf("-%s is required", name)
		}
	}
	return nil
}

func cmdSourceDigest(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("source-digest", stderr)
	dir := fs.String("dir", "", "plugin source directory")
	gomod := fs.String("gomod", "", "go.mod providing the Go version")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"dir": *dir, "gomod": *gomod}); err != nil {
		return err
	}
	gv, err := regtool.GoVersion(*gomod)
	if err != nil {
		return err
	}
	sum, err := regtool.SourceDigest(*dir, gv)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, sum)
	return nil
}

func cmdBumpCheck(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("bump-check", stderr)
	base := fs.String("base", "", "root holding go.mod and plugins/ at the base version")
	head := fs.String("head", "", "root holding go.mod and plugins/ to check")
	ids := fs.Bool("ids", false, "print only the plugin ids")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"base": *base, "head": *head}); err != nil {
		return err
	}
	findings, err := regtool.BumpCheck(*base, *head)
	if err != nil {
		return err
	}
	for _, f := range findings {
		switch {
		case *ids:
			fmt.Fprintln(stdout, f.ID)
		case f.Reason == "downgrade":
			fmt.Fprintf(stdout, "%s: version %s is lower than %s; set the version above %s by hand\n", f.ID, f.HeadVersion, f.BaseVersion, f.BaseVersion)
		case f.Reason == "toolchain":
			fmt.Fprintf(stdout, "%s: Go toolchain changed since %s but the version is still %s; run scripts/bump-plugins.sh %s\n", f.ID, f.BaseVersion, f.HeadVersion, f.ID)
		default:
			fmt.Fprintf(stdout, "%s: source changed since %s but the version is still %s; run scripts/bump-plugins.sh %s\n", f.ID, f.BaseVersion, f.HeadVersion, f.ID)
		}
	}
	if len(findings) > 0 {
		return fmt.Errorf("%d plugin(s) need a version bump", len(findings))
	}
	return nil
}

func cmdKeygen(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("keygen", stderr)
	out := fs.String("out", "", "file to write the private seed to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"out": *out}); err != nil {
		return err
	}
	pub, err := regtool.Keygen(*out)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "public: %s\nfingerprint: %s\n", base64.StdEncoding.EncodeToString(pub), regtool.Fingerprint(pub))
	return nil
}

func cmdHash(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("hash", stderr)
	dir := fs.String("dir", "", "build directory containing bin/<os>-<arch>/")
	manifest := fs.String("manifest", "plugin.json", "manifest to rewrite (relative to -dir if present there)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"dir": *dir}); err != nil {
		return err
	}
	m, err := pack.FillHashes(*dir, *manifest)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s %s: %d binaries\n", m.ID, m.Version, len(m.Binaries))
	return nil
}

func cmdPackage(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("package", stderr)
	dir := fs.String("dir", "", "build directory")
	goos := fs.String("os", "", "target os")
	goarch := fs.String("arch", "", "target arch")
	out := fs.String("out", "", "tar.gz to write")
	unsigned := fs.Bool("unsigned", false, "package without plugin.json.sig, for sharing outside the registry (installs as unverified)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"dir": *dir, "os": *goos, "arch": *goarch, "out": *out}); err != nil {
		return err
	}
	packFn := regtool.Package
	if *unsigned {
		packFn = regtool.PackageUnsigned
	}
	sum, size, err := packFn(*dir, *goos, *goarch, *out)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s %d\n", sum, size)
	return nil
}

func cmdSign(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("sign", stderr)
	key := fs.String("key", "", "private seed file")
	kind := fs.String("kind", "", "manifest, index or capabilities")
	in := fs.String("in", "", "file to sign")
	out := fs.String("out", "", "signature file to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"key": *key, "kind": *kind, "in": *in, "out": *out}); err != nil {
		return err
	}
	return regtool.SignFile(*key, *kind, *in, *out)
}

func cmdIndex(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("index", stderr)
	pkgs := fs.String("packages", "", "directory of package .tgz files")
	base := fs.String("base-url", "", "https URL prefix for packages; {id} and {version} are substituted")
	serial := fs.Int64("serial", 0, "index serial (must exceed the previous index's)")
	life := fs.String("lifetime", "21d", "index lifetime")
	prev := fs.String("prev", "", "previous index.json to merge into")
	revoked := fs.String("revoked", "", "revoked.json")
	out := fs.String("out", "", "index.json to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"out": *out}); err != nil {
		return err
	}
	if *serial <= 0 {
		return fmt.Errorf("-serial is required")
	}
	if *pkgs != "" && *base == "" {
		return fmt.Errorf("-base-url is required with -packages")
	}
	lifetime, err := regtool.ParseLifetime(*life)
	if err != nil {
		return err
	}
	o := regtool.IndexOptions{PackagesDir: *pkgs, BaseURL: *base, Serial: *serial, Lifetime: lifetime, Now: time.Now(), Keys: registry.Keys()}
	if *prev != "" {
		b, err := os.ReadFile(*prev)
		if err != nil {
			return err
		}
		p, err := registry.DecodeIndex(b)
		if err != nil {
			return err
		}
		o.Prev = &p
	}
	if *revoked != "" {
		b, err := os.ReadFile(*revoked)
		if err != nil {
			return err
		}
		var r []plugin.Revocation
		if err := json.Unmarshal(b, &r); err != nil {
			return fmt.Errorf("%s: %w", *revoked, err)
		}
		if r == nil {
			r = []plugin.Revocation{}
		}
		o.Revoked = r
	}
	ix, raw, err := regtool.BuildIndex(o)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, raw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "serial %d: %d plugins, expires %s\n", ix.Serial, len(ix.Plugins), ix.Expires)
	return nil
}

func cmdCatalog(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("catalog", stderr)
	dir := fs.String("dir", "", "capabilities source directory")
	plugins := fs.String("plugins", "", "plugins source directory")
	serial := fs.Int64("serial", 0, "catalog serial (must exceed the previous catalog's)")
	indexSerial := fs.Int64("index-serial", 0, "serial of the index this catalog is built against")
	life := fs.String("lifetime", "720h", "catalog lifetime")
	out := fs.String("out", "", "capabilities.json to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"dir": *dir, "plugins": *plugins, "out": *out}); err != nil {
		return err
	}
	if *serial <= 0 {
		return fmt.Errorf("-serial is required")
	}
	if *indexSerial <= 0 {
		return fmt.Errorf("-index-serial is required: the serial of the index this catalog is built against")
	}
	lifetime, err := regtool.ParseLifetime(*life)
	if err != nil {
		return err
	}
	c, raw, err := regtool.BuildCatalog(regtool.CatalogOptions{Dir: *dir, PluginsDir: *plugins, Serial: *serial,
		IndexSerial: *indexSerial, Lifetime: lifetime, Now: time.Now()})
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, raw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "serial %d: %d capabilities, expires %s\n", c.Serial, len(c.Capabilities), c.Expires)
	return nil
}

func cmdVerify(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("verify", stderr)
	pub := fs.String("pubkey", "", "base64 public key")
	kind := fs.String("kind", "", "manifest, index or capabilities")
	in := fs.String("in", "", "signed file")
	sig := fs.String("sig", "", "signature file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"pubkey": *pub, "kind": *kind, "in": *in, "sig": *sig}); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(*pub))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return fmt.Errorf("-pubkey is not a base64 ed25519 public key")
	}
	if err := regtool.VerifyFile(raw, *kind, *in, *sig); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "ok")
	return nil
}

func cmdCheck(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("check", stderr)
	dir := fs.String("dir", "", "plugin source directory")
	catDir := fs.String("catalog", "", "capabilities source directory to check the plugin's capabilities against")
	plugins := fs.String("plugins", "", "plugin source directories, for the catalog's providers")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"dir": *dir}); err != nil {
		return err
	}
	var cat capability.Catalog
	if *catDir != "" {
		c, err := capability.DirCatalog(*catDir, *plugins)
		if err != nil {
			return err
		}
		cat = c
	}
	if err := regtool.CheckWith(*dir, cat); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "ok")
	return nil
}
