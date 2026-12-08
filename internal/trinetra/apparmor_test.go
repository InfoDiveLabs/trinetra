//go:build linux

package trinetra

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApparmorProfileRender(t *testing.T) {
	want := "abi <abi/4.0>,\ninclude <tunables/global>\n\nprofile trinetra /usr/local/bin/trinetra flags=(unconfined) {\n  userns,\n\n  include if exists <local/trinetra>\n}\n"
	if got := apparmorProfile("/usr/local/bin/trinetra"); got != want {
		t.Fatalf("got %q", got)
	}
}

type aaHost struct {
	sec, restrict, profile string
	x                      *outExec
}

func newAAHost(t *testing.T, restrictVal string, securityFS bool) *aaHost {
	t.Helper()
	dir := t.TempDir()
	h := &aaHost{sec: filepath.Join(dir, "apparmor"), restrict: filepath.Join(dir, "restrict"), profile: filepath.Join(dir, "d", "trinetra")}
	if securityFS {
		if err := os.Mkdir(h.sec, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if restrictVal != "" {
		if err := os.WriteFile(h.restrict, []byte(restrictVal), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Dir(h.profile), 0o755); err != nil {
		t.Fatal(err)
	}
	pa, pr, pp := apparmorSecurityDir, apparmorRestrictPath, apparmorProfilePath
	t.Cleanup(func() { apparmorSecurityDir, apparmorRestrictPath, apparmorProfilePath = pa, pr, pp })
	apparmorSecurityDir, apparmorRestrictPath, apparmorProfilePath = h.sec, h.restrict, h.profile
	h.x = &outExec{run: func([]string) ([]byte, error) { return nil, nil }}
	return h
}

func TestInstallAppArmorSkipsWhenNotRestricted(t *testing.T) {
	for name, h := range map[string]*aaHost{
		"no apparmor":  newAAHost(t, "1\n", false),
		"unrestricted": newAAHost(t, "0\n", true),
		"no sysctl":    newAAHost(t, "", true),
	} {
		if err := installAppArmor(h.x, "/usr/local/bin/trinetra"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(h.x.calls) != 0 {
			t.Fatalf("%s: ran %v", name, h.x.calls)
		}
		if _, err := os.Stat(h.profile); err == nil {
			t.Fatalf("%s: wrote a profile", name)
		}
	}
}

func TestInstallAppArmorWritesAndLoadsProfile(t *testing.T) {
	h := newAAHost(t, "1\n", true)
	if err := installAppArmor(h.x, "/usr/local/bin/trinetra"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(h.profile)
	if err != nil || string(b) != apparmorProfile("/usr/local/bin/trinetra") {
		t.Fatalf("%q %v", b, err)
	}
	if len(h.x.calls) != 1 || strings.Join(h.x.calls[0], " ") != "apparmor_parser -r "+h.profile {
		t.Fatalf("calls %v", h.x.calls)
	}
}

func TestInstallAppArmorRejectsUnsafeExePath(t *testing.T) {
	h := newAAHost(t, "1\n", true)
	for _, exe := range []string{"relative/trinetra", "/opt/my dir/trinetra", "/opt/t\n  /** rwix,\n}", "/opt/t{a,b}", "/opt/t\"x", ""} {
		if err := installAppArmor(h.x, exe); err == nil {
			t.Errorf("accepted %q", exe)
		}
	}
	if len(h.x.calls) != 0 {
		t.Fatalf("ran %v", h.x.calls)
	}
	if _, err := os.Stat(h.profile); err == nil {
		t.Fatal("wrote a profile")
	}
}

func TestRemoveAppArmorUnloadsAndDeletes(t *testing.T) {
	h := newAAHost(t, "1\n", true)
	if err := os.WriteFile(h.profile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	removeAppArmor(h.x)
	if _, err := os.Stat(h.profile); err == nil {
		t.Fatal("profile left behind")
	}
	if len(h.x.calls) != 1 || strings.Join(h.x.calls[0], " ") != "apparmor_parser -R "+h.profile {
		t.Fatalf("calls %v", h.x.calls)
	}
	h.x.calls = nil
	removeAppArmor(h.x)
	if len(h.x.calls) != 0 {
		t.Fatalf("ran with no profile: %v", h.x.calls)
	}
}
