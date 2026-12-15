package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const (
	kindRelease = "release"
	kindPlugin  = "plugin"

	defaultReleaseRepo = "InfoDiveLabs/trinetra"
	defaultPluginRepo  = "InfoDiveLabs/trinetra-plugins"

	maxBuildFileBytes = 1 << 20
)

type cosignOpts struct {
	target      string
	repo        string
	keyFile     string
	source      string
	testkeys    bool
	rebuild     bool
	pending     bool
	forceResign bool
	sweeps      *sweepQueue
}

type cosignTarget struct {
	kind    string
	id      string
	version string
	tag     string
}

func defaultRepo(kind string) string {
	if kind == kindPlugin {
		return defaultPluginRepo
	}
	return defaultReleaseRepo
}

// parseCosign parses cosign's arguments; the target and flags may come in any order.
func parseCosign(args []string) (cosignOpts, error) {
	var o cosignOpts
	rebuild, source, args, err := splitRebuildFlags(args)
	if err != nil {
		return o, err
	}
	o.rebuild, o.source = rebuild, source
	value := func(i *int, a string) (string, error) {
		*i++
		if *i >= len(args) {
			return "", fmt.Errorf("cosign: %s requires a value", a)
		}
		return args[*i], nil
	}
	var positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--testkeys" || a == "-testkeys":
			o.testkeys = true
		case a == "--pending" || a == "-pending":
			o.pending = true
		case a == "--force-resign" || a == "-force-resign":
			o.forceResign = true
		case a == "--repo" || a == "-repo":
			if o.repo, err = value(&i, a); err != nil {
				return o, err
			}
		case strings.HasPrefix(a, "--repo="):
			o.repo = strings.TrimPrefix(a, "--repo=")
		case strings.HasPrefix(a, "-repo="):
			o.repo = strings.TrimPrefix(a, "-repo=")
		case a == "--key" || a == "-key":
			if o.keyFile, err = value(&i, a); err != nil {
				return o, err
			}
		case strings.HasPrefix(a, "--key="):
			o.keyFile = strings.TrimPrefix(a, "--key=")
		case strings.HasPrefix(a, "-key="):
			o.keyFile = strings.TrimPrefix(a, "-key=")
		case strings.HasPrefix(a, "-") && a != "-":
			return o, fmt.Errorf("cosign: unknown flag %q", a)
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) > 1 {
		return o, errors.New("cosign: expected at most one target, e.g. v1.2.3 or uptime-v0.1.0")
	}
	if len(positional) == 1 {
		o.target = positional[0]
	}
	if o.pending && (o.target != "" || o.rebuild || o.forceResign) {
		return o, errors.New("cosign: --pending only lists; it takes no target and no signing flags")
	}
	if o.testkeys && o.repo == "" {
		return o, errors.New("cosign: --testkeys requires an explicit --repo (a test repository, never the real one by default)")
	}
	return o, nil
}

// classifyTarget decides whether t names a release (vX.Y.Z[-pre]) or a registry plugin
// (<id>-vX.Y.Z or <id>@X.Y.Z).
func classifyTarget(t string) (cosignTarget, error) {
	bad := fmt.Errorf("cosign: %q is neither a release (vX.Y.Z) nor a plugin (<id>-vX.Y.Z or <id>@X.Y.Z)", t)
	if _, err := update.ParseVersion(t); err == nil {
		return cosignTarget{kind: kindRelease, version: strings.TrimPrefix(t, "v"), tag: t}, nil
	}
	plug := func(id, ver string) (cosignTarget, error) {
		if !manifest.IDPattern.MatchString(id) || strings.HasPrefix(ver, "v") {
			return cosignTarget{}, bad
		}
		if _, err := update.ParseVersion(ver); err != nil {
			return cosignTarget{}, bad
		}
		return cosignTarget{kind: kindPlugin, id: id, version: ver, tag: id + "-v" + ver}, nil
	}
	if id, ver, ok := strings.Cut(t, "@"); ok {
		return plug(id, ver)
	}
	for i := 0; i+2 < len(t); i++ {
		if t[i:i+2] == "-v" {
			if tg, err := plug(t[:i], t[i+2:]); err == nil {
				return tg, nil
			}
		}
	}
	return cosignTarget{}, bad
}

