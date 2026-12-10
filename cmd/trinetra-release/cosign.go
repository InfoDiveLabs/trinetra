// cmd/trinetra-release/cosign.go
package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/update"
)

// cmdCosign implements: cosign [TARGET] [--key FILE] [--repo R] [--testkeys] [--rebuild [--source URL]]
// [--force-resign] [--pending]. TARGET is a release tag (vX.Y.Z) or a registry plugin
// (<id>-vX.Y.Z or <id>@X.Y.Z); with no TARGET it offers the pending drafts as a menu.
func cmdCosign(args []string) error {
	o, err := parseCosign(args)
	if err != nil {
		return err
	}
	if o.pending {
		return cmdCosignPending(o)
	}
	var tg cosignTarget
	if o.target != "" {
		if tg, err = classifyTarget(o.target); err != nil {
			return err
		}
		if tg.kind == kindPlugin && o.rebuild {
			return errors.New("cosign: --rebuild is release-only for now; the rebuild check does not cover plugins")
		}
	}
	if o.keyFile == "" {
		return errors.New("cosign: --key is required")
	}
	prod := update.ProductionKeys()
	if o.testkeys {
		if testKeySet == nil {
			return fmt.Errorf("cosign: %w", errTestKeysUnavailable)
		}
		prod = testKeySet()
	}
	sess := newKeySession(func() (ed25519.PrivateKey, error) {
		pass, err := readPassphrase("Maintainer key passphrase: ")
		if err != nil {
			return nil, err
		}
		priv, err := readEncryptedKey(o.keyFile, pass)
		if err != nil {
			return nil, fmt.Errorf("cosign: %w", err)
		}
		if err := checkMaintKeyTrusted(priv, prod, o.testkeys); err != nil {
			return nil, fmt.Errorf("cosign: %w", err)
		}
		return priv, nil
	})
	defer sess.close()
	if o.target == "" {
		return cosignInteractive(o, prod, sess, os.Stdout)
	}
	return cosignSingle(o, tg, prod, sess, os.Stdout)
}

// cosignSingle runs one target and starts the registry workflow for what it uploaded.
func cosignSingle(o cosignOpts, tg cosignTarget, prod update.KeySet, sess *keySession, out io.Writer) error {
	o.sweeps = &sweepQueue{}
	w, stop := watchInterrupt(out, make(chan os.Signal, 1))
	defer stop()
	err := cosignOne(o, tg, prod, sess, out)
	err = errors.Join(err, o.sweeps.flush(out))
	if w.interrupted() {
		err = errors.Join(err, errInterrupted)
	}
	return err
}

// cosignOne runs the flow for one resolved target.
func cosignOne(o cosignOpts, tg cosignTarget, prod update.KeySet, sess *keySession, out io.Writer) error {
	if o.repo == "" {
		o.repo = defaultRepo(tg.kind)
	}
	if tg.kind == kindPlugin {
		if o.rebuild {
			return errors.New("cosign: --rebuild is release-only for now; the rebuild check does not cover plugins")
		}
		return cosignPlugin(o, tg, prod, sess, out)
	}
	return cosignReleaseFn(o, tg.tag, prod, sess)
}

var cosignReleaseFn = cosignRelease

