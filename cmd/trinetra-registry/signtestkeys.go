//go:build trinetra_testkeys

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/internal/update/updatetest"
)

// init registers sign-testkeys, which exists only in a trinetra_testkeys build: it signs
// plugin.json with the deterministic CI and maintainer test keys.
func init() { commands["sign-testkeys"] = cmdSignTestkeys }

func cmdSignTestkeys(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("sign-testkeys", stderr)
	dir := fs.String("dir", "", "build directory holding plugin.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := need(fs, map[string]string{"dir": *dir}); err != nil {
		return err
	}
	mb, err := os.ReadFile(filepath.Join(*dir, "plugin.json"))
	if err != nil {
		return err
	}
	keys := update.ProductionKeys()
	for _, s := range []struct {
		seed    byte
		name    string
		trusted []update.PublicKey
	}{
		{1, plugin.ManifestCISigName, keys.CI},
		{2, plugin.ManifestMaintSigName, keys.Maint},
	} {
		signer := updatetest.NewTestSigner(s.seed)
		if !trusts(s.trusted, signer.Public()) {
			return fmt.Errorf("this build does not trust the test keys; refusing to sign")
		}
		path := filepath.Join(*dir, s.name)
		if err := os.WriteFile(path, signer.Sign(plugin.ManifestSigPrefix, mb), 0o644); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "wrote", path)
	}
	return nil
}

func trusts(set []update.PublicKey, k []byte) bool {
	for _, p := range set {
		if bytes.Equal(p, k) {
			return true
		}
	}
	return false
}
