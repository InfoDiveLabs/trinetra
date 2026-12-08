//go:build linux

package pluginsandbox

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const helperEnv = "TRINETRA_JAIL_HELPER"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "plugin-exec" {
		var err error
		if len(os.Args) > 2 && os.Args[2] == "--probe" {
			err = EnterProbe()
		} else {
			err = Enter()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "plugin-exec:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv(helperEnv) != "" {
		jailHelper()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func jailHelper() {
	if sib := os.Getenv("JAIL_SIBLING"); sib != "" {
		_, err := os.Stat(sib)
		fmt.Printf("sibling=%v\n", err == nil)
	}
	c, err := net.DialTimeout("tcp", "1.1.1.1:53", 2*time.Second)
	if err == nil {
		c.Close()
	}
	fmt.Printf("dial=%v\n", err)
	ents, _ := os.ReadDir("/proc")
	n := 0
	for _, e := range ents {
		if e.Name() != "" && e.Name()[0] >= '0' && e.Name()[0] <= '9' {
			n++
		}
	}
	fmt.Printf("pids=%d\n", n)
	fmt.Printf("pid=%d\n", os.Getpid())
	fmt.Printf("usrwrite=%v\n", os.WriteFile("/usr/x", []byte("x"), 0o644))
	fmt.Printf("true=%v\n", exec.Command("/bin/true").Run())
	fmt.Printf("uid=%d\n", os.Getuid())
	fmt.Printf("env=%d\n", len(os.Environ()))
	fmt.Printf("mount=%v\n", syscall.Mount("tmpfs", "/tmp", "tmpfs", 0, ""))
	_, err = os.ReadFile("/proc/1/environ")
	fmt.Printf("selfenv=%v\n", err)
}

func needRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
}

func jailSpec(t *testing.T) (Spec, string) {
	t.Helper()
	base := t.TempDir()
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	s := Spec{
		ID: "jt", BinPath: os.Args[0], UID: 64901, GID: 64901, SupGID: 65534,
		DataDir: filepath.Join(base, "data"), RunDir: filepath.Join(base, "run"), HostDir: filepath.Join(base, "host"),
		TokenPath: filepath.Join(base, "token"),
		Limits:    pluginrt.DefaultLimits,
		Env:       []string{"PATH=/usr/bin:/bin", helperEnv + "=1", "JAIL_SIBLING=" + filepath.Join(base, "sibling")},
	}
	for _, d := range []string{s.HostDir, filepath.Join(base, "sibling")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(s.TokenPath, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, base
}

func runJail(t *testing.T, s Spec) map[string]string {
	t.Helper()
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(os.Args[0], s)
	if err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Start()
	Started(cmd)
	if err == nil {
		err = cmd.Wait()
	}
	if err != nil {
		t.Fatalf("jail run: %v\nstdout: %s\nstderr: %s", err, out.String(), errb.String())
	}
	got := map[string]string{}
	for _, l := range strings.Split(out.String(), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			got[k] = v
		}
	}
	return got
}

func TestJailCannotSeeOtherPluginDir(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	if got := runJail(t, s); got["sibling"] != "false" {
		t.Fatalf("sibling visible: %v", got)
	}
}

func TestJailNoNetworkWithoutGrant(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	if got := runJail(t, s); !strings.Contains(got["dial"], "network is unreachable") {
		t.Fatalf("dial: %v", got)
	}
}

func TestJailCanExecSystemTool(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	if got := runJail(t, s); got["true"] != "<nil>" {
		t.Fatalf("/bin/true: %v", got)
	}
}

func TestJailPID1AndNoHostPIDs(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	got := runJail(t, s)
	if got["pid"] != "1" || got["pids"] != "1" && got["pids"] != "2" {
		t.Fatalf("pids: %v", got)
	}
}

func TestJailUsrReadOnly(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	if got := runJail(t, s); !strings.Contains(got["usrwrite"], "read-only file system") {
		t.Fatalf("/usr write: %v", got)
	}
}

func TestJailDropsPrivilegesAndEnv(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	got := runJail(t, s)
	if got["uid"] != "64901" || got["env"] != "3" || got["mount"] == "<nil>" {
		t.Fatalf("got %v", got)
	}
}

func TestJailMigratesLegacyOwnership(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	prev := legacyUID
	legacyUID = func() (int, bool) { return 64000, true }
	t.Cleanup(func() { legacyUID = prev })
	if err := os.MkdirAll(filepath.Join(s.DataDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{s.DataDir, filepath.Join(s.DataDir, "sub")} {
		if err := os.Chown(p, 64000, 64000); err != nil {
			t.Fatal(err)
		}
	}
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{s.DataDir, filepath.Join(s.DataDir, "sub"), s.RunDir} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if uid := int(fi.Sys().(*syscall.Stat_t).Uid); uid != s.UID {
			t.Fatalf("%s owner %d, want %d", p, uid, s.UID)
		}
	}
}

func TestJailProbe(t *testing.T) {
	needRoot(t)
	if err := Probe(false); err != nil {
		t.Fatal(err)
	}
}

func TestCPUMax(t *testing.T) {
	for in, want := range map[string]string{"50%": "50000 100000", "200%": "200000 100000"} {
		if got, err := cpuMax(in); err != nil || got != want {
			t.Fatalf("%s: %q %v", in, got, err)
		}
	}
	if _, err := cpuMax("fast"); err == nil {
		t.Fatal("expected error")
	}
}

func TestJailProbeUserNS(t *testing.T) {
	needRoot(t)
	if err := Probe(true); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}
}
