package plugincheck

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SDKRequire returns the SDK version the go.mod text requires; exclude, replace and comment lines never count.
func SDKRequire(gomod []byte) (string, error) {
	found, verb := "", ""
	n := 0
	for _, line := range strings.Split(string(gomod), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if verb != "" {
			if f[0] == ")" {
				verb = ""
				continue
			}
			if verb == "require" && len(f) >= 2 && f[0] == sdkModule {
				found, n = f[1], n+1
			}
			continue
		}
		switch {
		case len(f) == 2 && f[1] == "(":
			verb = f[0]
		case f[0] == "require" && len(f) >= 3 && f[1] == sdkModule:
			found, n = f[2], n+1
		}
	}
	switch {
	case n == 0:
		return "", errors.New("go.mod does not require the SDK")
	case n > 1:
		return "", errors.New("go.mod requires the SDK more than once")
	case !sdkVersionRe.MatchString(found):
		return "", fmt.Errorf("SDK version %q must be a tagged vX.Y.Z", found)
	}
	return found, nil
}

// WriteFileAtomic replaces path with data through a temporary file; path must be absent or a regular file.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, perm)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}
