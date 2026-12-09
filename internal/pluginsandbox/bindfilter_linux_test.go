//go:build linux

package pluginsandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const bfChildEnv = "TRINETRA_BINDFILTER_CHILD"

func insnBytes(in []bpfInsn) string {
	var b []byte
	for _, i := range in {
		b = append(b, i.Code, i.Regs, byte(i.Off), byte(i.Off>>8), byte(i.Imm), byte(i.Imm>>8), byte(i.Imm>>16), byte(i.Imm>>24))
	}
	return hex.EncodeToString(b)
}

func TestBindFilterInsnsGolden(t *testing.T) {
	if got, want := insnBytes(bindFilterInsns[:]), "b700000001000000"+"6112180000000000"+"1502010000000000"+"b700000000000000"+"9500000000000000"; got != want {
		t.Fatalf("bind insns %s, want %s", got, want)
	}
	if got, want := insnBytes(sockFilterInsns[:]), "b700000001000000"+"61120c0000000000"+"1502020006000000"+"1502010011000000"+"b700000000000000"+"9500000000000000"; got != want {
		t.Fatalf("sock insns %s, want %s", got, want)
	}
	if got, want := insnBytes(sockoptFilterInsns[:]), "b700000001000000"+"6112180000000000"+"5502020000000000"+"61121c0000000000"+"1502050033000000"+"6112200000000000"+"b502020000100000"+"b703000000000000"+"6331200000000000"+"9500000000000000"+"b700000000000000"+"9500000000000000"; got != want {
		t.Fatalf("sockopt insns %s, want %s", got, want)
	}
	if unsafe.Sizeof(bpfInsn{}) != 8 {
		t.Fatalf("insn size %d", unsafe.Sizeof(bpfInsn{}))
	}
}

func TestBPFAttrLayout(t *testing.T) {
	var l bpfProgLoadAttr
	var a bpfProgAttachAttr
	for name, c := range map[string][2]uintptr{
		"load size":   {unsafe.Sizeof(l), 72},
		"ProgType":    {unsafe.Offsetof(l.ProgType), 0},
		"InsnCnt":     {unsafe.Offsetof(l.InsnCnt), 4},
		"Insns":       {unsafe.Offsetof(l.Insns), 8},
		"License":     {unsafe.Offsetof(l.License), 16},
		"LogLevel":    {unsafe.Offsetof(l.LogLevel), 24},
		"LogSize":     {unsafe.Offsetof(l.LogSize), 28},
		"LogBuf":      {unsafe.Offsetof(l.LogBuf), 32},
		"KernVersion": {unsafe.Offsetof(l.KernVersion), 40},
		"ProgFlags":   {unsafe.Offsetof(l.ProgFlags), 44},
		"ProgName":    {unsafe.Offsetof(l.ProgName), 48},
		"ProgIfindex": {unsafe.Offsetof(l.ProgIfindex), 64},
		"Expected":    {unsafe.Offsetof(l.ExpectedAttachType), 68},
		"attach size": {unsafe.Sizeof(a), 16},
		"TargetFD":    {unsafe.Offsetof(a.TargetFD), 0},
		"AttachBpfFD": {unsafe.Offsetof(a.AttachBpfFD), 4},
		"AttachType":  {unsafe.Offsetof(a.AttachType), 8},
		"AttachFlags": {unsafe.Offsetof(a.AttachFlags), 12},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %d, want %d", name, c[0], c[1])
		}
	}
	for arch, want := range map[string]uintptr{"amd64": 321, "arm64": 280} {
		if got, err := sysBPF(arch); err != nil || got != want {
			t.Errorf("sysBPF(%s) = %d, %v", arch, got, err)
		}
	}
	if _, err := sysBPF("riscv64"); err == nil {
		t.Error("sysBPF(riscv64) must fail")
	}
}

