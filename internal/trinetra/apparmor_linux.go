//go:build linux

package trinetra

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/internal/update"
)

var (
	apparmorSecurityDir  = "/sys/kernel/security/apparmor"
	apparmorRestrictPath = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"
	apparmorProfilePath  = "/etc/apparmor.d/trinetra"
	apparmorTrustStop    = "/"
	attachedPathRe       = regexp.MustCompile(`(?m)^profile trinetra (\S+) flags=`)
)

// apparmorRestrictsUserNS reports whether this host's AppArmor blocks unprivileged user namespaces.
var apparmorRestrictsUserNS = func() bool {
	if _, err := os.Stat(apparmorSecurityDir); err != nil {
		return false
	}
	b, err := os.ReadFile(apparmorRestrictPath)
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

// checkTrustedExe requires exe to be a root-owned regular file, and every directory above it root-owned, none writable by group or others, so no unprivileged user can swap the binary the profile unconfines.
func checkTrustedExe(exe string) error {
	fi, err := os.Lstat(exe)
	if err != nil {
		return fmt.Errorf("apparmor: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("apparmor: %s is not a regular file", exe)
	}
	for p := exe; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return fmt.Errorf("apparmor: %w", err)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 || (p != exe && !fi.IsDir()) {
			return fmt.Errorf("apparmor: refusing %s: %s must be a root-owned path not writable by group or others", exe, p)
		}
		if p == apparmorTrustStop || p == "/" {
			return nil
		}
	}
}

// apparmorProfile renders the profile that lets the trinetra binary at exe create user namespaces on hosts that restrict them.
func apparmorProfile(exe string) string {
	return "abi <abi/4.0>,\ninclude <tunables/global>\n\nprofile trinetra " + exe + " flags=(unconfined) {\n  userns,\n\n  include if exists <local/trinetra>\n}\n"
}

func safeProfilePath(exe string) bool {
	if !strings.HasPrefix(exe, "/") || strings.Contains(exe, "//") {
		return false
	}
	for _, c := range exe {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '/', c == '_', c == '.', c == '-', c == '+':
		default:
			return false
		}
	}
	return true
}

// installAppArmor installs and loads the user-namespace profile for exe, only on a host whose AppArmor restricts unprivileged user namespaces. It refuses an exe that unprivileged users can modify, and an existing profile attached to another path unless force is set.
func installAppArmor(x Exec, exe string, force bool) error {
	if _, err := os.Stat(apparmorSecurityDir); err != nil {
		return nil
	}
	if b, err := os.ReadFile(apparmorRestrictPath); err != nil || strings.TrimSpace(string(b)) != "1" {
		return nil
	}
	if !safeProfilePath(exe) {
		return fmt.Errorf("apparmor: %q cannot be written into a profile", exe)
	}
	if err := checkTrustedExe(exe); err != nil {
		return err
	}
	if old, err := os.ReadFile(apparmorProfilePath); err == nil && !force {
		if m := attachedPathRe.FindSubmatch(old); m == nil || string(m[1]) != exe {
			return fmt.Errorf("apparmor: %s is already attached to another path; rerun with --force to replace it with %s", apparmorProfilePath, exe)
		}
	}
	if err := update.WriteFileAtomic(apparmorProfilePath, []byte(apparmorProfile(exe)), 0o644); err != nil {
		return fmt.Errorf("apparmor: write profile: %w", err)
	}
	if out, err := x.Run("apparmor_parser", "-r", apparmorProfilePath); err != nil {
		return fmt.Errorf("apparmor_parser -r: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// removeAppArmor unloads and deletes the profile installAppArmor wrote.
func removeAppArmor(x Exec) {
	if _, err := os.Stat(apparmorProfilePath); err != nil {
		return
	}
	_, _ = x.Run("apparmor_parser", "-R", apparmorProfilePath)
	_ = os.Remove(apparmorProfilePath)
}
