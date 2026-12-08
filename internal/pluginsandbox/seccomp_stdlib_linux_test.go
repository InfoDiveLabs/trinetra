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