// keySession decrypts the maintainer key at most once and zeroes it on close.
type keySession struct {
	loader func() (ed25519.PrivateKey, error)
	key    ed25519.PrivateKey
}

func newKeySession(loader func() (ed25519.PrivateKey, error)) *keySession {
	return &keySession{loader: loader}
}

func (s *keySession) load() (ed25519.PrivateKey, error) {
	if s.key != nil {
		return s.key, nil
	}
	k, err := s.loader()
	if err != nil {
		return nil, err
	}
	s.key = k
	return k, nil
}

func (s *keySession) close() {
	for i := range s.key {
		s.key[i] = 0
	}
	s.key = nil
}

type releaseView struct {
	IsDraft bool   `json:"isDraft"`
	Body    string `json:"body"`
	Assets  []struct {
		Name string `json:"name"`
	} `json:"assets"`
}

func (v releaseView) has(name string) bool {
	for _, a := range v.Assets {
		if a.Name == name {
			return true
		}
	}
	return false
}

// cosignPlugin co-signs a registry plugin draft: it downloads the CI-signed build, shows
// what is being signed, signs plugin.json, uploads the signature and starts release.yml.
func cosignPlugin(o cosignOpts, tg cosignTarget, prod update.KeySet, sess *keySession, out io.Writer) error {
	if o.sweeps == nil {
		return errors.New("cosign: internal error: no dispatch queue")
	}
	raw, err := ghOutput("release", "view", tg.tag, "--repo", o.repo, "--json", "isDraft,assets,body")
	if err != nil {
		return fmt.Errorf("cosign: look up %s in %s: %w", tg.tag, o.repo, err)
	}
	var view releaseView
	if err := json.Unmarshal(raw, &view); err != nil {
		return fmt.Errorf("cosign: read release %s: %w", tg.tag, err)
	}
	if !view.IsDraft {
		return fmt.Errorf("cosign: %s in %s is not a draft; refusing", tg.tag, o.repo)
	}
	asset := tg.id + "-" + tg.version + "-build.tgz"
	if !view.has(asset) {
		return fmt.Errorf("cosign: %s has no %s asset", tg.tag, asset)
	}
	if view.has(plugin.ManifestMaintSigName) && !o.forceResign {
		return fmt.Errorf("cosign: %s already has a maintainer signature (%s); pass --force-resign to replace it", tg.tag, plugin.ManifestMaintSigName)
	}

	tmp, err := os.MkdirTemp("", "trinetra-cosign-plugin-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	dl := filepath.Join(tmp, "dl")
	build := filepath.Join(tmp, "build")
	for _, d := range []string{dl, build} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := ghRun("release", "download", tg.tag, "--repo", o.repo, "--pattern", asset, "--dir", dl); err != nil {
		return fmt.Errorf("cosign: download: %w", err)
	}
	if err := extractBuild(filepath.Join(dl, asset), build); err != nil {
		return fmt.Errorf("cosign: %w", err)
	}
	mb, err := os.ReadFile(filepath.Join(build, "plugin.json"))
	if err != nil {
		return fmt.Errorf("cosign: %w", err)
	}
	m, err := manifest.Decode(mb)
	if err != nil {
		return fmt.Errorf("cosign: %w", err)
	}
	if m.ID != tg.id || m.Version != tg.version {
		return fmt.Errorf("cosign: the draft's plugin.json is %s %s, which does not match target %s", m.ID, m.Version, tg.tag)
	}

	line, biRaw, bi, unreadable := buildInfoLine(o, tg, view, dl)
	fmt.Fprintf(out, "%s\n", line)
	status, mismatch := trailerCheck(view.Body, biRaw)
	var warns []string
	if mismatch {
		warns = append(warns, "build-info.json is not the file the release notes name")
	}
	switch {
	case unreadable:
		if !mismatch {
			status = "build-info unreadable"
		}
		warns = append(warns, "build-info.json could not be read or is not schema 2")
	case biRaw != nil && (bi.ID != tg.id || bi.Version != tg.version):
		warns = append(warns, fmt.Sprintf("build-info.json names %s@%s, not %s@%s",
			ciOr(bi.ID, "absent"), ciOr(bi.Version, "absent"), tg.id, tg.version))
	}
	mismatch = len(warns) > 0
	fmt.Fprintln(out, status)
	for _, w := range warns {
		fmt.Fprintf(out, "warning: %s; type %s@%s only if you know why\n", w, tg.id, tg.version)
	}
	if interruptedNow() {
		return errInterrupted
	}
	confirm := func(want string) error { return requireConfirmation(want, mismatch) }
	if err := pluginCosign(build, prod, out, confirm, sess.load); err != nil {
		return err
	}
	if interruptedNow() {
		return errInterrupted
	}
	sig := filepath.Join(build, plugin.ManifestMaintSigName)
	if err := ghRun("release", "upload", tg.tag, sig, "-R", o.repo, "--clobber"); err != nil {
		return fmt.Errorf("cosign: upload: %w", err)
	}
	o.sweeps.add(o.repo, tg.tag)
	fmt.Fprintf(out, "co-signed %s; release.yml starts once all signatures are uploaded\n", tg.tag)
	return nil
}

const buildInfoLabel = "built from (reported by CI, unsigned): "

type buildInfo struct {
	Schema  int
	SDK     string
	Origin  string
	Ref     string
	Commit  string
	Go      string
	ID      string
	Version string
}

var (
	errBuildInfoJSON      = errors.New("not valid JSON")
	errBuildInfoAmbiguous = errors.New("ambiguous keys")
)

// decodeBuildInfo reads build-info.json by exact key; duplicate keys or case variants of a known key are ambiguous.
func decodeBuildInfo(b []byte) (buildInfo, error) {
	var bi buildInfo
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return bi, errBuildInfoJSON
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		t, err := dec.Token()
		k, ok := t.(string)
		if err != nil || !ok {
			return bi, errBuildInfoJSON
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return bi, errBuildInfoJSON
		}
		if _, dup := fields[k]; dup {
			return bi, errBuildInfoAmbiguous
		}
		fields[k] = v
	}
	if _, err := dec.Token(); err != nil {
		return bi, errBuildInfoJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return bi, errBuildInfoJSON
	}
	known := map[string]any{
		"schema": &bi.Schema, "sdk": &bi.SDK, "origin": &bi.Origin,
		"trinetra_ref": &bi.Ref, "trinetra_commit": &bi.Commit, "go": &bi.Go,
		"id": &bi.ID, "version": &bi.Version,
	}
	for k := range fields {
		for name := range known {
			if k != name && strings.EqualFold(k, name) {
				return bi, errBuildInfoAmbiguous
			}
		}
	}
	for name, dst := range known {
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, dst); err != nil {
				return bi, errBuildInfoJSON
			}
		}
	}
	return bi, nil
}

