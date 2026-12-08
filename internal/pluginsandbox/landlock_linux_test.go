//go:build linux

package pluginsandbox

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

const (
	landlockHelperEnv = "TRINETRA_LANDLOCK_HELPER"
	userNSInnerEnv    = "TRINETRA_USERNS_INNER_SPEC"
)

func init() {
	if dir := os.Getenv(landlockHelperEnv); dir != "" {
		landlockHelper(dir)
		os.Exit(0)
	}
}

func landlockHelper(dir string) {
	runtime.LockOSThread()
	if v := os.Getenv("TRINETRA_LANDLOCK_FAKE_ABI"); v != "" {
		n, _ := strconv.Atoi(v)
		landlockABIFn = func() int { return n }
	}
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
		fmt.Println("nnp", e)
		return
	}
	if err := ApplyLandlock([]string{filepath.Join(dir, "ro")}, []string{filepath.Join(dir, "rw")}, true); err != nil {
		fmt.Println("apply", err)
		return
	}
	_, err := os.ReadFile(filepath.Join(dir, "ro", "f"))
	fmt.Printf("roread=%v\n", err)
	fmt.Printf("rowrite=%v\n", os.WriteFile(filepath.Join(dir, "ro", "f"), []byte("x"), 0o644))
	fmt.Printf("rocreate=%v\n", os.WriteFile(filepath.Join(dir, "ro", "g"), []byte("x"), 0o644))
	_, err = os.ReadFile(filepath.Join(dir, "out", "f"))
	fmt.Printf("outread=%v\n", err)
	fmt.Printf("rwwrite=%v\n", os.WriteFile(filepath.Join(dir, "rw", "f"), []byte("x"), 0o644))
	fmt.Printf("bind=%v\n", listenErr("tcp", "127.0.0.1:0"))
	fmt.Printf("bindfixed=%v\n", listenErr("tcp", "127.0.0.1:18081"))
	fmt.Printf("bindtcp=%v\n", rawBind(syscall.IPPROTO_TCP))
	fmt.Printf("bindmptcp=%v\n", rawBind(262))
	fmt.Printf("bindudp=%v\n", listenPacketErr())
}

func listenErr(network, addr string) error {
	ln, err := net.Listen(network, addr)
	if err == nil {
		ln.Close()
	}
	return err
}

func listenPacketErr() error {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err == nil {
		pc.Close()
	}
	return err
}

func rawBind(proto int) error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, proto)
	if err != nil {
		return fmt.Errorf("socket: %w", err)
	}
	defer syscall.Close(fd)
	return syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: 18086})
}

func TestLandlockDeniesOutsidePaths(t *testing.T) {
	abi := LandlockABI()
	t.Logf("landlock abi %d", abi)
	if abi < 1 {
		t.Skip("landlock is not available on this kernel")
	}
	dir := t.TempDir()
	for _, d := range []string{"ro", "rw", "out"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, d, "f"), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{landlockHelperEnv + "=" + dir, "GODEBUG=" + os.Getenv("GODEBUG")}
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	got := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			got[k] = v
		}
	}
	if got["roread"] != "<nil>" || got["rwwrite"] != "<nil>" {
		t.Fatalf("allowed paths: %v\n%s", got, b)
	}
	for _, k := range []string{"rowrite", "rocreate", "outread"} {
		if !strings.Contains(got[k], "permission denied") {
			t.Fatalf("%s = %q: %s", k, got[k], b)
		}
	}
	for _, k := range []string{"bind", "bindfixed", "bindtcp", "bindmptcp", "bindudp"} {
		t.Logf("%s = %s", k, got[k])
	}
	if abi >= 4 && !strings.Contains(got["bindtcp"], "permission denied") {
		t.Fatalf("a raw TCP socket bound on abi %d: %q", abi, got["bindtcp"])
	}
}

func TestLandlockABI1IsTreatedAsUnavailable(t *testing.T) {
	if LandlockABI() < 1 {
		t.Skip("landlock is not available on this kernel")
	}
	dir := t.TempDir()
	for _, d := range []string{"ro", "rw", "out"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, d, "f"), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for abi, wantRestricted := range map[string]bool{"1": false, "2": true} {
		cmd := exec.Command(os.Args[0])
		cmd.Env = []string{landlockHelperEnv + "=" + dir, "TRINETRA_LANDLOCK_FAKE_ABI=" + abi}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("abi %s: %v: %s", abi, err, b)
		}
		denied := strings.Contains(string(b), "outread=open") && strings.Contains(string(b), "permission denied")
		if abi == "2" && LandlockABI() < 2 {
			continue
		}
		if denied != wantRestricted {
			t.Fatalf("abi %s: restricted=%v want %v\n%s", abi, denied, wantRestricted, b)
		}
	}
}

func TestLandlockPathsMatchTheJailMounts(t *testing.T) {
	s := Spec{BinPath: "/opt/p/bin", HostDir: "/run/h", DataDir: "/var/d", RunDir: "/run/p"}
	ro, rw := landlockPaths(s)
	has := func(l []string, v string) bool {
		for _, x := range l {
			if x == v {
				return true
			}
		}
		return false
	}
	for _, p := range []string{"/usr", "/etc/ssl", "/proc", "/opt/p/bin", "/run/h", JailTokenPath} {
		if !has(ro, p) {
			t.Errorf("ro misses %s", p)
		}
	}
	for _, p := range []string{"/var/d", "/run/p", "/tmp", "/dev/null"} {
		if !has(rw, p) {
			t.Errorf("rw misses %s", p)
		}
	}
	if has(rw, "/run/h") || has(rw, "/usr") || has(rw, "/dev/dri") {
		t.Errorf("rw too wide: %v", rw)
	}
	s.GPU = true
	if _, rw = landlockPaths(s); !has(rw, "/dev/dri") {
		t.Error("gpu plugin must reach /dev/dri")
	}
}

