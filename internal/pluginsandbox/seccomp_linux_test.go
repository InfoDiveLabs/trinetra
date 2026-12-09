package pluginsandbox

import (
	"net"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
)

func runBPF(t *testing.T, prog []syscall.SockFilter, arch, nr, arg0 uint32) uint32 {
	t.Helper()
	return runBPFArgs(t, prog, arch, nr, arg0, 0)
}

func runBPFArgs(t *testing.T, prog []syscall.SockFilter, arch, nr, arg0, arg1 uint32) uint32 {
	t.Helper()
	return runBPF3(t, prog, arch, nr, arg0, arg1, 0)
}

func runBPF3(t *testing.T, prog []syscall.SockFilter, arch, nr, arg0, arg1, arg2 uint32) uint32 {
	t.Helper()
	var a uint32
	pc := 0
	for steps := 0; steps < 1000 && pc < len(prog); steps++ {
		in := prog[pc]
		pc++
		switch in.Code {
		case bpfLdWAbs:
			switch in.K {
			case offNr:
				a = nr
			case offArch:
				a = arch
			case offArg0:
				a = arg0
			case offArg1:
				a = arg1
			case offArg2:
				a = arg2
			default:
				t.Fatalf("unexpected load offset %d", in.K)
			}
		case bpfJeqK:
			if a == in.K {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case bpfJgeK:
			if a >= in.K {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case bpfJsetK:
			if a&in.K != 0 {
				pc += int(in.Jt)
			} else {
				pc += int(in.Jf)
			}
		case bpfRetK:
			return in.K
		default:
			t.Fatalf("unexpected opcode %#x", in.Code)
		}
	}
	t.Fatal("program fell off the end")
	return 0
}

const (
	wantEPERM  = seccompRetErrno | 1
	wantENOSYS = seccompRetErrno | 38
)

func TestDenyFilterCoversList(t *testing.T) {
	cases := []struct {
		arch     string
		audit    uint32
		clone    uint32
		cond     condNrs
		denied   map[string]uint32
		allowNrs []uint32
	}{
		{"amd64", auditArchX86_64, 56, condAMD64, map[string]uint32{
			"ptrace": 101, "process_vm_readv": 310, "process_vm_writev": 311,
			"kexec_load": 246, "kexec_file_load": 320, "init_module": 175,
			"finit_module": 313, "delete_module": 176, "bpf": 321,
			"perf_event_open": 298, "keyctl": 250, "add_key": 248,
			"request_key": 249, "userfaultfd": 323, "io_uring_setup": 425,
			"io_uring_enter": 426, "io_uring_register": 427, "mount": 165,
			"umount2": 166, "pivot_root": 155, "swapon": 167, "swapoff": 168,
			"chroot": 161, "open_by_handle_at": 304, "fsopen": 430, "fsconfig": 431, "fsmount": 432, "fspick": 433, "move_mount": 429, "open_tree": 428, "mount_setattr": 442,
			"reboot": 169, "setns": 308, "unshare": 272,
		}, []uint32{0, 1, 39, 59, 231}},
		{"arm64", auditArchAARCH64, 220, condARM64, map[string]uint32{
			"ptrace": 117, "process_vm_readv": 270, "process_vm_writev": 271,
			"kexec_load": 104, "kexec_file_load": 294, "init_module": 105,
			"finit_module": 273, "delete_module": 106, "bpf": 280,
			"perf_event_open": 241, "keyctl": 219, "add_key": 217,
			"request_key": 218, "userfaultfd": 282, "io_uring_setup": 425,
			"io_uring_enter": 426, "io_uring_register": 427, "mount": 40,
			"umount2": 39, "pivot_root": 41, "swapon": 224, "swapoff": 225,
			"chroot": 51, "open_by_handle_at": 265, "fsopen": 430, "fsconfig": 431, "fsmount": 432, "fspick": 433, "move_mount": 429, "open_tree": 428, "mount_setattr": 442,
			"reboot": 142, "setns": 268, "unshare": 97,
		}, []uint32{63, 64, 172, 221, 93}},
	}
	for _, c := range cases {
		t.Run(c.arch, func(t *testing.T) {
			prog, err := DenyFilter(c.arch)
			if err != nil {
				t.Fatal(err)
			}
			set := map[uint32]string{}
			for name, nr := range c.denied {
				set[nr] = name
				if got := runBPF(t, prog, c.audit, nr, 0); got != wantEPERM {
					t.Errorf("%s (%d): got %#x, want EPERM", name, nr, got)
				}
			}
			for nr := uint32(0); nr < 600; nr++ {
				if _, ok := set[nr]; ok || nr == c.clone || nr == 435 || nr == c.cond.socket || nr == c.cond.socketpair || nr == c.cond.personality || nr == c.cond.ioctl || nr == c.cond.prctl || nr == c.cond.setsockopt {
					continue
				}
				if got := runBPF(t, prog, c.audit, nr, 0); got != seccompRetAllow {
					t.Errorf("syscall %d not in list but got %#x", nr, got)
				}
			}
			for _, nr := range c.allowNrs {
				if got := runBPF(t, prog, c.audit, nr, 0); got != seccompRetAllow {
					t.Errorf("syscall %d: got %#x, want allow", nr, got)
				}
			}
			chk := func(what string, nr, a0, a1, want uint32) {
				t.Helper()
				if got := runBPFArgs(t, prog, c.audit, nr, a0, a1); got != want {
					t.Errorf("%s: got %#x, want %#x", what, got, want)
				}
			}
			for _, fam := range []uint32{1, 2, 10} {
				chk("socket allowed family", c.cond.socket, fam, 0, seccompRetAllow)
			}
			for _, fam := range []uint32{0, 3, 16, 17, 31, 40} {
				chk("socket denied family", c.cond.socket, fam, 0, wantEPERM)
			}
			chk("socketpair unix", c.cond.socketpair, 1, 0, seccompRetAllow)
			chk("socketpair inet", c.cond.socketpair, 2, 0, wantEPERM)
			chk("personality 0", c.cond.personality, 0, 0, seccompRetAllow)
			chk("personality query", c.cond.personality, 0xffffffff, 0, seccompRetAllow)
			chk("personality other", c.cond.personality, 0x0008, 0, wantEPERM)
			chk("personality addr_no_randomize", c.cond.personality, 0x0040000, 0, wantEPERM)
			chk("prctl PR_SET_PDEATHSIG", c.cond.prctl, 1, 0, wantEPERM)
			chk("prctl PR_SET_NAME", c.cond.prctl, 15, 0, seccompRetAllow)
			chk("prctl PR_GET_PDEATHSIG", c.cond.prctl, 2, 0, seccompRetAllow)
			for _, lvl := range []uint32{0, 1, 6, 17, 41} {
				for _, opt := range []uint32{1, 2, 50, 51, 52} {
					want := uint32(seccompRetAllow)
					if lvl == 0 && opt == 51 {
						want = wantEPERM
					}
					if got := runBPF3(t, prog, c.audit, c.cond.setsockopt, 5, lvl, opt); got != want {
						t.Errorf("setsockopt level %d optname %d: got %#x, want %#x", lvl, opt, got, want)
					}
				}
			}
			chk("ioctl TIOCSTI", c.cond.ioctl, 0, 0x5412, wantEPERM)
			chk("ioctl TIOCLINUX", c.cond.ioctl, 0, 0x541C, wantEPERM)
			chk("ioctl TCGETS", c.cond.ioctl, 0, 0x5401, seccompRetAllow)
			chk("ioctl arg0 not consulted", c.cond.ioctl, 0x5412, 0x5401, seccompRetAllow)
			if got := runBPF(t, prog, c.audit, 435, 0); got != wantENOSYS {
				t.Errorf("clone3: got %#x, want ENOSYS", got)
			}
			if got := runBPF(t, prog, c.audit, c.clone, 0x00000011); got != seccompRetAllow {
				t.Errorf("clone without ns flags: got %#x, want allow", got)
			}
			for _, f := range []uint32{0x00020000, 0x02000000, 0x04000000, 0x08000000, 0x10000000, 0x20000000, 0x40000000} {
				if got := runBPF(t, prog, c.audit, c.clone, 0x11|f); got != wantEPERM {
					t.Errorf("clone flags %#x: got %#x, want EPERM", f, got)
				}
			}
			if got := runBPF(t, prog, c.audit^1, 0, 0); got != seccompRetKillProcess {
				t.Errorf("arch mismatch: got %#x, want kill", got)
			}
		})
	}
	if _, err := DenyFilter("riscv64"); err == nil {
		t.Error("expected error for unsupported arch")
	}
}

func TestDenyFilterX32Bypass(t *testing.T) {
	amd, err := DenyFilter("amd64")
	if err != nil {
		t.Fatal(err)
	}
	for _, nr := range []uint32{0x40000000 | 101, 0x40000000} {
		if got := runBPF(t, amd, auditArchX86_64, nr, 0); got != wantEPERM {
			t.Errorf("amd64 nr %#x: got %#x, want EPERM", nr, got)
		}
	}
	arm, err := DenyFilter("arm64")
	if err != nil {
		t.Fatal(err)
	}
	if got := runBPF(t, arm, auditArchAARCH64, 0x40000000, 0); got != seccompRetAllow {
		t.Errorf("arm64 high nr: got %#x, want allow", got)
	}
}

func TestSeccompBlocksUnshareInChild(t *testing.T) {
	if os.Getenv("SECCOMP_CHILD") == "1" {
		runtime.LockOSThread()
		if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, 38, 1, 0); e != 0 {
			os.Stderr.WriteString("no_new_privs: " + e.Error())
			os.Exit(10)
		}
		if err := InstallSeccomp(); err != nil {
			os.Stderr.WriteString(err.Error())
			os.Exit(11)
		}
		if err := syscall.Unshare(syscall.CLONE_NEWUSER); err != syscall.EPERM {
			os.Stderr.WriteString("unshare: " + errString(err))
			os.Exit(12)
		}
		if _, _, e := syscall.RawSyscall(syscall.SYS_PTRACE, 0, 0, 0); e != syscall.EPERM {
			os.Stderr.WriteString("ptrace: " + e.Error())
			os.Exit(14)
		}
		if _, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, 0); err != syscall.EPERM {
			os.Stderr.WriteString("netlink socket: " + errString(err))
			os.Exit(15)
		}
		if fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0); err != nil {
			os.Stderr.WriteString("unix socket: " + err.Error())
			os.Exit(16)
		} else {
			syscall.Close(fd)
		}
		if _, _, e := syscall.RawSyscall(syscall.SYS_IOCTL, 0, 0x5412, 0); e != syscall.EPERM {
			os.Stderr.WriteString("TIOCSTI: " + e.Error())
			os.Exit(17)
		}
		if _, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 262); err != syscall.EPERM {
			os.Stderr.WriteString("mptcp socket: " + errString(err))
			os.Exit(18)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Stderr.WriteString("tcp listen: " + err.Error())
			os.Exit(19)
		}
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			os.Stderr.WriteString("tcp dial: " + err.Error())
			os.Exit(20)
		}
		c.Close()
		ln.Close()
		u, err := net.Dial("udp", "127.0.0.1:9")
		if err == nil {
			_, err = u.Write([]byte("x"))
			u.Close()
		}
		if err != nil {
			os.Stderr.WriteString("udp dial: " + err.Error())
			os.Exit(21)
		}
		if syscall.Getpid() <= 0 {
			os.Exit(13)
		}
		os.Exit(0)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSeccompBlocksUnshareInChild$")
	cmd.Env = append(os.Environ(), "SECCOMP_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child failed: %v: %s", err, out)
	}
}

