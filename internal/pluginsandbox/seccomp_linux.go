package pluginsandbox

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	auditArchX86_64  = 0xC000003E
	auditArchAARCH64 = 0xC00000B7

	bpfLdWAbs = 0x20
	bpfJeqK   = 0x15
	bpfJgeK   = 0x35
	bpfJsetK  = 0x45
	bpfRetK   = 0x06

	seccompRetKillProcess = 0x80000000
	seccompRetAllow       = 0x7fff0000
	seccompRetErrno       = 0x00050000

	x32SyscallBit = 0x40000000

	offNr   = 0
	offArch = 4
	offArg0 = 16
	offArg1 = 24
	offArg2 = 32

	solIP            = 0
	ipLocalPortRange = 51

	afUnix  = 1
	afInet  = 2
	afInet6 = 10

	prSetPdeathsigOpt = 1

	tiocsti   = 0x5412
	tioclinux = 0x541C

	prSetSeccomp      = 22
	seccompModeFilter = 2

	cloneNSMask = 0x00020000 | // CLONE_NEWNS
		0x02000000 | // CLONE_NEWCGROUP
		0x04000000 | // CLONE_NEWUTS
		0x08000000 | // CLONE_NEWIPC
		0x10000000 | // CLONE_NEWUSER
		0x20000000 | // CLONE_NEWPID
		0x40000000 // CLONE_NEWNET
)

func stmt(code uint16, k uint32) syscall.SockFilter {
	return syscall.SockFilter{Code: code, K: k}
}

func jump(code uint16, k uint32, jt, jf uint8) syscall.SockFilter {
	return syscall.SockFilter{Code: code, Jt: jt, Jf: jf, K: k}
}

// DenyFilter builds the classic-BPF deny-list for arch ("amd64" or "arm64").
func DenyFilter(arch string) ([]syscall.SockFilter, error) {
	var auditArch, sysClone uint32
	var deny []uint32
	var cond condNrs
	switch arch {
	case "amd64":
		auditArch, sysClone, deny, cond = auditArchX86_64, sysCloneAMD64, denyAMD64, condAMD64
	case "arm64":
		auditArch, sysClone, deny, cond = auditArchAARCH64, sysCloneARM64, denyARM64, condARM64
	default:
		return nil, fmt.Errorf("pluginsandbox: unsupported arch %q", arch)
	}
	eperm := uint32(seccompRetErrno | uint32(syscall.EPERM))
	enosys := uint32(seccompRetErrno | uint32(syscall.ENOSYS))

	p := []syscall.SockFilter{
		stmt(bpfLdWAbs, offArch),
		jump(bpfJeqK, auditArch, 1, 0),
		stmt(bpfRetK, seccompRetKillProcess),
		stmt(bpfLdWAbs, offNr),
	}
	if arch == "amd64" {
		p = append(p, jump(bpfJgeK, x32SyscallBit, 0, 1), stmt(bpfRetK, eperm))
	}
	for _, nr := range deny {
		p = append(p, jump(bpfJeqK, nr, 0, 1), stmt(bpfRetK, eperm))
	}
	allow := stmt(bpfRetK, seccompRetAllow)
	deny1 := stmt(bpfRetK, eperm)
	p = append(p,
		// socket: AF_UNIX, or AF_INET/AF_INET6 with protocol 0, TCP or UDP (no MPTCP, ICMP, SCTP or raw)
		jump(bpfJeqK, cond.socket, 0, 11),
		stmt(bpfLdWAbs, offArg0),
		jump(bpfJeqK, afUnix, 8, 0),
		jump(bpfJeqK, afInet, 2, 0),
		jump(bpfJeqK, afInet6, 1, 0),
		deny1,
		stmt(bpfLdWAbs, offArg2),
		jump(bpfJeqK, 0, 3, 0),
		jump(bpfJeqK, 6, 2, 0),
		jump(bpfJeqK, 17, 1, 0),
		deny1, allow,
		// socketpair: AF_UNIX only
		jump(bpfJeqK, cond.socketpair, 0, 4),
		stmt(bpfLdWAbs, offArg0),
		jump(bpfJeqK, afUnix, 1, 0),
		deny1, allow,
		// setsockopt: IP_LOCAL_PORT_RANGE (SOL_IP 51) would pin the port a bind to 0 or a listen picks
		jump(bpfJeqK, cond.setsockopt, 0, 6),
		stmt(bpfLdWAbs, offArg1),
		jump(bpfJeqK, solIP, 0, 2),
		stmt(bpfLdWAbs, offArg2),
		jump(bpfJeqK, ipLocalPortRange, 1, 0),
		allow, deny1,
		// personality: 0 and 0xffffffff (query) only
		jump(bpfJeqK, cond.personality, 0, 5),
		stmt(bpfLdWAbs, offArg0),
		jump(bpfJeqK, 0, 2, 0),
		jump(bpfJeqK, 0xffffffff, 1, 0),
		deny1, allow,
		// ioctl: TIOCSTI and TIOCLINUX
		jump(bpfJeqK, cond.ioctl, 0, 5),
		stmt(bpfLdWAbs, offArg1),
		jump(bpfJeqK, tiocsti, 2, 0),
		jump(bpfJeqK, tioclinux, 1, 0),
		allow, deny1,
		// prctl: PR_SET_PDEATHSIG
		jump(bpfJeqK, cond.prctl, 0, 4),
		stmt(bpfLdWAbs, offArg0),
		jump(bpfJeqK, prSetPdeathsigOpt, 1, 0),
		allow, deny1,
	)
	p = append(p,
		jump(bpfJeqK, sysClone3, 0, 1), stmt(bpfRetK, enosys),
		jump(bpfJeqK, sysClone, 0, 3),
		stmt(bpfLdWAbs, offArg0),
		jump(bpfJsetK, cloneNSMask, 0, 1),
		stmt(bpfRetK, eperm),
		stmt(bpfRetK, seccompRetAllow),
	)
	return p, nil
}

// InstallSeccomp installs the deny filter on the calling thread; no_new_privs must already be set.
func InstallSeccomp() error {
	prog, err := DenyFilter(runtime.GOARCH)
	if err != nil {
		return err
	}
	fp := syscall.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetSeccomp, seccompModeFilter, uintptr(unsafe.Pointer(&fp)))
	runtime.KeepAlive(prog)
	if errno != 0 {
		return fmt.Errorf("pluginsandbox: install seccomp filter: %w", errno)
	}
	return nil
}