func TestBindFilterCgroupOK(t *testing.T) {
	for p, want := range map[string]bool{
		`/system.slice/system-trinetra\x2dplugin.slice/trinetra-plugin@zfs.service`: true,
		"/system.slice/trinetra-plugin-probe-0a1b2c3d4e5f.service":                  true,
		"/": false,
		"":  false,
		"/user.slice/user-1000.slice/session-3.scope":  false,
		"/system.slice/trinetra.service":               false,
		"/a/../trinetra-plugin@x.service":              false,
		"/system.slice/trinetra-plugin@x.service/..":   false,
		"/system.slice/trinetra-plugin@x.scope":        false,
		"/system.slice/xtrinetra-plugin@x.service":     false,
		"/system.slice/trinetra-plugin@x.service/sub":  false,
		"/trinetra-plugin-probe-.service/../x.service": false,
	} {
		if got := bindFilterCgroupOK(p); got != want {
			t.Errorf("bindFilterCgroupOK(%q) = %v, want %v", p, got, want)
		}
	}
}

func bfRequireOrSkip(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("TRINETRA_REQUIRE_BPF") != "" {
		t.Fatalf("TRINETRA_REQUIRE_BPF is set: %s", why)
	}
	t.Skip(why)
}

func bfNeed(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		bfRequireOrSkip(t, "needs root")
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		bfRequireOrSkip(t, "needs cgroup v2")
	}
}

func bfCgroup(t *testing.T) string {
	t.Helper()
	bfNeed(t)
	var r [6]byte
	if _, err := rand.Read(r[:]); err != nil {
		t.Fatal(err)
	}
	dir := "/sys/fs/cgroup/trinetra-test-" + hex.EncodeToString(r[:])
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = killCgroup(dir)
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				if e.IsDir() {
					_ = removeCgroup(filepath.Join(dir, e.Name()))
				}
			}
		}
		_ = removeCgroup(dir)
	})
	return dir
}

func bfErrName(err error) string {
	if err == nil {
		return "ok"
	}
	var e syscall.Errno
	if errors.As(err, &e) {
		switch e {
		case syscall.EPERM:
			return "EPERM"
		case syscall.EACCES:
			return "EACCES"
		}
		return e.Error()
	}
	return err.Error()
}

func bfBind(fam, typ, proto int, sa syscall.Sockaddr) string {
	fd, err := syscall.Socket(fam, typ, proto)
	if err != nil {
		return "socket:" + bfErrName(err)
	}
	defer syscall.Close(fd)
	return bfErrName(syscall.Bind(fd, sa))
}

func bfSocket(fam, typ, proto int) string {
	fd, err := syscall.Socket(fam, typ, proto)
	if err == nil {
		syscall.Close(fd)
	}
	return bfErrName(err)
}

func bfFixed() map[string]string {
	lo4 := &syscall.SockaddrInet4{Port: 18091, Addr: [4]byte{127, 0, 0, 1}}
	lo6 := &syscall.SockaddrInet6{Port: 18091, Addr: [16]byte{15: 1}}
	any6 := &syscall.SockaddrInet6{Port: 18092}
	out := map[string]string{
		"tcp4":    bfBind(syscall.AF_INET, syscall.SOCK_STREAM, 0, lo4),
		"udp4":    bfBind(syscall.AF_INET, syscall.SOCK_DGRAM, 0, lo4),
		"tcp6":    bfBind(syscall.AF_INET6, syscall.SOCK_STREAM, 0, lo6),
		"udp6":    bfBind(syscall.AF_INET6, syscall.SOCK_DGRAM, 0, lo6),
		"tcp6any": bfBind(syscall.AF_INET6, syscall.SOCK_STREAM, 0, any6),
		"udp6any": bfBind(syscall.AF_INET6, syscall.SOCK_DGRAM, 0, any6),
	}
	l, err := net.Listen("tcp", "127.0.0.1:18093")
	if l != nil {
		l.Close()
	}
	out["golisten"] = bfErrName(err)
	return out
}

