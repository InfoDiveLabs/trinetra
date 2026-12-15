package pluginsandbox

import (
	"runtime"
	"syscall"
	"testing"
)

func TestDenyTableMatchesStdlibConstants(t *testing.T) {
	table := denyAMD64
	if runtime.GOARCH == "arm64" {
		table = denyARM64
	}
	in := map[uint32]bool{}
	for _, nr := range table {
		in[nr] = true
	}
	std := map[string]int{
		"ptrace": syscall.SYS_PTRACE, "mount": syscall.SYS_MOUNT, "umount2": syscall.SYS_UMOUNT2,
		"pivot_root": syscall.SYS_PIVOT_ROOT, "swapon": syscall.SYS_SWAPON, "swapoff": syscall.SYS_SWAPOFF,
		"reboot": syscall.SYS_REBOOT, "init_module": syscall.SYS_INIT_MODULE, "delete_module": syscall.SYS_DELETE_MODULE,
		"kexec_load": syscall.SYS_KEXEC_LOAD, "keyctl": syscall.SYS_KEYCTL, "add_key": syscall.SYS_ADD_KEY,
		"request_key": syscall.SYS_REQUEST_KEY, "perf_event_open": syscall.SYS_PERF_EVENT_OPEN,
		"unshare": syscall.SYS_UNSHARE,
	}
	for name, nr := range std {
		if !in[uint32(nr)] {
			t.Errorf("%s: stdlib number %d missing from %s table", name, nr, runtime.GOARCH)
		}
	}
}

func TestCondTableMatchesStdlibConstants(t *testing.T) {
	c := condAMD64
	if runtime.GOARCH == "arm64" {
		c = condARM64
	}
	for name, p := range map[string][2]int{
		"socket":      {int(c.socket), syscall.SYS_SOCKET},
		"socketpair":  {int(c.socketpair), syscall.SYS_SOCKETPAIR},
		"personality": {int(c.personality), syscall.SYS_PERSONALITY},
		"ioctl":       {int(c.ioctl), syscall.SYS_IOCTL},
		"prctl":       {int(c.prctl), syscall.SYS_PRCTL},
	} {
		if p[0] != p[1] {
			t.Errorf("%s: table %d, stdlib %d", name, p[0], p[1])
		}
	}
	for name, nr := range map[string]int{"chroot": syscall.SYS_CHROOT} {
		found := false
		for _, v := range denyAMD64 {
			if runtime.GOARCH == "amd64" && int(v) == nr {
				found = true
			}
		}
		for _, v := range denyARM64 {
			if runtime.GOARCH == "arm64" && int(v) == nr {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: stdlib number %d not in deny table", name, nr)
		}
	}
}
