package plugincheck

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// SDKRequire returns the SDK version a canonically formatted go.mod requires; text it cannot read exactly is an error.
func SDKRequire(gomod []byte) (string, error) {
	found, verb := "", ""
	n := 0
	for i, line := range strings.Split(string(gomod), "\n") {
		if j := strings.Index(line, "//"); j >= 0 {
			line = line[:j]
		}
		f := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' || r == '\r' })
		if len(f) == 0 {
			continue
		}
		if verb != "" && len(f) == 1 && f[0] == ")" {
			verb = ""
			continue
		}
		if verb == "" && len(f) == 2 && f[1] == "(" {
			switch f[0] {
			case "require", "exclude", "replace", "retract", "godebug", "tool", "ignore":
				verb = f[0]
				continue
			}
		}
		for _, w := range f {
			if w == "(" || w == ")" || strings.HasPrefix(w, `"`) || strings.HasPrefix(w, "`") || strings.IndexFunc(w, unicode.IsSpace) >= 0 {
				return "", fmt.Errorf("go.mod line %d is not in a form SDKRequire reads", i+1)
			}
		}
		mod, rest, dir := f[0], f[1:], verb
		if verb == "" {
			if len(f) < 2 {
				continue
			}
			mod, rest, dir = f[1], f[2:], f[0]
		}
		if mod != sdkModule {
			continue
		}
		switch dir {
		case "replace":
			return "", fmt.Errorf("go.mod line %d replaces the SDK", i+1)
		case "require":
			if len(rest) != 1 {
				return "", fmt.Errorf("go.mod line %d requires the SDK in a form SDKRequire does not read", i+1)
			}
			found, n = rest[0], n+1
		}
	}
	switch {
	case verb != "":
		return "", fmt.Errorf("go.mod ends inside a %s block", verb)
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