func bfProtocols() map[string]string {
	return map[string]string{
		"sctp4":     bfSocket(syscall.AF_INET, syscall.SOCK_STREAM, 132),
		"sctp6":     bfSocket(syscall.AF_INET6, syscall.SOCK_SEQPACKET, 132),
		"ping":      bfSocket(syscall.AF_INET, syscall.SOCK_DGRAM, 1),
		"tcp4":      bfSocket(syscall.AF_INET, syscall.SOCK_STREAM, 0),
		"tcp4n":     bfSocket(syscall.AF_INET, syscall.SOCK_STREAM, 6),
		"udp4":      bfSocket(syscall.AF_INET, syscall.SOCK_DGRAM, 0),
		"udp4n":     bfSocket(syscall.AF_INET, syscall.SOCK_DGRAM, 17),
		"tcp6":      bfSocket(syscall.AF_INET6, syscall.SOCK_STREAM, 0),
		"tcp6n":     bfSocket(syscall.AF_INET6, syscall.SOCK_STREAM, 6),
		"udp6":      bfSocket(syscall.AF_INET6, syscall.SOCK_DGRAM, 0),
		"udp6n":     bfSocket(syscall.AF_INET6, syscall.SOCK_DGRAM, 17),
		"unix":      bfSocket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0),
		"unixdgram": bfSocket(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0),
	}
}

func bfPort0() map[string]string {
	out := map[string]string{
		"udp0": bfBind(syscall.AF_INET, syscall.SOCK_DGRAM, 0, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}),
		"tcp0": bfBind(syscall.AF_INET, syscall.SOCK_STREAM, 0, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}),
		"udp6": bfBind(syscall.AF_INET6, syscall.SOCK_DGRAM, 0, &syscall.SockaddrInet6{Addr: [16]byte{15: 1}}),
	}
	c, err := net.Dial("tcp", os.Getenv("BF_DIAL"))
	if c != nil {
		c.Close()
	}
	out["dial"] = bfErrName(err)
	u, err := net.Dial("udp", "127.0.0.1:9")
	if err == nil {
		_, err = u.Write([]byte("x"))
		u.Close()
	}
	out["udpsend"] = bfErrName(err)
	return out
}

func bfOwnCgroupDir() string {
	b, _ := os.ReadFile("/proc/self/cgroup")
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			return "/sys/fs/cgroup" + p
		}
	}
	return ""
}

func bfDetach() map[string]string {
	out := map[string]string{}
	cg, err := syscall.Open(bfOwnCgroupDir(), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		out["open"] = bfErrName(err)
		return out
	}
	defer syscall.Close(cg)
	nr, _ := sysBPF(runtime.GOARCH)
	for _, flags := range []uint32{0, 2, 8, 16} {
		a := bpfProgAttachAttr{TargetFD: uint32(cg), AttachBpfFD: 0, AttachType: 8, AttachFlags: flags}
		_, _, e := syscall.Syscall(nr, 9, uintptr(unsafe.Pointer(&a)), unsafe.Sizeof(a))
		out[fmt.Sprintf("detach%d", flags)] = bfErrName(errnoErr(e))
	}
	return out
}

func errnoErr(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

const bfRangePort = 45797

func bfPortRange() map[string]string {
	out := map[string]string{}
	for _, c := range []struct {
		name string
		fam  int
	}{{"v4", syscall.AF_INET}, {"v6", syscall.AF_INET6}} {
		fd, err := syscall.Socket(c.fam, syscall.SOCK_STREAM, 0)
		if err != nil {
			out[c.name+"_socket"] = bfErrName(err)
			continue
		}
		out[c.name+"_set"] = bfErrName(syscall.SetsockoptInt(fd, syscall.SOL_IP, 51, bfRangePort<<16|bfRangePort))
		out[c.name+"_ttl"] = bfErrName(syscall.SetsockoptInt(fd, syscall.SOL_IP, syscall.IP_TTL, 5))
		out[c.name+"_reuse"] = bfErrName(syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1))
		var sa syscall.Sockaddr = &syscall.SockaddrInet4{}
		if c.fam == syscall.AF_INET6 {
			sa = &syscall.SockaddrInet6{}
		}
		out[c.name+"_bind0"] = bfErrName(syscall.Bind(fd, sa))
		if got, err := syscall.Getsockname(fd); err == nil {
			port := 0
			switch a := got.(type) {
			case *syscall.SockaddrInet4:
				port = a.Port
			case *syscall.SockaddrInet6:
				port = a.Port
			}
			out[c.name+"_pinned"] = fmt.Sprint(port == bfRangePort)
		}
		syscall.Close(fd)
	}
	return out
}

