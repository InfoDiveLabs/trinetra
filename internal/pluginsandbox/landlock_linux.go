//go:build linux

package pluginsandbox

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	landlockCreateRulesetVersion = 1 << 0
	landlockRulePathBeneath      = 1
	landlockRuleNetPort          = 2

	llExecute    = 1 << 0
	llWriteFile  = 1 << 1
	llReadFile   = 1 << 2
	llReadDir    = 1 << 3
	llRemoveDir  = 1 << 4
	llRemoveFile = 1 << 5
	llMakeChar   = 1 << 6
	llMakeDir    = 1 << 7
	llMakeReg    = 1 << 8
	llMakeSock   = 1 << 9
	llMakeFifo   = 1 << 10
	llMakeBlock  = 1 << 11
	llMakeSym    = 1 << 12
	llRefer      = 1 << 13
	llTruncate   = 1 << 14

	llNetBindTCP = 1 << 0

	llFileRights = llExecute | llWriteFile | llReadFile | llTruncate
	llReadRights = llExecute | llReadFile | llReadDir
)

// landlockABIFn reports the kernel's Landlock ABI; tests replace it.
var landlockABIFn = kernelLandlockABI

// LandlockABI returns the kernel's Landlock ABI version, or 0 when Landlock is unavailable.
func LandlockABI() int { return landlockABIFn() }

func kernelLandlockABI() int {
	v, _, e := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, landlockCreateRulesetVersion)
	if e != 0 {
		return 0
	}
	return int(v)
}

func landlockFSMask(abi int) uint64 {
	m := uint64(llExecute | llWriteFile | llReadFile | llReadDir | llRemoveDir | llRemoveFile | llMakeChar | llMakeDir | llMakeReg | llMakeSock | llMakeFifo | llMakeBlock | llMakeSym)
	if abi >= 2 {
		m |= llRefer
	}
	if abi >= 3 {
		m |= llTruncate
	}
	return m
}

// ApplyLandlock restricts the calling thread, and what it execs, to read access below ro and full access below rw, and with denyBind set forbids TCP bind. It does nothing on a kernel without Landlock or with ABI 1, which cannot rename across directories. Paths that do not exist are skipped. The caller must have set no_new_privs.
func ApplyLandlock(ro, rw []string, denyBind bool) error {
	return applyLandlock(landlockRules(ro, rw), denyBind)
}

type landlockRule struct {
	path   string
	rights uint64
	all    bool
}

func landlockRules(ro, rw []string) []landlockRule {
	var rules []landlockRule
	for _, p := range ro {
		rules = append(rules, landlockRule{path: p, rights: llReadRights})
	}
	for _, p := range rw {
		rules = append(rules, landlockRule{path: p, all: true})
	}
	return rules
}

func applyLandlock(rules []landlockRule, denyBind bool) error {
	abi := LandlockABI()
	if abi < 2 {
		return nil
	}
	fsMask := landlockFSMask(abi)
	var attr [16]byte
	binary.NativeEndian.PutUint64(attr[0:], fsMask)
	size := uintptr(8)
	if abi >= 4 && denyBind {
		binary.NativeEndian.PutUint64(attr[8:], llNetBindTCP)
		size = 16
	}
	fd, _, e := syscall.Syscall(sysLandlockCreateRuleset, uintptr(unsafe.Pointer(&attr[0])), size, 0)
	if e != 0 {
		if e == syscall.ENOSYS || e == syscall.EOPNOTSUPP {
			return nil
		}
		return fmt.Errorf("landlock_create_ruleset: %w", e)
	}
	defer syscall.Close(int(fd))
	for _, r := range rules {
		rights := r.rights
		if r.all {
			rights = fsMask
		}
		if err := landlockAddPath(int(fd), r.path, rights&fsMask); err != nil {
			return err
		}
	}
	if abi >= 4 && denyBind {
		var rule [16]byte
		binary.NativeEndian.PutUint64(rule[0:], llNetBindTCP)
		if _, _, e := syscall.RawSyscall6(sysLandlockAddRule, fd, landlockRuleNetPort, uintptr(unsafe.Pointer(&rule[0])), 0, 0, 0); e != 0 {
			return fmt.Errorf("landlock_add_rule tcp port 0: %w", e)
		}
	}
	if _, _, e := syscall.RawSyscall(sysLandlockRestrictSelf, fd, 0, 0); e != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", e)
	}
	return nil
}

func landlockAddPath(ruleset int, path string, rights uint64) error {
	pfd, err := syscall.Open(path, oPath|syscall.O_CLOEXEC, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("landlock: open %s: %w", path, err)
	}
	defer syscall.Close(pfd)
	var st syscall.Stat_t
	if err := syscall.Fstat(pfd, &st); err != nil {
		return fmt.Errorf("landlock: stat %s: %w", path, err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		rights &= llFileRights
	}
	var rule [12]byte
	binary.NativeEndian.PutUint64(rule[0:], rights)
	binary.NativeEndian.PutUint32(rule[8:], uint32(pfd))
	if _, _, e := syscall.RawSyscall6(sysLandlockAddRule, uintptr(ruleset), landlockRulePathBeneath, uintptr(unsafe.Pointer(&rule[0])), 0, 0, 0); e != 0 {
		return fmt.Errorf("landlock_add_rule %s: %w", path, e)
	}
	return nil
}

// jailLandlock restricts the jailed plugin to the paths the jail mounts, read-only except its data and run dirs, /tmp and the device nodes it was given, plus listing directories: the rule on "/" is hierarchical, so READ_DIR reaches every directory the jail has mounted. That only lists names, and the mount namespace already decides what exists.
func jailLandlock(s Spec) error {
	ro, rw := landlockPaths(s)
	return applyLandlock(append(landlockRules(ro, rw), landlockRule{path: "/", rights: llReadDir}), !s.Listen)
}

func landlockPaths(s Spec) (ro, rw []string) {
	ro = append(ro, jailSystemDirs...)
	ro = append(ro, jailROPaths...)
	ro = append(ro, "/proc", "/dev", s.BinPath, s.HostDir, JailTokenPath)
	rw = append(rw, s.DataDir, s.RunDir, "/tmp")
	rw = append(rw, jailDevices...)
	if s.GPU {
		rw = append(rw, "/dev/dri")
		m, _ := filepath.Glob("/dev/nvidia*")
		rw = append(rw, m...)
	}
	return ro, rw
}

// LandlockBindEnforced reports whether this kernel really denies a raw TCP bind under a Landlock TCP-bind ruleset. It applies the ruleset on a locked thread that exits afterwards, so the caller stays unrestricted.
func LandlockBindEnforced() bool {
	if LandlockABI() < 4 {
		return false
	}
	res := make(chan bool, 1)
	go func() {
		runtime.LockOSThread()
		if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); e != 0 {
			res <- false
			return
		}
		if applyLandlock(nil, true) != nil {
			res <- false
			return
		}
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
		if err != nil {
			res <- false
			return
		}
		defer syscall.Close(fd)
		res <- syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: 18092}) == syscall.EACCES
	}()
	return <-res
}
