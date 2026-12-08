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
}

const (
	sysCloneAMD64 = 56
	sysCloneARM64 = 220
	sysClone3     = 435
)