// bfBigOpt sets SO_RCVBUF through an 8 KiB buffer: the kernel reads the first int and accepts the longer optlen.
func bfBigOpt() map[string]string {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		return map[string]string{"socket": bfErrName(err)}
	}
	defer syscall.Close(fd)
	buf := make([]byte, 8192)
	buf[1] = 0x40
	_, _, e := syscall.Syscall6(syscall.SYS_SETSOCKOPT, uintptr(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	var serr error
	if e != 0 {
		serr = e
	}
	return map[string]string{"big": bfErrName(serr)}
}

func bfChild(mode string) {
	var m map[string]string
	switch mode {
	case "fixed":
		m = bfFixed()
	case "protocols":
		m = bfProtocols()
	case "port0":
		m = bfPort0()
	case "portrange":
		m = bfPortRange()
	case "bigopt":
		m = bfBigOpt()
	case "detach":
		m = bfDetach()
		for k, v := range bfFixed() {
			m["fixed_"+k] = v
		}
	case "attach":
		m = map[string]string{"attach": bfErrName(AttachBindFilter(os.Getenv("BF_DIR")))}
	case "socklisten":
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if l != nil {
			l.Close()
		}
		m = map[string]string{"listen": bfErrName(err)}
		for k, v := range bfProtocols() {
			m[k] = v
		}
	}
	for k, v := range m {
		fmt.Printf("%s=%s\n", k, v)
	}
}

func bfSelfCopy(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bf-bin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "t")
	if err := os.WriteFile(p, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func bfRun(t *testing.T, cgDir, mode string, cred *syscall.Credential, env ...string) map[string]string {
	t.Helper()
	bin := os.Args[0]
	if cred != nil {
		bin = bfSelfCopy(t)
	}
	cmd := exec.Command(bin)
	cmd.Env = append([]string{bfChildEnv + "=" + mode, "PATH=/usr/bin:/bin"}, env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	if cgDir != "" {
		f, err := os.Open(cgDir)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		cmd.SysProcAttr.UseCgroupFD, cmd.SysProcAttr.CgroupFD = true, int(f.Fd())
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("child %s: %v %s", mode, err, out)
	}
	got := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			got[k] = v
		}
	}
	return got
}

func bfAttach(t *testing.T, dir string) {
	t.Helper()
	if err := AttachBindFilter(dir); err != nil {
		t.Fatalf("AttachBindFilter: %v", err)
	}
}

func TestBindFilterDeniesFixedPorts(t *testing.T) {
	dir := bfCgroup(t)
	bfAttach(t, dir)
	outside := bfFixed()
	for k, v := range outside {
		if v != "ok" {
			t.Fatalf("outside the cgroup %s = %s", k, v)
		}
	}
	got := bfRun(t, dir, "fixed", nil)
	for k := range outside {
		if got[k] != "EPERM" {
			t.Errorf("inside, %s = %q, want EPERM", k, got[k])
		}
	}
}

func TestSockFilterDeniesOtherProtocols(t *testing.T) {
	dir := bfCgroup(t)
	if err := AttachSockFilter(dir); err != nil {
		t.Fatal(err)
	}
	outside := bfProtocols()
	got := bfRun(t, dir, "socklisten", nil)
	for _, k := range []string{"sctp4", "sctp6", "ping"} {
		if outside[k] == "ok" && got[k] != "EPERM" {
			t.Errorf("%s = %q inside, want EPERM", k, got[k])
		}
	}
	for _, k := range []string{"tcp4", "tcp4n", "udp4", "udp4n", "tcp6", "tcp6n", "udp6", "udp6n", "unix", "unixdgram"} {
		if outside[k] == "ok" && got[k] != "ok" {
			t.Errorf("%s = %q inside, want ok", k, got[k])
		}
	}
	if got["listen"] != "ok" {
		t.Errorf("net.Listen under the protocol program alone: %q", got["listen"])
	}
	if outside["sctp4"] == "ok" {
		t.Log("sctp is creatable outside the cgroup: the denial is asserted")
	}
}

func TestBindFilterAllowsPortZeroAndOutbound(t *testing.T) {
	dir := bfCgroup(t)
	bfAttach(t, dir)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	got := bfRun(t, dir, "port0", nil, "BF_DIAL="+l.Addr().String())
	for _, k := range []string{"udp0", "tcp0", "udp6", "dial", "udpsend"} {
		if got[k] != "ok" {
			t.Errorf("%s = %q, want ok", k, got[k])
		}
	}
}

func TestBindFilterDeniesPortRangeOption(t *testing.T) {
	dir := bfCgroup(t)
	bfAttach(t, dir)
	outside := bfPortRange()
	got := bfRun(t, dir, "portrange", nil)
	for _, f := range []string{"v4", "v6"} {
		if outside[f+"_set"] == "ok" && outside[f+"_pinned"] != "true" {
			t.Fatalf("outside the cgroup the option did not pin the port: %v", outside)
		}
		if outside[f+"_set"] != "ok" {
			t.Logf("%s: IP_LOCAL_PORT_RANGE unsupported outside the cgroup (%s)", f, outside[f+"_set"])
			continue
		}
		if got[f+"_set"] != "EPERM" || got[f+"_pinned"] == "true" {
			t.Errorf("%s inside: set=%q pinned=%q", f, got[f+"_set"], got[f+"_pinned"])
		}
		if got[f+"_ttl"] != "ok" || got[f+"_reuse"] != "ok" || got[f+"_bind0"] != "ok" {
			t.Errorf("%s inside, other options must keep working: %v", f, got)
		}
	}
}

func TestSockoptFilterKeepsLargeOptionsWorking(t *testing.T) {
	dir := bfCgroup(t)
	bfAttach(t, dir)
	if got := bfBigOpt()["big"]; got != "ok" {
		t.Skipf("an 8 KiB SO_RCVBUF fails outside the cgroup: %s", got)
	}
	if got := bfRun(t, dir, "bigopt", nil); got["big"] != "ok" {
		t.Fatalf("an 8 KiB setsockopt under the filter: %v", got)
	}
}

func TestBindFilterOutlivesLoader(t *testing.T) {
	dir := bfCgroup(t)
	if got := bfRun(t, "", "attach", nil, "BF_DIR="+dir); got["attach"] != "ok" {
		t.Fatalf("child attach: %v", got)
	}
	if got := bfRun(t, dir, "fixed", nil); got["tcp4"] != "EPERM" || got["udp4"] != "EPERM" {
		t.Fatalf("filter did not outlive its loader: %v", got)
	}
}

func TestBindFilterInheritedByChildCgroup(t *testing.T) {
	dir := bfCgroup(t)
	bfAttach(t, dir)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := bfRun(t, sub, "fixed", nil); got["tcp4"] != "EPERM" || got["udp6any"] != "EPERM" {
		t.Fatalf("child cgroup not filtered: %v", got)
	}
}

func TestBindFilterCannotBeDetachedUnprivileged(t *testing.T) {
	dir := bfCgroup(t)
	bfAttach(t, dir)
	got := bfRun(t, dir, "detach", &syscall.Credential{Uid: 65534, Gid: 65534})
	if got["open"] != "" {
		t.Fatalf("child could not open its cgroup: %v", got)
	}
	for _, f := range []string{"0", "2", "8", "16"} {
		if v := got["detach"+f]; v == "ok" || v == "" {
			t.Errorf("detach with flags %s = %q, want a failure", f, v)
		}
	}
	if got["fixed_tcp4"] != "EPERM" || got["fixed_udp4"] != "EPERM" {
		t.Fatalf("filter gone after detach attempts: %v", got)
	}
}

func TestBindFilterRootDetachWithoutProgramIsRefused(t *testing.T) {
	dir := bfCgroup(t)
	bfAttach(t, dir)
	cg, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(cg)
	nr, _ := sysBPF(runtime.GOARCH)
	for _, typ := range []uint32{bpfAttachInet4Bind, bpfAttachInet6Bind, bpfAttachInetSockCreate, bpfAttachSetsockopt} {
		a := bpfProgAttachAttr{TargetFD: uint32(cg), AttachBpfFD: 0, AttachType: typ}
		if _, _, e := syscall.Syscall(nr, 9, uintptr(unsafe.Pointer(&a)), unsafe.Sizeof(a)); e != syscall.EINVAL {
			t.Errorf("root detach of attach type %d without a program: %v, want EINVAL", typ, e)
		}
	}
	if got := bfRun(t, dir, "fixed", nil); got["tcp4"] != "EPERM" {
		t.Fatalf("filter gone: %v", got)
	}
	if b, err := os.ReadFile("/proc/sys/kernel/unprivileged_bpf_disabled"); err == nil {
		t.Logf("kernel.unprivileged_bpf_disabled=%s", strings.TrimSpace(string(b)))
	}
}

func bfFDCount(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(ents)
}

func TestBindFilterNoFDLeak(t *testing.T) {
	bfNeed(t)
	cycle := func(i int) {
		dir := fmt.Sprintf("/sys/fs/cgroup/trinetra-test-fd-%d-%d", os.Getpid(), i)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := AttachBindFilter(dir); err != nil {
			os.Remove(dir)
			t.Fatal(err)
		}
		if err := os.Remove(dir); err != nil {
			t.Fatalf("rmdir after attach: %v", err)
		}
	}
	cycle(-1)
	before := bfFDCount(t)
	for i := 0; i < 50; i++ {
		cycle(i)
	}
	if after := bfFDCount(t); after != before {
		t.Fatalf("fd count %d -> %d", before, after)
	}
	progs := 0
	ents, _ := os.ReadDir("/proc/self/fd")
	for _, e := range ents {
		if tgt, _ := os.Readlink("/proc/self/fd/" + e.Name()); tgt != "anon_inode:bpf-prog" {
			continue
		}
		progs++
		info, _ := os.ReadFile("/proc/self/fdinfo/" + e.Name())
		var flags int
		for _, l := range strings.Split(string(info), "\n") {
			if v, ok := strings.CutPrefix(l, "flags:"); ok {
				fmt.Sscanf(strings.TrimSpace(v), "%o", &flags)
			}
		}
		if flags&syscall.O_CLOEXEC == 0 {
			t.Errorf("program fd %s is not close-on-exec (flags %o)", e.Name(), flags)
		}
	}
	if progs != 4 {
		t.Fatalf("%d program fds held, want 4", progs)
	}
}

func TestBindFilterAvailable(t *testing.T) {
	bfNeed(t)
	if err := DelegateCgroup(); err != nil {
		t.Logf("delegate: %v", err)
	}
	if err := BindFilterAvailable(os.Args[0]); err != nil {
		t.Fatalf("BindFilterAvailable: %v", err)
	}
	if ents, _ := os.ReadDir("/sys/fs/cgroup/trinetra-plugins"); len(ents) > 0 {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), "probe-") {
				t.Errorf("throwaway cgroup %s left behind", e.Name())
			}
		}
	}
	err := BindFilterVerify()
	if err == nil || !strings.Contains(err.Error(), "127.0.0.1:18090") {
		t.Fatalf("BindFilterVerify outside a filtered cgroup: %v", err)
	}
}

