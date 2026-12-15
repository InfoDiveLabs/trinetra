//go:build linux

package pluginsandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

const (
	bpfCmdProgLoad   = 5
	bpfCmdProgAttach = 8

	bpfProgTypeCgroupSock     = 9
	bpfProgTypeCgroupSockopt  = 25
	bpfProgTypeCgroupSockAddr = 18
	bpfAttachInet4Bind        = 8
	bpfAttachInet6Bind        = 9
	bpfAttachInetSockCreate   = 2
	bpfAttachSetsockopt       = 22
	bpfFAllowMulti            = 2

	bindVerifyPort = "18090"
)

type bpfInsn struct {
	Code uint8
	Regs uint8
	Off  int16
	Imm  int32
}

// bindFilterInsns allows a bind to port 0 and denies every other port.
var bindFilterInsns = [5]bpfInsn{
	{0xb7, 0x00, 0, 1},
	{0x61, 0x12, 24, 0},
	{0x15, 0x02, 1, 0},
	{0xb7, 0x00, 0, 0},
	{0x95, 0x00, 0, 0},
}

// sockFilterInsns allows only TCP and UDP sockets.
var sockFilterInsns = [6]bpfInsn{
	{0xb7, 0x00, 0, 1},
	{0x61, 0x12, 12, 0},
	{0x15, 0x02, 2, 6},
	{0x15, 0x02, 1, 17},
	{0xb7, 0x00, 0, 0},
	{0x95, 0x00, 0, 0},
}

// sockoptFilterInsns denies setsockopt(SOL_IP, IP_LOCAL_PORT_RANGE), which would let a socket pick the port a bind to 0 or a listen gets; for an optlen over 4096 it sets ctx->optlen to 0 so the kernel uses the caller's buffer instead of failing.
var sockoptFilterInsns = [12]bpfInsn{
	{0xb7, 0x00, 0, 1},
	{0x61, 0x12, 24, 0},
	{0x55, 0x02, 2, 0},
	{0x61, 0x12, 28, 0},
	{0x15, 0x02, 5, 51},
	{0x61, 0x12, 32, 0},
	{0xb5, 0x02, 2, 4096},
	{0xb7, 0x03, 0, 0},
	{0x63, 0x31, 32, 0},
	{0x95, 0x00, 0, 0},
	{0xb7, 0x00, 0, 0},
	{0x95, 0x00, 0, 0},
}

var bpfLicense = [...]byte{'F', 'S', 'L', '-', '1', '.', '1', '-', 'A', 'L', 'v', '2', 0}

type bpfProgLoadAttr struct {
	ProgType           uint32
	InsnCnt            uint32
	Insns              uint64
	License            uint64
	LogLevel           uint32
	LogSize            uint32
	LogBuf             uint64
	KernVersion        uint32
	ProgFlags          uint32
	ProgName           [16]byte
	ProgIfindex        uint32
	ExpectedAttachType uint32
}

type bpfProgAttachAttr struct {
	TargetFD    uint32
	AttachBpfFD uint32
	AttachType  uint32
	AttachFlags uint32
}

func sysBPF(arch string) (uintptr, error) {
	switch arch {
	case "amd64":
		return 321, nil
	case "arm64":
		return 280, nil
	}
	return 0, fmt.Errorf("bpf: unsupported arch %s", arch)
}

func bpfCall(cmd uintptr, attr unsafe.Pointer, size uintptr) (uintptr, error) {
	nr, err := sysBPF(runtime.GOARCH)
	if err != nil {
		return 0, err
	}
	r, _, e := syscall.Syscall(nr, cmd, uintptr(attr), size)
	if e != 0 {
		return 0, e
	}
	return r, nil
}

func bpfLoad(name string, progType, attachType uint32, insns unsafe.Pointer, n int) (int, error) {
	a := bpfProgLoadAttr{ProgType: progType, InsnCnt: uint32(n), Insns: uint64(uintptr(insns)), License: uint64(uintptr(unsafe.Pointer(&bpfLicense[0]))), ExpectedAttachType: attachType}
	copy(a.ProgName[:], name)
	fd, err := bpfCall(bpfCmdProgLoad, unsafe.Pointer(&a), unsafe.Sizeof(a))
	if err == nil {
		return int(fd), nil
	}
	log := make([]byte, 4096)
	a.LogLevel, a.LogSize, a.LogBuf = 1, uint32(len(log)), uint64(uintptr(unsafe.Pointer(&log[0])))
	fd, err2 := bpfCall(bpfCmdProgLoad, unsafe.Pointer(&a), unsafe.Sizeof(a))
	runtime.KeepAlive(log)
	if err2 == nil {
		return int(fd), nil
	}
	first, _, _ := bytes.Cut(bytes.TrimLeft(log, "\x00\n"), []byte("\n"))
	if i := bytes.IndexByte(first, 0); i >= 0 {
		first = first[:i]
	}
	if len(first) > 0 {
		return -1, fmt.Errorf("%w: %s", err, first)
	}
	return -1, err
}