// cosignRelease co-signs a Trinetra release draft and publishes it.
func cosignRelease(o cosignOpts, version string, prod update.KeySet, sess *keySession) error {
	repo, rebuild, source := o.repo, o.rebuild, o.source
	tmp, err := os.MkdirTemp("", "trinetra-cosign-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := ghRun(
		"release", "download", version,
		"--repo", repo,
		"--pattern", "manifest.json",
		"--pattern", "manifest.ci.sig",
		"--dir", tmp,
	); err != nil {
		return fmt.Errorf("cosign: download: %w", err)
	}

	manifestBytes, err := os.ReadFile(filepath.Join(tmp, "manifest.json"))
	if err != nil {
		return err
	}
	ciSig, err := os.ReadFile(filepath.Join(tmp, "manifest.ci.sig"))
	if err != nil {
		return err
	}
	if err := update.VerifySignature(prod.CI, update.ReleasePrefix, manifestBytes, ciSig); err != nil {
		return fmt.Errorf("cosign: CI signature: %w", err)
	}
	m, err := update.DecodeManifest(manifestBytes)
	if err != nil {
		return fmt.Errorf("cosign: %w", err)
	}
	if err := checkManifestVersionMatchesTag(m.Version, version); err != nil {
		return fmt.Errorf("cosign: refusing to co-sign: %w", err)
	}

	fmt.Print(summarizeManifest(m))
	fmt.Print(keyReview(m.Keys, prod))

	if rebuild {
		if source == "" {
			source = defaultSource(repo)
		}
		if err := runRebuildCheck(os.Stdout, m, version, source); err != nil {
			return fmt.Errorf("cosign: %w", err)
		}
	}

	if err := requireInteractiveConfirmation(version); err != nil {
		return fmt.Errorf("cosign: %w", err)
	}

	if interruptedNow() {
		return errInterrupted
	}
	priv, err := sess.load()
	if err != nil {
		return err
	}

	maintSigPath := filepath.Join(tmp, "manifest.maint.sig")
	if err := os.WriteFile(maintSigPath, signWithPrefix(priv, update.ReleasePrefix, manifestBytes), 0o644); err != nil {
		return err
	}

	if interruptedNow() {
		return errInterrupted
	}
	if err := ghRun("release", "upload", version, maintSigPath, "--repo", repo); err != nil {
		return fmt.Errorf("cosign: upload: %w", err)
	}

	full := filepath.Join(tmp, "full")
	if err := os.MkdirAll(full, 0o755); err != nil {
		return err
	}
	if err := ghRun("release", "download", version, "--repo", repo, "--dir", full, "--clobber"); err != nil {
		return fmt.Errorf("cosign: post-sign download: %w", err)
	}
	if _, err := verifyDir(full, prod); err != nil {
		return fmt.Errorf("cosign: post-sign verify: %w", err)
	}

	if err := ghRun("release", "edit", version, "--repo", repo, "--draft=false"); err != nil {
		return fmt.Errorf("cosign: publish: %w", err)
	}
	fmt.Println("published", version)
	return nil
}