func TestBindFilterAvailableNeedsCgroupFD(t *testing.T) {
	prev := kernelHasCgroupFD
	kernelHasCgroupFD = func() bool { return false }
	t.Cleanup(func() { kernelHasCgroupFD = prev })
	if err := BindFilterAvailable(os.Args[0]); err == nil || !strings.Contains(err.Error(), "CLONE_INTO_CGROUP") {
		t.Fatalf("err = %v", err)
	}
}

func TestBindFilterSelfRefusesOutsidePluginUnits(t *testing.T) {
	bfNeed(t)
	for _, bind := range []bool{true, false} {
		if err := BindFilterSelf(bind); err == nil {
			t.Fatalf("BindFilterSelf(%v) ran in a test process cgroup", bind)
		}
	}
}

func realCgroupSpec(t *testing.T, id string) Spec {
	t.Helper()
	bfNeed(t)
	if err := DelegateCgroup(); err != nil {
		t.Logf("delegate: %v", err)
	}
	s, _ := jailSpec(t)
	s.ID = id
	if !CgroupLimitsAvailable() {
		bfRequireOrSkip(t, "this host gives plugins no cgroup limits")
	}
	return s
}

func TestCommandFailsWhenBindFilterRequired(t *testing.T) {
	s := realCgroupSpec(t, "bfreq")
	s.Net = true
	prev := attachBindFilter
	t.Cleanup(func() { attachBindFilter = prev })
	calls := 0
	attachBindFilter = func(string) error { calls++; return syscall.EPERM }
	s.RequireBindFilter = true
	if _, err := Command(os.Args[0], s); err == nil || !strings.Contains(err.Error(), "bind restriction could not be applied") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join("/sys/fs/cgroup/trinetra-plugins", s.ID)); !os.IsNotExist(err) {
		t.Fatalf("the plugin cgroup is still there: %v", err)
	}
	s.RequireBindFilter = false
	cmd, err := Command(os.Args[0], s)
	if err != nil {
		t.Fatalf("without RequireBindFilter: %v", err)
	}
	Started(cmd)
	Cleanup(s)
	calls = 0
	s.Listen, s.RequireBindFilter = true, true
	cmd, err = Command(os.Args[0], s)
	if err != nil || calls != 0 {
		t.Fatalf("net.listen: err %v, %d attach calls", err, calls)
	}
	Started(cmd)
	Cleanup(s)
}