// ciOr is cleanCI(v), or absent when CI left v empty.
func ciOr(v, absent string) string {
	if v == "" {
		return absent
	}
	return cleanCI(v)
}

// cleanCI caps a CI-supplied value at 64 bytes, marking a cut with "...", and replaces anything outside [A-Za-z0-9._+-] with '?'.
func cleanCI(v string) string {
	cut := len(v) > 64
	if cut {
		v = v[:64]
	}
	b := []byte(v)
	for i, c := range b {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '+' || c == '-'
		if !ok {
			b[i] = '?'
		}
	}
	if cut {
		return string(b) + "..."
	}
	return string(b)
}

func originShown(v string) string {
	switch v {
	case "":
		return "absent"
	case "first-party", "community":
		return v
	}
	return "unrecognised"
}

// buildInfoLine describes the CI-reported build environment; it is unsigned and shown sanitised.
// raw is the downloaded file, nil when there is none to compare with the release trailer;
// unreadable is set when raw could not be decoded or its schema is not 2.
func buildInfoLine(o cosignOpts, tg cosignTarget, view releaseView, dl string) (line string, raw []byte, bi buildInfo, unreadable bool) {
	if !view.has("build-info.json") {
		return buildInfoLabel + "not recorded", nil, bi, false
	}
	if err := ghRun("release", "download", tg.tag, "--repo", o.repo, "--pattern", "build-info.json", "--dir", dl); err != nil {
		return buildInfoLabel + "unavailable (download failed)", nil, bi, false
	}
	f, err := os.Open(filepath.Join(dl, "build-info.json"))
	if err != nil {
		return buildInfoLabel + "unavailable (not downloaded)", nil, bi, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBuildFileBytes+1))
	if err != nil || len(b) > maxBuildFileBytes {
		return buildInfoLabel + "unavailable (unreadable or too large)", nil, bi, false
	}
	bi, err = decodeBuildInfo(b)
	if err != nil {
		return buildInfoLabel + "unavailable (" + err.Error() + ")", b, bi, true
	}
	switch bi.Schema {
	case 0, 1:
	case 2:
		return fmt.Sprintf("%ssdk %s, %s, origin %s; signing tool trinetra %s (%s)", buildInfoLabel,
			ciOr(bi.SDK, "absent"), ciOr(bi.Go, "go absent"), originShown(bi.Origin), ciOr(bi.Ref, "absent"), ciOr(bi.Commit, "commit absent")), b, bi, false
	default:
		return fmt.Sprintf("%sunavailable (unsupported schema %d)", buildInfoLabel, bi.Schema), b, bi, true
	}
	if bi.Ref == "" || bi.Commit == "" {
		return buildInfoLabel + "not recorded (fields missing)", b, bi, true
	}
	line = fmt.Sprintf("%strinetra %s (%s)", buildInfoLabel, cleanCI(bi.Ref), cleanCI(bi.Commit))
	if bi.Go != "" {
		line += ", " + cleanCI(bi.Go)
	}
	return line + " (schema 1: no sdk or origin recorded)", b, bi, true
}

