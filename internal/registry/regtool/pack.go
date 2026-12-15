package regtool

import (
	"errors"
	"fmt"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/pack"
)

// Package writes a deterministic tar.gz of one platform's plugin package and returns its sha256 and size.
func Package(buildDir, goos, goarch, out string) (string, int64, error) {
	sum, size, err := pack.Write(buildDir, goos, goarch, out, []string{plugin.ManifestCISigName, plugin.ManifestMaintSigName})
	var ee *pack.ExtraError
	if errors.As(err, &ee) {
		return "", 0, fmt.Errorf("regtool: a registry package needs CI and maintainer signatures (use -unsigned to share outside the registry): %w", ee.Err)
	}
	return sum, size, err
}

// PackageUnsigned is Package without a manifest signature; hosts install the result as unverified.
func PackageUnsigned(buildDir, goos, goarch, out string) (string, int64, error) {
	return pack.Write(buildDir, goos, goarch, out, nil)
}