func TestCommandRequiredFilterNeedsACgroup(t *testing.T) {
	fakeCgroupRoot(t)
	kernelHasCgroupFD = func() bool { return false }
	prev := attachBindFilter
	t.Cleanup(func() { attachBindFilter = prev })
	attachBindFilter = func(string) error { return nil }
	s := Spec{ID: "nocg", Net: true, RequireBindFilter: true, Limits: pluginrt.DefaultLimits, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root")}
	if _, err := Command("/bin/true", s); err == nil || !strings.Contains(err.Error(), "bind restriction could not be applied") {
		t.Fatalf("err = %v", err)
	}
}

func TestJailBindFilter(t *testing.T) {
	s := realCgroupSpec(t, "jt")
	s.Net, s.RequireBindFilter = true, true
	s.Env = append(s.Env, "JAIL_UDPBIND=0.0.0.0:18094")
	if got := runJail(t, s); got["udpbind"] != "EPERM" {
		t.Fatalf("filtered plugin: udpbind = %q", got["udpbind"])
	}
	s.Listen, s.RequireBindFilter = true, false
	if got := runJail(t, s); got["udpbind"] != "ok" {
		t.Fatalf("net.listen plugin: udpbind = %q", got["udpbind"])
	}
}

func TestDelegateCgroupMovesTheDaemonOutOfABusyCgroup(t *testing.T) {
	bfNeed(t)
	origin := bfOwnCgroupDir()
	top := bfCgroup(t)
	if err := os.WriteFile(filepath.Join(top, "cgroup.procs"), []byte(fmt.Sprint(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(origin, "cgroup.procs"), []byte(fmt.Sprint(os.Getpid())), 0o644)
		_ = removeCgroup(filepath.Join(top, "trinetra-daemon"))
		_ = removeCgroup(filepath.Join(top, "trinetra-plugins"))
	})
	if have, _ := os.ReadFile(filepath.Join(top, "cgroup.controllers")); !strings.Contains(string(have), "memory") {
		t.Skip("the parent cgroup delegates no controllers")
	}
	if err := os.WriteFile(filepath.Join(top, "cgroup.subtree_control"), []byte("+memory"), 0o644); err == nil {
		t.Skip("this cgroup accepts controllers while holding a process: nothing to work around")
	}
	prev := cgroupRoot
	cgroupRoot = top
	t.Cleanup(func() { cgroupRoot = prev })
	if err := DelegateCgroup(); err != nil {
		t.Fatalf("DelegateCgroup: %v", err)
	}
	if got := bfOwnCgroupDir(); got != filepath.Join(top, "trinetra-daemon") {
		t.Fatalf("the daemon is in %s, want %s", got, filepath.Join(top, "trinetra-daemon"))
	}
	b, _ := os.ReadFile(filepath.Join(top, "cgroup.subtree_control"))
	for _, c := range []string{"memory", "cpu", "pids"} {
		if !strings.Contains(string(b), c) {
			t.Errorf("subtree_control %q lacks %s", b, c)
		}
	}
	if have, _ := os.ReadFile(filepath.Join(top, "cgroup.controllers")); strings.Contains(string(have), "memory") && strings.Contains(string(have), "pids") && strings.Contains(string(have), "cpu") && !CgroupLimitsAvailable() {
		t.Error("limits unavailable after delegation")
	}
}

func TestApplyCgroupWithoutControllersKeepsADirectoryForTheFilter(t *testing.T) {
	_, parent := fakeCgroupRoot(t)
	if err := os.WriteFile(filepath.Join(parent, "cgroup.controllers"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	kernelHasCgroupFD = func() bool { return true }
	s := Spec{ID: "nolim", Net: true, RequireBindFilter: true, Limits: pluginrt.DefaultLimits, Env: []string{}, RootDir: filepath.Join(t.TempDir(), "root")}
	if CgroupLimitsAvailable() {
		t.Fatal("no controllers must not count as limits")
	}
	var attached []string
	prev := attachBindFilter
	t.Cleanup(func() { attachBindFilter = prev })
	attachBindFilter = func(d string) error { attached = append(attached, d); return nil }
	cmd, err := Command("/bin/true", s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Started(cmd) })
	if len(attached) != 1 || attached[0] != filepath.Join(parent, "nolim") {
		t.Fatalf("attached to %v", attached)
	}
	if CgroupApplied(cmd) {
		t.Fatal("a directory without controllers must not claim cgroup limits")
	}
	if !cmd.SysProcAttr.UseCgroupFD {
		t.Fatal("the child must still be born in the filtered cgroup")
	}
}

// TestDelegateCgroupFromTheRootCgroup runs only as the sole process of a container's cgroup root (TRINETRA_D3=1).
func TestDelegateCgroupFromTheRootCgroup(t *testing.T) {
	if os.Getenv("TRINETRA_D3") == "" {
		t.Skip("set TRINETRA_D3=1 in a container where this test is the only process")
	}
	if err := DelegateCgroup(); err != nil {
		t.Fatalf("DelegateCgroup: %v", err)
	}
	if !CgroupLimitsAvailable() {
		t.Fatal("limits unavailable after delegation")
	}
	if got := bfOwnCgroupDir(); got != "/sys/fs/cgroup/daemon" {
		t.Fatalf("the process is in %s", got)
	}
}