type bindFilterProgs struct{ bind4, bind6, sockopt, sock int }

var (
	bindFilterMu    sync.Mutex
	bindFilterCache *bindFilterProgs
)

func loadBindFilterProgs() (*bindFilterProgs, error) {
	bindFilterMu.Lock()
	defer bindFilterMu.Unlock()
	if bindFilterCache != nil {
		return bindFilterCache, nil
	}
	defer raiseMemlock()()
	var p bindFilterProgs
	var opened []int
	fail := func(step string, err error) (*bindFilterProgs, error) {
		for _, fd := range opened {
			syscall.Close(fd)
		}
		return nil, fmt.Errorf("bpf prog load (%s): %w", step, err)
	}
	for _, d := range []struct {
		step, name string
		typ, at    uint32
		insns      unsafe.Pointer
		n          int
		dst        *int
	}{
		{"bind4", "trinetra_bind4", bpfProgTypeCgroupSockAddr, bpfAttachInet4Bind, unsafe.Pointer(&bindFilterInsns[0]), len(bindFilterInsns), &p.bind4},
		{"bind6", "trinetra_bind6", bpfProgTypeCgroupSockAddr, bpfAttachInet6Bind, unsafe.Pointer(&bindFilterInsns[0]), len(bindFilterInsns), &p.bind6},
		{"sockopt", "trinetra_sopt", bpfProgTypeCgroupSockopt, bpfAttachSetsockopt, unsafe.Pointer(&sockoptFilterInsns[0]), len(sockoptFilterInsns), &p.sockopt},
		{"sock", "trinetra_sock", bpfProgTypeCgroupSock, bpfAttachInetSockCreate, unsafe.Pointer(&sockFilterInsns[0]), len(sockFilterInsns), &p.sock},
	} {
		fd, err := bpfLoad(d.name, d.typ, d.at, d.insns, d.n)
		if err != nil {
			return fail(d.step, err)
		}
		syscall.CloseOnExec(fd)
		opened = append(opened, fd)
		*d.dst = fd
	}
	bindFilterCache = &p
	return bindFilterCache, nil
}

const rlimitMemlock = 8

// raiseMemlock lifts RLIMIT_MEMLOCK as far as it can, because kernels before 5.11 charge program memory to it, and returns the call that restores it.
func raiseMemlock() func() {
	var old syscall.Rlimit
	if syscall.Getrlimit(rlimitMemlock, &old) != nil {
		return func() {}
	}
	inf := ^uint64(0)
	if syscall.Setrlimit(rlimitMemlock, &syscall.Rlimit{Cur: inf, Max: inf}) != nil {
		if syscall.Setrlimit(rlimitMemlock, &syscall.Rlimit{Cur: old.Max, Max: old.Max}) != nil {
			return func() {}
		}
	}
	return func() { _ = syscall.Setrlimit(rlimitMemlock, &old) }
}

func bpfAttach(cgFD, progFD int, attachType uint32) error {
	a := bpfProgAttachAttr{TargetFD: uint32(cgFD), AttachBpfFD: uint32(progFD), AttachType: attachType, AttachFlags: bpfFAllowMulti}
	_, err := bpfCall(bpfCmdProgAttach, unsafe.Pointer(&a), unsafe.Sizeof(a))
	return err
}

func attachFilters(cgroupDir string, bind bool) error {
	p, err := loadBindFilterProgs()
	if err != nil {
		return err
	}
	cg, err := syscall.Open(cgroupDir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open cgroup %s: %w", cgroupDir, err)
	}
	defer syscall.Close(cg)
	if bind {
		if err := bpfAttach(cg, p.bind4, bpfAttachInet4Bind); err != nil {
			return fmt.Errorf("bpf attach (bind4): %w", err)
		}
		if err := bpfAttach(cg, p.bind6, bpfAttachInet6Bind); err != nil {
			return fmt.Errorf("bpf attach (bind6): %w", err)
		}
		if err := bpfAttach(cg, p.sockopt, bpfAttachSetsockopt); err != nil {
			return fmt.Errorf("bpf attach (sockopt): %w", err)
		}
	}
	if err := bpfAttach(cg, p.sock, bpfAttachInetSockCreate); err != nil {
		return fmt.Errorf("bpf attach (sock): %w", err)
	}
	return nil
}

