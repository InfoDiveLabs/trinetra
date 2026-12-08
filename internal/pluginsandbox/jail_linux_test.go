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
	tok, err := os.ReadFile(JailTokenPath)
	fmt.Printf("token=%s %v\n", tok, err)
	if fi, err := os.Stat(JailTokenPath); err == nil {
		fmt.Printf("tokenuid=%d\n", fi.Sys().(*syscall.Stat_t).Uid)
	}
	out, err := exec.Command("/usr/bin/env", "echo", "dyn-ok").Output()
	fmt.Printf("dyn=%s %v\n", strings.TrimSpace(string(out)), err)
	out, err = exec.Command("/usr/bin/ls", "/").Output()
	fmt.Printf("ls=%v %v\n", len(out) > 0, err)
	ents, err = os.ReadDir("/sys")
	fmt.Printf("sys=%v\n", len(ents) > 0)
	_, err = os.Stat("/sys/x")
	st, _ := os.ReadFile("/proc/self/stat")
	f := strings.Fields(string(st[strings.LastIndexByte(string(st), ')')+2:]))
	fmt.Printf("sid=%s\ntty=%s\n", f[3], f[4])
	mi, _ := os.ReadFile("/proc/self/mountinfo")
	for _, l := range strings.Split(string(mi), "\n") {
		p := strings.Fields(l)
		if len(p) > 5 && (p[4] == "/usr" || p[4] == "/sys") {
			fmt.Printf("mnt%s=%s\n", strings.ReplaceAll(p[4], "/", "_"), p[5])
		}
	}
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

func TestJailTokenSymlinkNotFollowed(t *testing.T) {
	needRoot(t)
	s, base := jailSpec(t)
	sentinel := filepath.Join(base, "sentinel")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(s.RunDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, filepath.Join(s.RunDir, "token")); err != nil {
		t.Fatal(err)
	}
	got := runJail(t, s)
	b, _ := os.ReadFile(sentinel)
	fi, _ := os.Stat(sentinel)
	if string(b) != "keep" || fi.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Fatalf("sentinel modified: %q uid %d", b, fi.Sys().(*syscall.Stat_t).Uid)
	}
	if got["token"] != "tok <nil>" || got["tokenuid"] != "64901" {
		t.Fatalf("token inside jail: %v", got)
	}
}

func TestJailDynamicToolsAndSysReadOnly(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	got := runJail(t, s)
	if got["dyn"] != "dyn-ok <nil>" || got["ls"] != "true <nil>" || got["sys"] != "true" {
		t.Fatalf("got %v", got)
	}
	for _, k := range []string{"mnt_usr", "mnt_sys"} {
		opts := strings.Split(got[k], ",")
		if !contains(opts, "ro") || !contains(opts, "nosuid") || !contains(opts, "nodev") {
			t.Fatalf("%s options %q", k, got[k])
		}
	}
}

func contains(l []string, v string) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

func TestJailSessionLeaderWithoutTTYAndCleanup(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	cmd, err := Command(os.Args[0], s)
	if err != nil || !cmd.SysProcAttr.Setsid {
		t.Fatalf("Setsid not set: %v", err)
	}
	Started(cmd)
	got := runJail(t, s)
	if got["sid"] != "1" || got["tty"] != "0" {
		t.Fatalf("session: %v", got)
	}
	Cleanup(s)
	if _, err := os.Stat(jailRootPath(s.ID)); !os.IsNotExist(err) {
		t.Fatalf("jail root remains: %v", err)
	}
}

func legacyTree(t *testing.T) (Spec, string) {
	t.Helper()
	s, base := jailSpec(t)
	prev := legacyUID
	legacyUID = func() (int, bool) { return 64000, true }
	t.Cleanup(func() { legacyUID = prev })
	if err := os.MkdirAll(s.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return s, base
}

func owner(t *testing.T, p string) int {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return int(fi.Sys().(*syscall.Stat_t).Uid)
}

func TestJailMigrationNeverFollowsSymlinks(t *testing.T) {
	needRoot(t)
	s, base := legacyTree(t)
	outside := filepath.Join(base, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.DataDir, "dirlink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(s.DataDir, "filelink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(s.DataDir, 64000, 64000); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	if owner(t, outside) != 0 || owner(t, secret) != 0 {
		t.Fatal("migration followed a symlink out of the data dir")
	}
	if owner(t, filepath.Join(s.DataDir, "dirlink")) != s.UID || owner(t, s.DataDir) != s.UID {
		t.Fatal("links and top dir should be migrated")
	}
}

func TestJailMigrationSkipsHardlinksAndRunsOnce(t *testing.T) {
	needRoot(t)
	s, base := legacyTree(t)
	outside := filepath.Join(base, "outside-file")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(s.DataDir, "hard")); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(s.DataDir, "own")
	if err := os.WriteFile(own, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{own, s.DataDir} {
		if err := os.Chown(p, 64000, 64000); err != nil {
			t.Fatal(err)
		}
	}
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	if owner(t, outside) != 0 {
		t.Fatal("hard-linked file was chowned")
	}
	if owner(t, own) != s.UID {
		t.Fatal("own file not migrated")
	}
	if err := os.Chown(own, 64000, 64000); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	if owner(t, own) != 64000 {
		t.Fatal("second launch re-chowned the tree")
	}
}

func TestCgroupSetupFiles(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("memory cpu pids"), 0o644); err != nil {
		t.Fatal(err)
	}
	prevRoot, prevK := cgroupRoot, kernelHasCgroupFD
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot, kernelHasCgroupFD = prevRoot, prevK })
	s := Spec{ID: "cg", Limits: pluginrt.DefaultLimits, Env: []string{}}
	kernelHasCgroupFD = func() bool { return true }
	cmd, err := Command("/bin/true", s)
	if err != nil || !CgroupApplied(cmd) || !cmd.SysProcAttr.UseCgroupFD {
		t.Fatalf("cgroup not applied: %v", err)
	}
	Started(cmd)
	for f, want := range map[string]string{"memory.max": "256M", "memory.swap.max": "0", "memory.oom.group": "1", "cpu.max": "50000 100000", "pids.max": "64"} {
		if b, _ := os.ReadFile(filepath.Join(root, "trinetra-plugins", "cg", f)); string(b) != want {
			t.Fatalf("%s = %q, want %q", f, b, want)
		}
	}
	for _, f := range []string{"cgroup.subtree_control", "trinetra-plugins/cgroup.subtree_control"} {
		if b, _ := os.ReadFile(filepath.Join(root, f)); string(b) != "+memory +cpu +pids" {
			t.Fatalf("%s = %q", f, b)
		}
	}
	kernelHasCgroupFD = func() bool { return false }
	cmd, err = Command("/bin/true", s)
	if err != nil || CgroupApplied(cmd) || cmd.SysProcAttr.UseCgroupFD {
		t.Fatalf("old kernel must fall back to rlimits plus cgroup.procs: %v", err)
	}
	Started(cmd)
	cgroupRoot = filepath.Join(root, "missing")
	if cmd, _ = Command("/bin/true", s); CgroupApplied(cmd) {
		t.Fatal("no cgroup2 must report rlimit fallback")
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
