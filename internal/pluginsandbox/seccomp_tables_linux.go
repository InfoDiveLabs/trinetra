package pluginsandbox

// Syscall numbers denied with EPERM, per architecture.
// clone and clone3 are handled separately.
var denyAMD64 = []uint32{
	101, // ptrace
	310, // process_vm_readv
	311, // process_vm_writev
	246, // kexec_load
	320, // kexec_file_load
	175, // init_module
	313, // finit_module
	176, // delete_module
	321, // bpf
	298, // perf_event_open
	250, // keyctl
	248, // add_key
	249, // request_key
	323, // userfaultfd
	425, // io_uring_setup
	426, // io_uring_enter
	427, // io_uring_register
	165, // mount
	166, // umount2
	155, // pivot_root
	167, // swapon
	168, // swapoff
	169, // reboot
	308, // setns
	272, // unshare
	161, // chroot
	304, // open_by_handle_at
	430, // fsopen
	431, // fsconfig
	432, // fsmount
	433, // fspick
	429, // move_mount
	428, // open_tree
	442, // mount_setattr
}

var denyARM64 = []uint32{
	117, // ptrace
	270, // process_vm_readv
	271, // process_vm_writev
	104, // kexec_load
	294, // kexec_file_load
	105, // init_module
	273, // finit_module
	106, // delete_module
	280, // bpf
	241, // perf_event_open
	219, // keyctl
	217, // add_key
	218, // request_key
	282, // userfaultfd
	425, // io_uring_setup
	426, // io_uring_enter
	427, // io_uring_register
	40,  // mount
	39,  // umount2
	41,  // pivot_root
	224, // swapon
	225, // swapoff
	142, // reboot
	268, // setns
	97,  // unshare
	51,  // chroot
	265, // open_by_handle_at
	430, // fsopen
	431, // fsconfig
	432, // fsmount
	433, // fspick
	429, // move_mount
	428, // open_tree
	442, // mount_setattr
}

// Syscalls with argument-dependent rules.
type condNrs struct{ socket, socketpair, personality, ioctl, prctl, setsockopt uint32 }

var (
	condAMD64 = condNrs{socket: 41, socketpair: 53, personality: 135, ioctl: 16, prctl: 157, setsockopt: 54}
	condARM64 = condNrs{socket: 198, socketpair: 199, personality: 92, ioctl: 29, prctl: 167, setsockopt: 208}
)

const (
	sysCloneAMD64 = 56
	sysCloneARM64 = 220
	sysClone3     = 435
)