// AttachBindFilter attaches the bind and socket-protocol programs to cgroupDir; the programs load once per process and the attachment outlives the process.
func AttachBindFilter(cgroupDir string) error { return attachFilters(cgroupDir, true) }

// AttachSockFilter attaches the socket-protocol program alone to cgroupDir.
func AttachSockFilter(cgroupDir string) error { return attachFilters(cgroupDir, false) }

var attachBindFilter = AttachBindFilter

// bindFilterCgroupOK reports whether a cgroup path is a plugin unit's own cgroup, the only place the tier-1 helper may attach.
func bindFilterCgroupOK(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	for _, e := range strings.Split(p, "/") {
		if e == ".." || e == "." {
			return false
		}
	}
	last := path.Base(p)
	return (strings.HasPrefix(last, "trinetra-plugin@") || strings.HasPrefix(last, "trinetra-plugin-probe-")) && strings.HasSuffix(last, ".service")
}

// BindFilterSelf attaches the filter to the cgroup this process runs in; it is the tier-1 ExecStartPre helper and refuses anything but a root process in a plugin unit's cgroup. bind false attaches the protocol program alone.
func BindFilterSelf(bind bool) error {
	if os.Geteuid() != 0 {
		return errors.New("bind filter: must run as root")
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	var cg string
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			cg = p
			break
		}
	}
	if !bindFilterCgroupOK(cg) {
		return fmt.Errorf("bind filter: refusing to attach to cgroup %q: not a trinetra plugin unit", cg)
	}
	return attachFilters("/sys/fs/cgroup"+cg, bind)
}

func bindOnce(fam, typ int, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	var pn int
	if _, err := fmt.Sscanf(port, "%d", &pn); err != nil {
		return err
	}
	var sa syscall.Sockaddr
	if fam == syscall.AF_INET {
		s := &syscall.SockaddrInet4{Port: pn}
		copy(s.Addr[:], net.ParseIP(host).To4())
		sa = s
	} else {
		s := &syscall.SockaddrInet6{Port: pn}
		copy(s.Addr[:], net.ParseIP(host).To16())
		sa = s
	}
	fd, err := syscall.Socket(fam, typ, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Bind(fd, sa)
}

// BindFilterVerify is the dry-run check: fixed-port binds must fail with EPERM, a port-0 bind must work and an SCTP socket must not open.
func BindFilterVerify() error {
	type check struct {
		name     string
		fam, typ int
		addr     string
	}
	checks := []check{
		{"udp 127.0.0.1:" + bindVerifyPort, syscall.AF_INET, syscall.SOCK_DGRAM, "127.0.0.1:" + bindVerifyPort},
		{"tcp 127.0.0.1:" + bindVerifyPort, syscall.AF_INET, syscall.SOCK_STREAM, "127.0.0.1:" + bindVerifyPort},
	}
	if fd, err := syscall.Socket(syscall.AF_INET6, syscall.SOCK_STREAM, 0); err == nil {
		syscall.Close(fd)
		checks = append(checks, check{"tcp [::1]:" + bindVerifyPort, syscall.AF_INET6, syscall.SOCK_STREAM, "[::1]:" + bindVerifyPort})
	}
	for _, c := range checks {
		if err := bindOnce(c.fam, c.typ, c.addr); !errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("bind %s was not denied: %v", c.name, err)
		}
	}
	if err := bindOnce(syscall.AF_INET, syscall.SOCK_DGRAM, "127.0.0.1:0"); err != nil {
		return fmt.Errorf("bind udp 127.0.0.1:0 failed: %w", err)
	}
	if fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 132); err == nil {
		syscall.Close(fd)
		return errors.New("an SCTP socket was not denied")
	}
	return nil
}

// BindFilterAvailable is the tier-2 dry run: it attaches the filter to a throwaway plugin cgroup, runs `self plugin-exec --bind-verify` inside it and removes the cgroup.
func BindFilterAvailable(self string) error {
	if !kernelHasCgroupFD() {
		return errors.New("this kernel has no CLONE_INTO_CGROUP (needs 5.7)")
	}
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	h, err := applyCgroup(Spec{ID: "probe-" + hex.EncodeToString(rnd[:]), Limits: pluginrt.DefaultLimits})
	if err != nil {
		return fmt.Errorf("plugin cgroup: %w", err)
	}
	if h == nil || h.f == nil {
		return errors.New("no plugin cgroup is available")
	}
	defer func() {
		_ = killCgroup(h.dir)
		_ = removeCgroup(h.dir)
	}()
	defer h.release()
	if err := AttachBindFilter(h.dir); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "plugin-exec", "--bind-verify")
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(h.f.Fd())}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("bind verify: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