// trailerCheck compares raw with the single "trinetra-build: <sha256>" line of the release body;
// raw is nil when no build-info.json could be read; every outcome but a match is a mismatch.
func trailerCheck(body string, raw []byte) (status string, mismatch bool) {
	var trailers []string
	for _, l := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimRight(l, "\r"), "trinetra-build: "); ok {
			trailers = append(trailers, strings.TrimSpace(v))
		}
	}
	switch {
	case len(trailers) == 0 && raw == nil:
		return "no build-info and no trailer", true
	case len(trailers) == 0:
		return "no trailer", true
	case raw == nil || len(trailers) > 1:
		return "build-info DOES NOT MATCH trailer", true
	}
	sum := sha256.Sum256(raw)
	if trailers[0] == hex.EncodeToString(sum[:]) {
		return "build-info matches trailer", false
	}
	return "build-info DOES NOT MATCH trailer", true
}

// extractBuild unpacks plugin.json and its CI signature from the build tarball into dir;
// every other entry is ignored.
func extractBuild(tgz, dir string) error {
	f, err := os.Open(tgz)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("build archive: %w", err)
	}
	tr := tar.NewReader(gz)
	want := map[string]bool{"plugin.json": true, plugin.ManifestCISigName: true}
	got := map[string]bool{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("build archive: %w", err)
		}
		name := path.Clean(h.Name)
		if h.Typeflag != tar.TypeReg || !want[name] {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, maxBuildFileBytes+1))
		if err != nil {
			return fmt.Errorf("build archive: %w", err)
		}
		if len(b) > maxBuildFileBytes {
			return fmt.Errorf("build archive: %s is larger than %d bytes", name, maxBuildFileBytes)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return err
		}
		got[name] = true
	}
	for n := range want {
		if !got[n] {
			return fmt.Errorf("build archive has no %s", n)
		}
	}
	return nil
}