// ghRun shells out to gh with an explicit argument list; it never builds a
// shell command string.
var ghRun = func(args ...string) error {
	cmd := exec.Command("gh", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// ghOutput runs gh and returns its stdout.
var ghOutput = func(args ...string) ([]byte, error) {
	cmd := exec.Command("gh", args...)
	cmd.Stderr = os.Stderr
	return cmd.Output()
}

// checkManifestVersionMatchesTag refuses to co-sign a manifest whose version differs from
// the release tag it came from.
func checkManifestVersionMatchesTag(manifestVersion, tag string) error {
	mv, err := update.ParseVersion(manifestVersion)
	if err != nil {
		return fmt.Errorf("manifest version %q: %w", manifestVersion, err)
	}
	tv, err := update.ParseVersion(tag)
	if err != nil {
		return fmt.Errorf("tag %q: %w", tag, err)
	}
	if mv != tv {
		return fmt.Errorf("manifest version %s does not match tag %s", manifestVersion, tag)
	}
	return nil
}

// checkMaintKeyTrusted refuses to sign with a decrypted maintainer key that is not one of
// prod's trusted maintainer keys.
func checkMaintKeyTrusted(priv ed25519.PrivateKey, prod update.KeySet, testkeys bool) error {
	if testkeys {
		return nil
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return errors.New("decrypted key is not an ed25519 key")
	}
	for _, k := range prod.Maint {
		if pub.Equal(k) {
			return nil
		}
	}
	return errors.New("decrypted key's public half is not in ProductionKeys().Maint")
}

// diffManifestKeys reports any role whose manifest-declared keys (base64) differ from
// prod's compiled-in keys.
func diffManifestKeys(mk update.ManifestKeys, prod update.KeySet) []string {
	var out []string
	check := func(role string, manifestKeys []string, prodKeys []update.PublicKey) {
		prodB64 := make([]string, len(prodKeys))
		for i, k := range prodKeys {
			prodB64[i] = base64.StdEncoding.EncodeToString(k)
		}
		sort.Strings(prodB64)
		got := append([]string(nil), manifestKeys...)
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(prodB64, ",") {
			out = append(out, fmt.Sprintf("%s: manifest=%v tool=%v", role, manifestKeys, prodB64))
		}
	}
	check("ci", mk.CI, prod.CI)
	check("maint", mk.Maint, prod.Maint)
	check("pointer", mk.Pointer, prod.Pointer)
	return out
}

// keyReview is what cosign shows about manifest.keys: one quiet line when the key set the
// new binary compiles in equals this tool's trust anchor.
func keyReview(mk update.ManifestKeys, prod update.KeySet) string {
	diffs := diffManifestKeys(mk, prod)
	if len(diffs) == 0 {
		return "keys: unchanged (the new build trusts the same keys as this tool)\n"
	}
	var b strings.Builder
	b.WriteString("\n!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!\n")
	b.WriteString("KEY ROTATION: this release changes the keys hosts will trust.\n")
	b.WriteString("Co-sign only if you made this change deliberately.\n")
	for _, d := range diffs {
		b.WriteString("  " + d + "\n")
	}
	b.WriteString("!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!\n\n")
	return b.String()
}

// summarizeManifest formats the fields a maintainer must review before co-signing.
func summarizeManifest(m update.Manifest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "version: %s\n", m.Version)
	fmt.Fprintf(&b, "channel: %s\n", m.Channel)
	fmt.Fprintf(&b, "min_upgrade_from: %s\n", m.MinUpgradeFrom)
	fmt.Fprintf(&b, "published: %s\n", m.Published)
	for _, f := range m.Files {
		fmt.Fprintf(&b, "  %s %d %s\n", f.Name, f.Size, f.SHA256)
	}
	return b.String()
}

// openConfirmTTY opens the controlling terminal for the co-sign confirmation.
var openConfirmTTY = func() (io.ReadWriteCloser, error) {
	return openTTY()
}

// requireInteractiveConfirmation reads the co-sign confirmation from the controlling
// terminal so a pipe on stdin cannot satisfy it.
func requireInteractiveConfirmation(version string) error {
	return requireConfirmation(version, false)
}

// requireConfirmation is requireInteractiveConfirmation; typed demands the version itself
// and is never satisfied by TRINETRA_MAINT_PASSPHRASE_FILE.
func requireConfirmation(version string, typed bool) error {
	if os.Getenv("TRINETRA_MAINT_PASSPHRASE_FILE") != "" {
		if typed {
			return fmt.Errorf("%s needs a typed confirmation; refusing with TRINETRA_MAINT_PASSPHRASE_FILE set", version)
		}
		return nil
	}
	tty, err := openConfirmTTY()
	if err != nil {
		return errors.New("no terminal available to confirm the version; set TRINETRA_MAINT_PASSPHRASE_FILE for automation")
	}
	defer tty.Close()
	if typed {
		return confirmTyped(tty, tty, version)
	}
	return confirmVersion(tty, tty, version)
}

// errDeclined is returned when the operator does not confirm the co-sign.
var errDeclined = errors.New("co-sign not confirmed; aborting")

// confirmVersion asks the operator to confirm the co-sign of version; y, yes or the version itself confirms.
func confirmVersion(r io.Reader, w io.Writer, version string) error {
	return confirmAnswer(r, w, version, false)
}

// confirmTyped accepts only the version itself, typed exactly.
func confirmTyped(r io.Reader, w io.Writer, version string) error {
	return confirmAnswer(r, w, version, true)
}

func confirmAnswer(r io.Reader, w io.Writer, version string, typed bool) error {
	if typed {
		fmt.Fprintf(w, "Co-sign %s anyway? Type %s to confirm [N]: ", version, version)
	} else {
		fmt.Fprintf(w, "Co-sign %s? [y/N]: ", version)
	}
	line, err := readLine(r)
	if errors.Is(err, errInterrupted) {
		return err
	}
	if err != nil && err != io.EOF {
		return err
	}
	answer := strings.TrimSpace(line)
	if typed {
		if answer == version {
			return nil
		}
		return errDeclined
	}
	switch strings.ToLower(answer) {
	case "y", "yes", strings.ToLower(version):
		return nil
	}
	return errDeclined
}