func TestJailAppliesLandlock(t *testing.T) {
	needRoot(t)
	if LandlockABI() < 1 {
		t.Skip("landlock is not available on this kernel")
	}
	t.Run("root", func(t *testing.T) {
		s, _ := jailSpec(t)
		if got := runJail(t, s); !strings.Contains(got["procwrite"], "permission denied") {
			t.Fatalf("landlock not applied in tier 2: %v", got)
		}
	})
	t.Run("userns", func(t *testing.T) {
		if err := Probe(true); err != nil {
			t.Skipf("user namespaces unavailable: %v", err)
		}
		s, _ := jailSpec(t)
		s.UserNS = true
		if got := runJail(t, s); !strings.Contains(got["procwrite"], "permission denied") {
			t.Fatalf("landlock not applied in tier 3: %v", got)
		}
	})
}

func TestUserNSJailMapsAreSingleEntryAndSetgroupsDenied(t *testing.T) {
	needRoot(t)
	if err := Probe(true); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}
	s, _ := jailSpec(t)
	s.UserNS = true
	got := runJail(t, s)
	if got["setgroups"] != "deny" || got["uidmaplines"] != "1" || got["gidmaplines"] != "1" {
		t.Fatalf("namespace maps: %v", got)
	}
}

func TestUserNSJailAsNobody(t *testing.T) {
	needRoot(t)
	if raw := os.Getenv(userNSInnerEnv); raw != "" {
		t.Skip("inner run")
	}
	s, base := jailSpec(t)
	s.UserNS = true
	s.UID, s.GID, s.SupGID = 1000, 1000, 0
	if err := os.Chmod(filepath.Dir(base), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(base, "inner.test")
	if err := os.WriteFile(inner, self, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := filepath.Walk(base, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, 65534, 65534)
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(inner, "-test.run=^TestUserNSJailAsNobodyInner$", "-test.v")
	cmd.Env = append(os.Environ(), userNSInnerEnv+"="+string(raw))
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534, NoSetGroups: true}}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	} else if t.Logf("%s", b); strings.Contains(string(b), "--- SKIP") {
		t.Skipf("%s", b)
	}
}

func TestUserNSJailAsNobodyInner(t *testing.T) {
	raw := os.Getenv(userNSInnerEnv)
	if raw == "" {
		t.Skip("run by TestUserNSJailAsNobody")
	}
	if os.Geteuid() != 65534 {
		t.Fatalf("euid %d", os.Geteuid())
	}
	var s Spec
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	if err := Probe(true); err != nil {
		t.Skipf("user namespaces unavailable to an unprivileged user: %v", err)
	}
	got := runJail(t, s)
	if got["sibling"] != "false" || got["sibbin"] != "false" {
		t.Errorf("sibling visible: %v", got)
	}
	if !strings.Contains(got["dial"], "network is unreachable") {
		t.Errorf("network: %v", got)
	}
	if got["pid"] != "1" {
		t.Errorf("pid: %v", got)
	}
	if !strings.Contains(got["usrwrite"], "read-only file system") {
		t.Errorf("usr writable: %v", got)
	}
	for _, k := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		if strings.Trim(got[k], "0") != "" || got[k] == "" {
			t.Errorf("%s = %q", k, got[k])
		}
	}
	if got["setgroups"] != "deny" || got["uidmaplines"] != "1" || got["gidmaplines"] != "1" {
		t.Errorf("namespace maps: %v", got)
	}
	if got["fds"] != "0,1,2" || got["nnp"] != "1" || got["uid"] != "1000" || got["token"] != "tok <nil>" {
		t.Errorf("identity or token: %v", got)
	}
}

func TestLandlockBindEnforcedLeavesTheCallerFree(t *testing.T) {
	abi := LandlockABI()
	got := LandlockBindEnforced()
	if abi < 4 && got {
		t.Fatalf("abi %d cannot restrict bind", abi)
	}
	if abi >= 4 && !got {
		t.Fatalf("abi %d but a raw TCP bind was not denied", abi)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("the check restricted the calling process: %v", err)
	}
	ln.Close()
	if err := os.WriteFile(filepath.Join(t.TempDir(), "f"), []byte("x"), 0o644); err != nil {
		t.Fatalf("the check restricted file access of the calling process: %v", err)
	}
}

func TestLandlockBindRulesetAllowsTCPPortZero(t *testing.T) {
	if LandlockABI() < 4 {
		t.Skip("landlock ABI < 4")
	}
	type result struct{ zero, fixed error }
	res := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
			res <- result{e, e}
			return
		}
		if err := applyLandlock(nil, true); err != nil {
			res <- result{err, err}
			return
		}
		bind := func(port int) error {
			fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
			if err != nil {
				return err
			}
			defer syscall.Close(fd)
			return syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: port})
		}
		res <- result{bind(0), bind(18093)}
	}()
	r := <-res
	if r.zero != nil {
		t.Fatalf("TCP bind to port 0 under the bind ruleset: %v", r.zero)
	}
	if r.fixed != syscall.EACCES {
		t.Fatalf("TCP bind to a fixed port under the bind ruleset: %v, want EACCES", r.fixed)
	}
	if !LandlockBindEnforced() {
		t.Fatal("LandlockBindEnforced must still see the ruleset deny a fixed port")
	}
}
