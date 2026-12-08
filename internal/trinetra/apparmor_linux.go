//go:build linux

package trinetra

import (
	"fmt"
	"os"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/update"
)

var (
	apparmorSecurityDir  = "/sys/kernel/security/apparmor"
	apparmorRestrictPath = "/proc/sys/kernel/apparmor_restrict_unprivileged_userns"
	apparmorProfilePath  = "/etc/apparmor.d/trinetra"
)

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

// installAppArmor installs and loads the user-namespace profile for exe, only on a host whose AppArmor restricts unprivileged user namespaces.
func installAppArmor(x Exec, exe string) error {
	if _, err := os.Stat(apparmorSecurityDir); err != nil {
		return nil
	}
	if b, err := os.ReadFile(apparmorRestrictPath); err != nil || strings.TrimSpace(string(b)) != "1" {
		return nil
	}
	if !safeProfilePath(exe) {
		return fmt.Errorf("apparmor: %q cannot be written into a profile", exe)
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
