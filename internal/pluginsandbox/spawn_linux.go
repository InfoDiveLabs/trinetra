//go:build linux

package pluginsandbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

var (
	cgroupRoot = "/sys/fs/cgroup"
	cgroupFDs  sync.Map
	legacyUID  = func() (int, bool) {
		u, err := user.Lookup("trinetra-plugin")
		if err != nil {
			return 0, false
		}
		n, err := strconv.Atoi(u.Uid)
		return n, err == nil
	}
)

// Command builds the launcher command for s; call Started after cmd.Start to release the cgroup descriptor.
func Command(self string, s Spec) (*exec.Cmd, error) { return command(self, s, false) }

func command(self string, s Spec, probe bool) (*exec.Cmd, error) {
	flags := uintptr(syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS | syscall.CLONE_NEWCGROUP)
	if !s.Net && !s.Listen {
		flags |= syscall.CLONE_NEWNET
	}
	attr := &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if s.UserNS {
		flags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 1000, HostID: os.Getuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 1000, HostID: os.Getgid(), Size: 1}}
		attr.AmbientCaps = []uintptr{capSysAdmin, capSysChroot, capSetpcap}
	}
	attr.Cloneflags = flags
	var cg *os.File
	if !probe {
		cg = applyCgroup(s)
	}
	if cg != nil {
		attr.UseCgroupFD = true
		attr.CgroupFD = int(cg.Fd())
		s.CgroupApplied = true
	}
	raw, err := json.Marshal(s)
	if err != nil {
		if cg != nil {
			cg.Close()
		}
		return nil, err
	}
	args := []string{"plugin-exec"}
	if probe {
		args = append(args, "--probe")
	}
	cmd := exec.Command(self, args...)
	cmd.Env = []string{SpecEnv + "=" + string(raw)}
	cmd.SysProcAttr = attr
	if cg != nil {
		cgroupFDs.Store(cmd, cg)
	}
	return cmd, nil
}

const (
	capSetpcap   = 8
	capSysChroot = 18
	capSysAdmin  = 21
)

// Started releases the cgroup descriptor held for cmd; call it after cmd.Start, whether or not Start succeeded.
func Started(cmd *exec.Cmd) {
	if f, ok := cgroupFDs.LoadAndDelete(cmd); ok {
		f.(*os.File).Close()
	}
}

func cpuMax(quota string) (string, error) {
	const period = 100000
	pct, err := strconv.Atoi(strings.TrimSuffix(quota, "%"))
	if err != nil || !strings.HasSuffix(quota, "%") || pct <= 0 {
		return "", fmt.Errorf("cpu quota %q must be a positive percentage", quota)
	}
	return fmt.Sprintf("%d %d", pct*period/100, period), nil
}

func applyCgroup(s Spec) *os.File {
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return nil
	}
	cpu, err := cpuMax(s.Limits.CPUQuota)
	if err != nil || s.Limits.MemoryMax == "" || s.Limits.TasksMax <= 0 {
		return nil
	}
	parent := filepath.Join(cgroupRoot, "trinetra-plugins")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil
	}
	_ = os.WriteFile(filepath.Join(cgroupRoot, "cgroup.subtree_control"), []byte("+memory +cpu +pids"), 0o644)
	_ = os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+memory +cpu +pids"), 0o644)
	dir := filepath.Join(parent, s.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil
	}
	for _, kv := range [][2]string{{"memory.max", s.Limits.MemoryMax}, {"cpu.max", cpu}, {"pids.max", strconv.Itoa(s.Limits.TasksMax)}} {
		if err := os.WriteFile(filepath.Join(dir, kv[0]), []byte(kv[1]), 0o644); err != nil {
			_ = os.Remove(dir)
			return nil
		}
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil
	}
	return f
}

// PrepareDirs creates the plugin's data and run dirs and gives them to Spec.UID, migrating dirs left owned by the legacy shared user.
func PrepareDirs(s Spec) error {
	for _, d := range []string{s.DataDir, s.RunDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Dir(d), 0o711); err != nil {
			return err
		}
		if s.UserNS {
			continue
		}
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) == s.UID && int(st.Gid) == s.GID {
			continue
		}
		if old, ok := legacyUID(); ok && int(st.Uid) == old {
			if err := chownTree(d, s.UID, s.GID); err != nil {
				return err
			}
			continue
		}
		if err := os.Chown(d, s.UID, s.GID); err != nil {
			return err
		}
	}
	return nil
}

func chownTree(root string, uid, gid int) error {
	return filepath.WalkDir(root, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}

// Probe reports whether this host can build the jail, by running a throwaway launch that stops before exec.
func Probe(userNS bool) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "trinetra-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	s := Spec{
		ID: "probe", BinPath: self, UID: UIDMax, GID: UIDMax, SupGID: UIDMax, UserNS: userNS,
		DataDir: filepath.Join(tmp, "data"), RunDir: filepath.Join(tmp, "run"), HostDir: filepath.Join(tmp, "host"),
		TokenPath: filepath.Join(tmp, "token"), Limits: pluginrt.DefaultLimits, Env: []string{"PATH=/usr/bin:/bin"},
	}
	if err := os.Mkdir(s.HostDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(s.TokenPath, []byte("probe"), 0o600); err != nil {
		return err
	}
	if err := PrepareDirs(s); err != nil {
		return err
	}
	cmd, err := command(self, s, true)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("namespace probe: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}
