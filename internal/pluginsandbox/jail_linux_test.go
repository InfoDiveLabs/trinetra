//go:build linux

package pluginsandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const helperEnv = "TRINETRA_JAIL_HELPER"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "plugin-exec" {
		if strings.Contains(os.Getenv(SpecEnv), "JAIL_NO_SETATTR=1") {
			setattrRecursive = func(string, uint64) error { return syscall.ENOSYS }
		}
		var err error
		if len(os.Args) > 2 && os.Args[2] == "--probe" {
			err = EnterProbe()
		} else if len(os.Args) > 2 && os.Args[2] == "--weak" {
			err = EnterUnisolated()
		} else if len(os.Args) > 2 && os.Args[2] == "--bind-verify" {
			err = BindFilterVerify()
		} else {
			err = Enter()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "plugin-exec:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if m := os.Getenv(bfChildEnv); m != "" {
		bfChild(m)
		os.Exit(0)
	}
	if os.Getenv(helperEnv) != "" {
		jailHelper()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func jailHelper() {
	var fds []string
	fdEnts, _ := os.ReadDir("/proc/self/fd")
	for _, e := range fdEnts {
		if tgt, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil && !strings.HasSuffix(tgt, "/fd") {
			fds = append(fds, e.Name())
		}
	}
	sort.Strings(fds)
	fmt.Printf("fds=%s\n", strings.Join(fds, ","))
	if sib := os.Getenv("JAIL_SIBLING"); sib != "" {
		_, err := os.Stat(sib)
		fmt.Printf("sibling=%v\n", err == nil)
	}
	c, err := net.DialTimeout("tcp", "1.1.1.1:53", 2*time.Second)
	if err == nil {
		c.Close()
	}
	fmt.Printf("dial=%v\n", err)
	if a := os.Getenv("JAIL_UDPBIND"); a != "" {
		pc, err := net.ListenPacket("udp", a)
		if pc != nil {
			pc.Close()
		}
		fmt.Printf("udpbind=%s\n", bfErrName(err))
	}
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
	fmt.Printf("gid=%d\n", os.Getgid())
	groups, _ := os.Getgroups()
	fmt.Printf("groups=%v\n", groups)
	nnp, _, _ := syscall.Syscall6(syscall.SYS_PRCTL, 39, 0, 0, 0, 0, 0)
	fmt.Printf("nnp=%d\n", nnp)
	var nofile syscall.Rlimit
	_ = syscall.Getrlimit(syscall.RLIMIT_NOFILE, &nofile)
	fmt.Printf("nofile=%d\n", nofile.Cur)
	if tf := os.Getenv("JAIL_TOKENFILE"); tf != "" {
		b, err := os.ReadFile(tf)
		fi, _ := os.Stat(tf)
		fmt.Printf("tokenfile=%s %v\n", b, err)
		if fi != nil {
			fmt.Printf("tokenfilemode=%o\n", fi.Mode().Perm())
		}
	}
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
		if len(p) > 5 && (p[4] == "/usr" || p[4] == "/sys" || p[4] == "/proc/sys" || p[4] == "/proc/sysrq-trigger" || p[4] == "/dev/null" || p[4] == os.Getenv("JAIL_HOSTDIR")) {
			fmt.Printf("mnt%s=%s\n", strings.ReplaceAll(p[4], "/", "_"), p[5])
		}
	}
	var subs []string
	for _, l := range strings.Split(string(mi), "\n") {
		p := strings.Fields(l)
		if len(p) < 6 {
			continue
		}
		for _, d := range jailSystemDirs {
			if p[4] == d || strings.HasPrefix(p[4], d+"/") {
				subs = append(subs, p[4]+" "+p[5])
				break
			}
		}
	}
	fmt.Printf("subs=%s\n", strings.Join(subs, "|"))
	if f := os.Getenv("JAIL_SUBFILE"); f != "" {
		b, err := os.ReadFile(f)
		fmt.Printf("subfile=%s %v\n", b, err)
	}
	_, err = os.Stat(os.Getenv("JAIL_SIBLING_BIN"))
	fmt.Printf("sibbin=%v\n", err == nil)
	status, _ := os.ReadFile("/proc/self/status")
	for _, l := range strings.Split(string(status), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.HasPrefix(k, "Cap") {
			fmt.Printf("%s=%s\n", k, strings.TrimSpace(v))
		}
	}
	c2, err := net.Dial("unix", os.Getenv("JAIL_HOSTSOCK"))
	if err == nil {
		c2.Close()
	}
	fmt.Printf("hostdial=%v\n", err)
	fmt.Printf("hostwrite=%v\n", os.WriteFile(os.Getenv("JAIL_HOSTDIR")+"/x", []byte("x"), 0o644))
	sg, _ := os.ReadFile("/proc/self/setgroups")
	fmt.Printf("setgroups=%s\n", strings.TrimSpace(string(sg)))
	for _, m := range []string{"uid_map", "gid_map"} {
		b, _ := os.ReadFile("/proc/self/" + m)
		fmt.Printf("%slines=%d\n", strings.TrimSuffix(m, "_map")+"map", len(strings.Split(strings.TrimSpace(string(b)), "\n")))
	}
	fmt.Printf("procwrite=%v\n", os.WriteFile("/proc/self/oom_score_adj", []byte("1000"), 0o644))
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
	libDir := filepath.Join("/usr/local/lib", "trinetra-t6-"+filepath.Base(base), "plugins")
	t.Cleanup(func() { os.RemoveAll(filepath.Dir(libDir)) })
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	var bins [2]string
	for i, id := range []string{"jt", "other"} {
		dir := filepath.Join(libDir, id, "1.0")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		bins[i] = filepath.Join(dir, "bin")
		if err := os.WriteFile(bins[i], self, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := Spec{
		ID: "jt", BinPath: bins[0], LibDir: libDir, UID: 64901, GID: 64901, SupGID: 65534,
		DataDir: filepath.Join(base, "data"), RunDir: filepath.Join(base, "run"), HostDir: filepath.Join(base, "host"), RootDir: filepath.Join(base, "root"),
		TokenPath: filepath.Join(base, "token"),
		Limits:    pluginrt.DefaultLimits,
		Env: []string{"PATH=/usr/bin:/bin", helperEnv + "=1", "JAIL_SIBLING=" + filepath.Join(base, "sibling"),
			"JAIL_SIBLING_BIN=" + bins[1], "JAIL_HOSTDIR=" + filepath.Join(base, "host"), "JAIL_HOSTSOCK=" + filepath.Join(base, "host", "host.sock")},
	}
	for _, d := range []string{s.HostDir, filepath.Join(base, "sibling")} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := net.Listen("unix", filepath.Join(s.HostDir, "host.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := os.Chmod(filepath.Join(s.HostDir, "host.sock"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.TokenPath, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, base
}

func runJail(t *testing.T, s Spec, extra ...*os.File) map[string]string {
	t.Helper()
	return runJailWith(t, s, Command, extra...)
}

func runJailWith(t *testing.T, s Spec, build func(string, Spec) (*exec.Cmd, error), extra ...*os.File) map[string]string {
	t.Helper()
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	cmd, err := build(os.Args[0], s)
	if err != nil {
		t.Fatal(err)
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, extra...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Start()
	Started(cmd)
	t.Cleanup(func() { Cleanup(s) })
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
	if got := runJail(t, s); got["sibling"] != "false" || got["sibbin"] != "false" {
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
	if got["uid"] != "64901" || got["env"] != "6" || got["mount"] == "<nil>" {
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

func TestJailProcSysAndSysrqReadOnly(t *testing.T) {
	needRoot(t)
	check := func(t *testing.T, s Spec) {
		got := runJail(t, s)
		for _, k := range []string{"mnt_proc_sys", "mnt_proc_sysrq-trigger"} {
			if !contains(strings.Split(got[k], ","), "ro") {
				t.Fatalf("%s options %q: %v", k, got[k], got)
			}
		}
	}
	t.Run("root", func(t *testing.T) {
		s, _ := jailSpec(t)
		check(t, s)
	})
	t.Run("userns", func(t *testing.T) {
		if err := Probe(true); err != nil {
			t.Skipf("user namespaces unavailable: %v", err)
		}
		s, _ := jailSpec(t)
		s.UserNS = true
		check(t, s)
	})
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
	if ents, err := os.ReadDir(s.RootDir); err != nil || len(ents) != 0 {
		t.Fatalf("jail root dir must stay empty on the host: %v %v", ents, err)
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

// dynamicUserTree lays out what systemd DynamicUser leaves behind: <varlib>/trinetra-plugins/jt -> ../private/trinetra-plugins/jt.
func dynamicUserTree(t *testing.T, target string) (Spec, string, string) {
	t.Helper()
	s, _ := jailSpec(t)
	varlib := t.TempDir()
	real := filepath.Join(varlib, "private", "trinetra-plugins", "jt")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(varlib, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(real, "state.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{file, real} {
		if err := os.Chown(p, 61200, 61200); err != nil {
			t.Fatal(err)
		}
	}
	s.DataDir = filepath.Join(varlib, "trinetra-plugins", "jt")
	if err := os.MkdirAll(filepath.Dir(s.DataDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, s.DataDir); err != nil {
		t.Fatal(err)
	}
	return s, real, varlib
}

func TestPrepareDirsReclaimsDynamicUserStateDir(t *testing.T) {
	needRoot(t)
	s, real, _ := dynamicUserTree(t, "../private/trinetra-plugins/jt")
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(s.DataDir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("data dir is not a real directory: %v %v", fi, err)
	}
	if owner(t, s.DataDir) != s.UID || owner(t, filepath.Join(s.DataDir, "state.json")) != s.UID {
		t.Fatal("the reclaimed tree was not given to the plugin uid")
	}
	if _, err := os.Lstat(real); !os.IsNotExist(err) {
		t.Fatalf("the private copy is still there: %v", err)
	}
}

func TestPrepareDirsRefusesOtherStateDirSymlinks(t *testing.T) {
	needRoot(t)
	elsewhere := t.TempDir()
	for name, target := range map[string]string{"outside private": elsewhere, "other id": "../private/trinetra-plugins/other"} {
		t.Run(name, func(t *testing.T) {
			s, real, _ := dynamicUserTree(t, target)
			if err := os.MkdirAll(filepath.Join(filepath.Dir(real), "other"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := PrepareDirs(s); err == nil {
				t.Fatal("a symlink that is not systemd's own must be refused")
			}
			if fi, err := os.Lstat(s.DataDir); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("the symlink was replaced: %v %v", fi, err)
			}
		})
	}
	s, real, varlib := dynamicUserTree(t, "../private/trinetra-plugins/jt")
	if err := os.Chown(filepath.Join(varlib, "private"), 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := PrepareDirs(s); err == nil {
		t.Fatal("a private dir not owned by root must be refused")
	}
	if _, err := os.Lstat(real); err != nil {
		t.Fatal(err)
	}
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
	if fi, err := os.Stat(s.DataDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("top data dir mode = %v %v, want 0700", fi, err)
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
	if err := os.MkdirAll(filepath.Join(root, "trinetra-plugins"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "trinetra-plugins", "cgroup.controllers"), []byte("cpu memory pids"), 0o644); err != nil {
		t.Fatal(err)
	}
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot, kernelHasCgroupFD = prevRoot, prevK })
	s := Spec{ID: "cg", Limits: pluginrt.DefaultLimits, Env: []string{}}
	kernelHasCgroupFD = func() bool { return true }
	cmd, err := Command("/bin/true", s)
	if err != nil || !CgroupApplied(cmd) || !cmd.SysProcAttr.UseCgroupFD {
		t.Fatalf("cgroup not applied: %v", err)
	}
	Started(cmd)
	for f, want := range map[string]string{"memory.max": "268435456", "memory.swap.max": "0", "memory.oom.group": "1", "cpu.max": "50000 100000", "pids.max": "64"} {
		if b, _ := os.ReadFile(filepath.Join(root, "trinetra-plugins", "cg", f)); string(b) != want {
			t.Fatalf("%s = %q, want %q", f, b, want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "trinetra-plugins", "cgroup.subtree_control")); string(b) != "+memory +cpu +pids" {
		t.Fatalf("parent subtree_control = %q", b)
	}
	if _, err := os.Stat(filepath.Join(root, "cgroup.subtree_control")); err == nil {
		t.Fatal("the root cgroup must not be modified")
	}
	if err := os.WriteFile(filepath.Join(root, "trinetra-plugins", "cgroup.controllers"), []byte("cpu"), 0o644); err != nil {
		t.Fatal(err)
	}
	if cmd, _ = Command("/bin/true", Spec{ID: "nocg", Limits: pluginrt.DefaultLimits}); CgroupApplied(cmd) {
		t.Fatal("undelegated controllers must report the rlimit fallback")
	}
	if err := os.WriteFile(filepath.Join(root, "trinetra-plugins", "cgroup.controllers"), []byte("cpu memory pids"), 0o644); err != nil {
		t.Fatal(err)
	}
	kernelHasCgroupFD = func() bool { return false }
	os.RemoveAll(filepath.Join(root, "trinetra-plugins", "cg"))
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

func TestJailCapabilitiesAllZero(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	got := runJail(t, s)
	for _, k := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		if strings.Trim(got[k], "0") != "" || got[k] == "" {
			t.Fatalf("%s = %q: %v", k, got[k], got)
		}
	}
}

func TestJailUserNSCapabilitiesAllZero(t *testing.T) {
	needRoot(t)
	if err := Probe(true); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}
	s, _ := jailSpec(t)
	s.UserNS = true
	got := runJail(t, s)
	for _, k := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		if strings.Trim(got[k], "0") != "" || got[k] == "" {
			t.Fatalf("%s = %q: %v", k, got[k], got)
		}
	}
}

func TestJailInheritedFDsAreClosed(t *testing.T) {
	needRoot(t)
	s, base := jailSpec(t)
	f, err := os.Open(filepath.Join(base, "token"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := runJail(t, s, f); got["fds"] != "0,1,2" {
		t.Fatalf("fds %q", got["fds"])
	}
}

func TestJailHostDirReadOnlyButConnectable(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	got := runJail(t, s)
	if got["hostdial"] != "<nil>" || !strings.Contains(got["hostwrite"], "read-only file system") {
		t.Fatalf("host dir: %v", got)
	}
	opts := strings.Split(got["mnt"+strings.ReplaceAll(s.HostDir, "/", "_")], ",")
	if !contains(opts, "ro") || !contains(opts, "nosuid") || !contains(opts, "nodev") {
		t.Fatalf("host dir options %v", opts)
	}
}

func TestJailDeviceBindsAreNosuidNoexec(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	opts := strings.Split(runJail(t, s)["mnt_dev_null"], ",")
	if !contains(opts, "nosuid") || !contains(opts, "noexec") || contains(opts, "nodev") {
		t.Fatalf("/dev/null options %v", opts)
	}
}

func TestStatfsMountFlags(t *testing.T) {
	got := statfsMountFlags(stRdonly | stNosuid | stNodev | stNoexec | stNoatime | stNodiratime | stRelatime)
	want := uintptr(syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME | syscall.MS_NODIRATIME | syscall.MS_RELATIME)
	if got != want {
		t.Fatalf("got %#x want %#x", got, want)
	}
}

func TestMigrationHardlinkSwappedInBetweenIsNotChowned(t *testing.T) {
	needRoot(t)
	s, base := legacyTree(t)
	victim := filepath.Join(base, "victim")
	if err := os.WriteFile(victim, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(s.DataDir, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{f, s.DataDir} {
		if err := os.Chown(p, 64000, 64000); err != nil {
			t.Fatal(err)
		}
	}
	migrateHook = func(dirfd int, name string) {
		_ = syscall.Unlinkat(dirfd, name)
		_ = os.Link(victim, fmt.Sprintf("/proc/self/fd/%d/%s", dirfd, name))
	}
	t.Cleanup(func() { migrateHook = nil })
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	if owner(t, victim) != 0 {
		t.Fatal("hardlink swapped in after the check was chowned")
	}
}

func fakeProc(t *testing.T, pid int, uid int, exe string) string {
	t.Helper()
	root := t.TempDir()
	addFakeProc(t, root, pid, uid, uid, exe)
	return root
}

func addFakeProc(t *testing.T, root string, pid, uid, gid int, exe string) {
	t.Helper()
	d := filepath.Join(root, fmt.Sprint(pid))
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "status"), []byte(fmt.Sprintf("Name:\tx\nUid:\t%d\t0\t0\t0\nGid:\t%d\t0\t0\t0\n", uid, gid)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(d, "exe")); err != nil {
		t.Fatal(err)
	}
}

func stubKill(t *testing.T, fn func(root string, pid int)) {
	t.Helper()
	prevAttempts, prevInterval, prevKill := killAttempts, killInterval, killProcess
	killAttempts, killInterval = 3, time.Millisecond
	t.Cleanup(func() { killAttempts, killInterval, killProcess = prevAttempts, prevInterval, prevKill })
}

func TestKillLegacyOnlyMatchesUIDAndExeRoot(t *testing.T) {
	root := fakeProc(t, 100, 64000, "/lib/plugins/demo/1.0/bin")
	addFakeProc(t, root, 101, 64000, 64000, "/usr/bin/postgres")
	addFakeProc(t, root, 102, 999, 999, "/lib/plugins/demo/1.0/bin")
	addFakeProc(t, root, 103, 64000, 64000, "/lib/plugins/demo/0.9/bin (deleted)")
	stubKill(t, nil)
	var killed []int
	killProcess = func(pid int, verify func() bool) error {
		if verify() {
			killed = append(killed, pid)
			os.RemoveAll(filepath.Join(root, fmt.Sprint(pid)))
		}
		return nil
	}
	if err := killLegacyProcesses(root, 64000, "/lib/plugins/demo"); err != nil {
		t.Fatal(err)
	}
	sort.Ints(killed)
	if fmt.Sprint(killed) != "[100 103]" {
		t.Fatalf("killed %v", killed)
	}
	if err := killLegacyProcesses(root, 0, "/lib/plugins/demo"); err != nil {
		t.Fatal(err)
	}
}

func TestKillLegacyFailsWhenProcessSurvives(t *testing.T) {
	root := fakeProc(t, 100, 64000, "/lib/plugins/demo/1.0/bin")
	stubKill(t, nil)
	killProcess = func(int, func() bool) error { return nil }
	if err := killLegacyProcesses(root, 64000, "/lib/plugins/demo"); err == nil {
		t.Fatal("expected failure when the process persists")
	}
}

func TestProcRealIDReadsStatusNotDirOwner(t *testing.T) {
	root := fakeProc(t, 7, 1234, "/x")
	if u, ok := procRealID(root, 7, "Uid"); !ok || u != 1234 {
		t.Fatalf("uid %d %v", u, ok)
	}
	if !procHasID(root, 1234) || procHasID(root, 1) {
		t.Fatal("procHasID mismatch")
	}
}

func TestKillCgroupFileAndPidFallback(t *testing.T) {
	stubKill(t, nil)
	dir := t.TempDir()
	if err := killCgroup(dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "cgroup.kill")); string(b) != "1" {
		t.Fatalf("cgroup.kill = %q", b)
	}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "cgroup.kill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "cgroup.procs"), []byte(fmt.Sprintln(child.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := t.TempDir()
	prevProc := procMount
	procMount = fake
	t.Cleanup(func() { procMount = prevProc })
	pd := filepath.Join(fake, fmt.Sprint(child.Process.Pid))
	if err := os.MkdirAll(pd, 0o755); err != nil {
		t.Fatal(err)
	}
	cgFile := filepath.Join(pd, "cgroup")
	if err := os.WriteFile(cgFile, []byte("0::/other/trinetra-plugins/"+filepath.Base(dir2)+"x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	killProcess = func(pid int, verify func() bool) error {
		var err error
		if verify() {
			err = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = os.WriteFile(filepath.Join(dir2, "cgroup.procs"), nil, 0o644)
		return err
	}
	if err := killCgroup(dir2); err != nil {
		t.Fatal(err)
	}
	if child.Process.Signal(syscall.Signal(0)) != nil {
		t.Fatal("a process outside the plugin cgroup was killed")
	}
	if err := os.WriteFile(filepath.Join(dir2, "cgroup.procs"), []byte(fmt.Sprintln(child.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cgFile, []byte("0::/trinetra-plugins/"+filepath.Base(dir2)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := killCgroup(dir2); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil {
		t.Fatal("child survived")
	}
}

func TestKillStalePidOnlyWhenExeMatches(t *testing.T) {
	stubKill(t, nil)
	dir := t.TempDir()
	bin := filepath.Join(dir, "plugin-bin")
	sleep, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Skip("no /bin/sleep")
	}
	if err := os.WriteFile(bin, sleep, 0o755); err != nil {
		t.Fatal(err)
	}
	s := Spec{ID: "pf", BinPath: bin, RootDir: filepath.Join(dir, "root")}
	child := exec.Command(bin, "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	writePidFile(s, child.Process.Pid)
	waited := make(chan error, 1)
	go func() { waited <- child.Wait() }()
	if err := killStalePid(s); err != nil {
		t.Fatal(err)
	}
	if err := <-waited; err == nil {
		t.Fatal("stale instance survived")
	}
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer other.Process.Kill()
	st, ok := procStartTime(other.Process.Pid)
	if !ok {
		t.Fatal("no start time")
	}
	if err := os.WriteFile(pidFilePath(s), []byte(fmt.Sprintf("%d %s1\n", other.Process.Pid, st)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := killStalePid(s); err != nil {
		t.Fatal(err)
	}
	if other.Process.Signal(syscall.Signal(0)) != nil {
		t.Fatal("a process with a different start time was killed")
	}
}

func TestPidFileRecordsStartTime(t *testing.T) {
	dir := t.TempDir()
	s := Spec{ID: "pf2", RootDir: filepath.Join(dir, "root")}
	writePidFile(s, os.Getpid())
	b, err := os.ReadFile(pidFilePath(s))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := procStartTime(os.Getpid())
	if got := strings.TrimSpace(string(b)); got != fmt.Sprintf("%d %s", os.Getpid(), st) {
		t.Fatalf("pidfile = %q", got)
	}
}

func TestDelegateCgroupEnablesControllers(t *testing.T) {
	root := t.TempDir()
	prev := cgroupRoot
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot = prev })
	if err := DelegateCgroup(); err != nil {
		t.Fatalf("no cgroup v2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := DelegateCgroup(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "trinetra-plugins", "cgroup.subtree_control")); string(b) != "+memory +cpu +pids" {
		t.Fatalf("subtree_control = %q", b)
	}
}

func TestUnisolatedLaunchDropsToPluginUser(t *testing.T) {
	needRoot(t)
	s, base := jailSpec(t)
	if err := os.Chmod(filepath.Dir(base), 0o755); err != nil {
		t.Fatal(err)
	}
	s.UID, s.GID, s.SupGID = 64902, 64903, 64903
	s.Env = append(s.Env, "JAIL_TOKENFILE="+filepath.Join(s.RunDir, "token"))
	got := runJailWith(t, s, CommandUnisolated)
	if got["uid"] != "64902" || got["gid"] != "64903" || got["groups"] != "[64903]" {
		t.Fatalf("identity: %v", got)
	}
	if got["nnp"] != "1" || got["nofile"] != "1024" {
		t.Fatalf("no_new_privs/rlimits: %v", got)
	}
	if got["tokenfile"] != "tok <nil>" || got["tokenfilemode"] != "400" {
		t.Fatalf("token: %v", got)
	}
	if got["pid"] == "1" || got["sibling"] != "true" {
		t.Fatalf("a namespace was created: %v", got)
	}
	if got["sid"] != got["pid"] {
		t.Fatalf("setsid: sid %s pid %s", got["sid"], got["pid"])
	}
	if got["selfenv"] == "<nil>" {
		t.Fatalf("root's environ readable: %v", got)
	}
}

func TestUnisolatedCommandBuildsNoNamespaces(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	cmd, err := CommandUnisolated("/bin/self", s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Cleanup(s) })
	if cmd.SysProcAttr.Cloneflags != 0 || !cmd.SysProcAttr.Setsid || cmd.SysProcAttr.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("attrs %+v", cmd.SysProcAttr)
	}
	if got := strings.Join(cmd.Args[1:], " "); got != "plugin-exec --weak" {
		t.Fatalf("args %q", got)
	}
}

func TestProbeTimesOutAndReturnsAnError(t *testing.T) {
	needRoot(t)
	prev := probeTimeout
	probeTimeout = time.Nanosecond
	t.Cleanup(func() { probeTimeout = prev })
	start := time.Now()
	err := Probe(false)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("probe did not return promptly")
	}
}

func TestDowngradeToWeakChownsTheWholeTree(t *testing.T) {
	needRoot(t)
	s, _ := jailSpec(t)
	prev := legacyUID
	legacyUID = func() (int, bool) { return 64000, true }
	t.Cleanup(func() { legacyUID = prev })
	s.UID, s.GID, s.SupGID = 990, 991, 991
	sub := filepath.Join(s.DataDir, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(sub, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(s.DataDir, "link")
	if err := os.Symlink(filepath.Join(filepath.Dir(s.DataDir), "token"), link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{f, sub, filepath.Dir(sub), link, s.DataDir} {
		if err := os.Lchown(p, 64950, 64950); err != nil {
			t.Fatal(err)
		}
	}
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{s.DataDir, filepath.Dir(sub), sub, f, link} {
		if owner(t, p) != 990 {
			t.Errorf("%s still owned by %d", p, owner(t, p))
		}
	}
	if owner(t, filepath.Join(filepath.Dir(s.DataDir), "token")) != 0 {
		t.Fatal("a symlink in the tree was followed")
	}
}

func TestUnisolatedRefusesRootIdentity(t *testing.T) {
	needRoot(t)
	for _, id := range [][3]int{{0, 990, 990}, {990, 0, 990}, {990, 990, 0}} {
		s, _ := jailSpec(t)
		s.UID, s.GID, s.SupGID = id[0], id[1], id[2]
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(SpecEnv, string(raw))
		if err := EnterUnisolated(); err == nil || !strings.Contains(err.Error(), "root") {
			t.Fatalf("ids %v: err = %v", id, err)
		}
		if _, err := os.Stat(filepath.Join(s.RunDir, unisolatedTokenName)); err == nil {
			t.Fatalf("ids %v: token staged before the refusal", id)
		}
	}
}

func TestCgroupWritesBytesAndRefusesFailedRaise(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "trinetra-plugins")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "cgroup.controllers"), []byte("cpu memory pids"), 0o644); err != nil {
		t.Fatal(err)
	}
	prevRoot, prevK := cgroupRoot, kernelHasCgroupFD
	cgroupRoot, kernelHasCgroupFD = root, func() bool { return false }
	t.Cleanup(func() { cgroupRoot, kernelHasCgroupFD = prevRoot, prevK })
	s := Spec{ID: "big", Limits: pluginrt.Limits{MemoryMax: "1G", CPUQuota: "200%", TasksMax: 256}, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root")}
	cmd, err := Command("/bin/true", s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Started(cmd) })
	for f, want := range map[string]string{"memory.max": "1073741824", "cpu.max": "200000 100000", "pids.max": "256"} {
		if b, _ := os.ReadFile(filepath.Join(parent, "big", f)); string(b) != want {
			t.Fatalf("%s = %q, want %q", f, b, want)
		}
	}
	s = Spec{ID: "bad", Limits: pluginrt.Limits{MemoryMax: "lots", CPUQuota: "200%", TasksMax: 256}, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root"), RequireCgroup: true}
	if _, err := Command("/bin/true", s); err == nil || !strings.Contains(err.Error(), "resource limits could not be applied") {
		t.Fatalf("failed write with raised limits: err = %v", err)
	}
	s.RequireCgroup = false
	if cmd, err := Command("/bin/true", s); err != nil || CgroupApplied(cmd) {
		t.Fatalf("default limits keep the rlimit fallback: %v", err)
	}
}

func fakeCgroupRoot(t *testing.T) (root, parent string) {
	t.Helper()
	root = t.TempDir()
	parent = filepath.Join(root, "trinetra-plugins")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(root, "cgroup.controllers"), filepath.Join(parent, "cgroup.controllers")} {
		if err := os.WriteFile(f, []byte("cpu memory pids"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prevRoot, prevK := cgroupRoot, kernelHasCgroupFD
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot, kernelHasCgroupFD = prevRoot, prevK })
	return root, parent
}

func TestCgroupRealWriteFailureRefusedWhenRequired(t *testing.T) {
	_, parent := fakeCgroupRoot(t)
	if err := os.MkdirAll(filepath.Join(parent, "big", "memory.max"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := Spec{ID: "big", Limits: pluginrt.Limits{MemoryMax: "1G", CPUQuota: "200%", TasksMax: 256}, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root"), RequireCgroup: true}
	h, err := applyCgroup(s)
	if err == nil || h != nil || !strings.Contains(err.Error(), "memory.max") {
		t.Fatalf("applyCgroup: h=%v err=%v", h, err)
	}
}

func TestUnwritableCgroupRootMeansNoCgroup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root user: root ignores directory permissions")
	}
	root, parent := fakeCgroupRoot(t)
	if err := os.RemoveAll(parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	s := Spec{ID: "big", Limits: pluginrt.Limits{MemoryMax: "1G", CPUQuota: "200%", TasksMax: 256}, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root"), RequireCgroup: true}
	if h, err := applyCgroup(s); err != nil || h != nil {
		t.Fatalf("applyCgroup: h=%v err=%v", h, err)
	}
	if _, err := Command("/bin/true", s); err != nil {
		t.Fatalf("raised limits run under rlimits where the cgroup tree is not writable: %v", err)
	}
}

func TestStartedFailsWhenProcsWriteFailsAndCgroupRequired(t *testing.T) {
	for _, require := range []bool{true, false} {
		fakeCgroupRoot(t)
		kernelHasCgroupFD = func() bool { return false }
		prev := writeCgroupProcs
		writeCgroupProcs = func(string, int) error { return errors.New("injected") }
		t.Cleanup(func() { writeCgroupProcs = prev })
		s := Spec{ID: "big", Limits: pluginrt.Limits{MemoryMax: "1G", CPUQuota: "200%", TasksMax: 256}, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root"), RequireCgroup: require}
		cmd, err := Command("/bin/true", s)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Path, cmd.Args, cmd.SysProcAttr = "/bin/sleep", []string{"sleep", "30"}, nil
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		err = Started(cmd)
		if require {
			if err == nil || !strings.Contains(err.Error(), "resource limits could not be applied") {
				t.Fatalf("required: err = %v", err)
			}
			if werr := cmd.Wait(); werr == nil {
				t.Fatal("process was left running")
			}
			continue
		}
		if err != nil {
			t.Fatalf("not required: %v", err)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func TestPidFileSkippedForRelativeRootDir(t *testing.T) {
	t.Chdir(t.TempDir())
	s := Spec{ID: "rel", RootDir: "root"}
	if pidFilePath(s) != "" {
		t.Fatalf("pidFilePath = %q", pidFilePath(s))
	}
	writePidFile(s, os.Getpid())
	if ents, _ := os.ReadDir("."); len(ents) != 0 {
		t.Fatalf("wrote into the working directory: %v", ents)
	}
}

func TestPidFileNotFollowedThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	s := Spec{ID: "sym", RootDir: filepath.Join(dir, "root")}
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, pidFilePath(s)); err != nil {
		t.Fatal(err)
	}
	writePidFile(s, os.Getpid())
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("pidfile write followed the symlink: %q", b)
	}
	if err := killStalePid(s); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveStaleProbeCgroups(t *testing.T) {
	_, parent := fakeCgroupRoot(t)
	for _, d := range []string{"probe-0a1b2c3d", "probe-zz", "uptime"} {
		if err := os.Mkdir(filepath.Join(parent, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	RemoveStaleProbeCgroups()
	for d, want := range map[string]bool{"probe-0a1b2c3d": false, "probe-zz": true, "uptime": true} {
		if _, err := os.Stat(filepath.Join(parent, d)); (err == nil) != want {
			t.Errorf("%s present=%v, want %v", d, err == nil, want)
		}
	}
}

func mountSubmounts(t *testing.T) (file, dir string) {
	t.Helper()
	sbin, err := filepath.EvalSymlinks("/sbin")
	if err != nil {
		t.Skipf("no /sbin: %v", err)
	}
	src := filepath.Join(t.TempDir(), "init")
	if err := os.WriteFile(src, []byte("sub-ok"), 0o755); err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(sbin, "trinetra-subtest-init")
	if err := os.WriteFile(file, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(file) })
	if err := syscall.Mount(src, file, "", syscall.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Unmount(file, syscall.MNT_DETACH) })
	dir = filepath.Join("/usr/lib", "trinetra-subtest-"+filepath.Base(t.TempDir()))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(dir) })
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "size=1m"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Unmount(dir, syscall.MNT_DETACH) })
	return file, dir
}

func checkSubmounts(t *testing.T, got map[string]string, file, dir string) {
	t.Helper()
	if got["subfile"] != "sub-ok <nil>" {
		t.Fatalf("file bound under /sbin not visible: %q", got["subfile"])
	}
	seen := map[string]bool{}
	for _, e := range strings.Split(got["subs"], "|") {
		path, o, _ := strings.Cut(e, " ")
		opts := strings.Split(o, ",")
		if !contains(opts, "ro") || !contains(opts, "nosuid") || !contains(opts, "nodev") {
			t.Errorf("%s is mounted %s in the jail", path, o)
		}
		seen[path] = true
	}
	if !seen[file] || !seen[dir] {
		t.Fatalf("submounts %v miss %s or %s", got["subs"], file, dir)
	}
}

func needUserNS(t *testing.T) {
	t.Helper()
	cmd := exec.Command("/bin/true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS}
	if err := cmd.Run(); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}
}

func TestJailUserNSWithSubmountsUnderSystemDirs(t *testing.T) {
	needRoot(t)
	needUserNS(t)
	file, dir := mountSubmounts(t)
	s, _ := jailSpec(t)
	s.UserNS = true
	s.Env = append(s.Env, "JAIL_SUBFILE="+file)
	checkSubmounts(t, runJail(t, s), file, dir)
	if err := Probe(true); err != nil {
		t.Fatalf("probe with a file bound under /sbin: %v", err)
	}
}

func TestJailUserNSSubmountsAreReadOnlyEitherWay(t *testing.T) {
	needRoot(t)
	needUserNS(t)
	file, dir := mountSubmounts(t)
	for _, walk := range []bool{false, true} {
		s, _ := jailSpec(t)
		s.UserNS = true
		s.Env = append(s.Env, "JAIL_SUBFILE="+file)
		if walk {
			s.Env = append(s.Env, "JAIL_NO_SETATTR=1")
		}
		checkSubmounts(t, runJail(t, s), file, dir)
	}
}

func TestJailRootTierHidesSubmounts(t *testing.T) {
	needRoot(t)
	file, dir := mountSubmounts(t)
	s, _ := jailSpec(t)
	s.Env = append(s.Env, "JAIL_SUBFILE="+file)
	got := runJail(t, s)
	if got["subfile"] != " <nil>" {
		t.Fatalf("root tier shows the file bound under /sbin: %q", got["subfile"])
	}
	for _, e := range strings.Split(got["subs"], "|") {
		path, o, _ := strings.Cut(e, " ")
		if path == file || path == dir {
			t.Fatalf("root tier shows submount %s", e)
		}
		if opts := strings.Split(o, ","); !contains(opts, "ro") || !contains(opts, "nosuid") || !contains(opts, "nodev") {
			t.Errorf("%s is mounted %s in the jail", path, o)
		}
	}
}

func TestJailUserNSSymlinkedRootStillReadOnly(t *testing.T) {
	needRoot(t)
	needUserNS(t)
	file, dir := mountSubmounts(t)
	s, base := jailSpec(t)
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	s.RootDir = filepath.Join(base, "link", "root")
	s.UserNS = true
	s.Env = append(s.Env, "JAIL_SUBFILE="+file, "JAIL_NO_SETATTR=1")
	checkSubmounts(t, runJail(t, s), file, dir)
}

func TestJailFailsWhenASubmountStaysWritable(t *testing.T) {
	needRoot(t)
	needUserNS(t)
	_, dir := mountSubmounts(t)
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "size=1m"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Unmount(dir, syscall.MNT_DETACH) })
	s, _ := jailSpec(t)
	s.UserNS = true
	s.Env = append(s.Env, "JAIL_NO_SETATTR=1")
	if err := PrepareDirs(s); err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(os.Args[0], s)
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	t.Cleanup(func() { Cleanup(s) })
	if err == nil || !strings.Contains(string(out), "not read-only, nosuid and nodev") {
		t.Fatalf("a shadowed writable submount must fail the jail: %v %s", err, out)
	}
}

func TestCheckTreeFailsClosed(t *testing.T) {
	mi := "1 0 0:1 / /j/usr ro,nosuid,nodev - x x rw\n2 1 0:2 / /j/usr/sub ro,nosuid,nodev - x x rw\n3 1 0:3 / /j/usr/w rw,nosuid,nodev - x x rw\n"
	if err := checkTree(mi, "/j/usr"); err == nil || !strings.Contains(err.Error(), "/j/usr/w") {
		t.Fatalf("writable submount: %v", err)
	}
	if err := checkTree(strings.Split(mi, "3 1")[0], "/j/usr"); err != nil {
		t.Fatal(err)
	}
	if err := checkTree(mi, "/link/usr"); err == nil {
		t.Fatal("no mountinfo entry for the target must fail")
	}
}

func TestUnescapeMountinfo(t *testing.T) {
	if got := unescapeMountinfo(`/a\040b\011c\134d`); got != "/a b\tc\\d" {
		t.Fatalf("%q", got)
	}
}

func TestProbeUserNSAsNonRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root user")
	}
	if b, err := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); err == nil && strings.TrimSpace(string(b)) == "1" {
		t.Skip("AppArmor restricts unprivileged user namespaces, and its Trinetra profile covers only /usr/local/bin/trinetra, not this test binary")
	}
	needUserNS(t)
	if err := Probe(true); err != nil {
		t.Fatalf("a non-root daemon cannot isolate plugins: %v", err)
	}
}

func TestRootOwnedCgroupParentMeansNoCgroup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a non-root user: root ignores directory permissions")
	}
	_, parent := fakeCgroupRoot(t)
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	s := Spec{ID: "big", Limits: pluginrt.Limits{MemoryMax: "1G", CPUQuota: "200%", TasksMax: 256}, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root"), RequireCgroup: true}
	if h, err := applyCgroup(s); err != nil || h != nil {
		t.Fatalf("a trinetra-plugins cgroup this user cannot write must mean no cgroup, as an unwritable root does: h=%v err=%v", h, err)
	}
}
