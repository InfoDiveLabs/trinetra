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
	switch arch {
	case "amd64":
		auditArch, sysClone, deny = auditArchX86_64, sysCloneAMD64, denyAMD64
	case "arm64":
		auditArch, sysClone, deny = auditArchAARCH64, sysCloneARM64, denyARM64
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