func errString(err error) string {
	if err == nil {
		return "nil"
	}
	return err.Error()
}

func TestDenyFilterSocketProtocols(t *testing.T) {
	for _, arch := range []struct {
		name  string
		audit uint32
		nr    uint32
	}{{"amd64", auditArchX86_64, condAMD64.socket}, {"arm64", auditArchAARCH64, condARM64.socket}} {
		prog, err := DenyFilter(arch.name)
		if err != nil {
			t.Fatal(err)
		}
		for _, fam := range []uint32{afInet, afInet6} {
			for _, proto := range []uint32{0, 6, 17} {
				if got := runBPF3(t, prog, arch.audit, arch.nr, fam, 1, proto); got != seccompRetAllow {
					t.Errorf("%s family %d protocol %d: got %#x, want allow", arch.name, fam, proto, got)
				}
			}
			for _, proto := range []uint32{1, 58, 132, 136, 255, 262} {
				if got := runBPF3(t, prog, arch.audit, arch.nr, fam, 1, proto); got != wantEPERM {
					t.Errorf("%s family %d protocol %d: got %#x, want EPERM", arch.name, fam, proto, got)
				}
			}
		}
		if got := runBPF3(t, prog, arch.audit, arch.nr, afUnix, 1, 0); got != seccompRetAllow {
			t.Errorf("%s unix: got %#x, want allow", arch.name, got)
		}
	}
}
