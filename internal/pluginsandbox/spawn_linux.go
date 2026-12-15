//go:build linux

package pluginsandbox

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// probeTimeout bounds the namespace dry run.
var probeTimeout = 30 * time.Second

var (
	cgroupRoot  = "/sys/fs/cgroup"
	cgroupFDs   sync.Map
	parentPipes sync.Map
	legacyUID   = func() (int, bool) {
		u, err := user.Lookup("trinetra-plugin")
		if err != nil {
			return 0, false
		}
		n, err := strconv.Atoi(u.Uid)
		return n, err == nil
	}
)

// Command builds the launcher command for s; call Started after cmd.Start and Cleanup once the process has exited.
func Command(self string, s Spec) (*exec.Cmd, error) { return command(self, s, launchJail) }

// CommandUnisolated builds the launcher command for a plugin that runs without namespaces: it only drops to s.UID/s.GID with rlimits and no_new_privs. The daemon must be root.
func CommandUnisolated(self string, s Spec) (*exec.Cmd, error) {
	return command(self, s, launchUnisolated)
}

type launchMode int

const (
	launchJail launchMode = iota
	launchProbe
	launchUnisolated
)

func command(self string, s Spec, mode launchMode) (*exec.Cmd, error) {
	probe := mode == launchProbe
	flags := uintptr(syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS | syscall.CLONE_NEWCGROUP)
	if !s.Net && !s.Listen {
		flags |= syscall.CLONE_NEWNET
	}
	if mode == launchUnisolated {
		flags = 0
	}
	attr := &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setsid: true}
	if s.UserNS && mode != launchUnisolated {
		flags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 1000, HostID: os.Getuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 1000, HostID: os.Getgid(), Size: 1}}
		attr.AmbientCaps = []uintptr{capSysAdmin, capSysChroot, capSetpcap}
	}
	attr.Cloneflags = flags
	var cg *cgroupHandle
	if !probe {
		if err := reclaimStale(s); err != nil {
			return nil, err
		}
		var cgErr error
		if cg, cgErr = applyCgroup(s); cgErr != nil && s.RequireCgroup {
			return nil, fmt.Errorf("resource limits could not be applied: %w", cgErr)
		}
	}
	if cg != nil && cg.f != nil {
		attr.UseCgroupFD = true
		attr.CgroupFD = int(cg.f.Fd())
		s.CgroupApplied = cg.limited
	}
	if mode == launchJail && !s.Listen && !s.UserNS {
		switch {
		case cg != nil && cg.f != nil:
			if err := attachBindFilter(cg.dir); err != nil && s.RequireBindFilter {
				cg.release()
				_ = removeCgroup(cg.dir)
				return nil, fmt.Errorf("bind restriction could not be applied: %w", err)
			}
		case s.RequireBindFilter:
			cg.release()
			return nil, errors.New("bind restriction could not be applied: no plugin cgroup")
		}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		cg.release()
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		cg.release()
		return nil, err
	}
	if old, ok := parentPipes.Swap(s.ID, w); ok {
		old.(*os.File).Close()
	}
	args := []string{"plugin-exec"}
	switch mode {
	case launchProbe:
		args = append(args, "--probe")
	case launchUnisolated:
		args = append(args, "--weak")
	}
	cmd := exec.Command(self, args...)
	cmd.Env = []string{SpecEnv + "=" + string(raw)}
	cmd.ExtraFiles = []*os.File{r}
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

func specOf(cmd *exec.Cmd) (Spec, bool) {
	for _, e := range cmd.Env {
		if raw, ok := strings.CutPrefix(e, SpecEnv+"="); ok {
			var s Spec
			return s, json.Unmarshal([]byte(raw), &s) == nil
		}
	}
	return Spec{}, false
}

// Started releases the descriptors the parent no longer needs after cmd.Start. On kernels without CLONE_INTO_CGROUP it moves the process into its cgroup; when that fails and the spec requires the cgroup, it kills the process and returns an error. Without cgroup limits it records the pid for stale-instance cleanup. Call it whether or not Start succeeded.
func Started(cmd *exec.Cmd) error {
	if len(cmd.ExtraFiles) > 0 && cmd.ExtraFiles[0] != nil {
		cmd.ExtraFiles[0].Close()
	}
	s, ok := specOf(cmd)
	if ok && !s.CgroupApplied && cmd.Process != nil {
		writePidFile(s, cmd.Process.Pid)
	}
	var err error
	if v, ok := cgroupFDs.LoadAndDelete(cmd); ok {
		h := v.(*cgroupHandle)
		if h.f == nil && cmd.Process != nil {
			if werr := writeCgroupProcs(h.dir, cmd.Process.Pid); werr != nil && s.RequireCgroup {
				_ = cmd.Process.Kill()
				err = fmt.Errorf("resource limits could not be applied: %w", werr)
			}
		}
		h.release()
	}
	return err
}

var writeCgroupProcs = func(dir string, pid int) error {
	return os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o644)
}

// CgroupApplied reports whether cmd, built by Command, runs under cgroup limits; false means it falls back to rlimits.
func CgroupApplied(cmd *exec.Cmd) bool {
	s, ok := specOf(cmd)
	return ok && s.CgroupApplied
}

// KillCgroup kills every process in the plugin's cgroup.
func KillCgroup(s Spec) { _ = killCgroup(filepath.Join(cgroupRoot, "trinetra-plugins", s.ID)) }

// Cleanup ends any process left in the plugin's cgroup and removes the cgroup, pidfile and launch pipe once the plugin has exited.
func Cleanup(s Spec) {
	dir := filepath.Join(cgroupRoot, "trinetra-plugins", s.ID)
	_ = killCgroup(dir)
	_ = removeCgroup(dir)
	if p := pidFilePath(s); p != "" {
		_ = os.Remove(p)
	}
	if w, ok := parentPipes.LoadAndDelete(s.ID); ok {
		w.(*os.File).Close()
	}
}

type cgroupHandle struct {
	dir string
	f   *os.File
	// limited is set when the memory, cpu and pids limits are configured; without it the directory only carries the bind filter.
	limited bool
}

func (h *cgroupHandle) release() {
	if h != nil && h.f != nil {
		h.f.Close()
		h.f = nil
	}
}

var kernelHasCgroupFD = func() bool {
	var u syscall.Utsname
	if syscall.Uname(&u) != nil {
		return false
	}
	var rel []byte
	for _, c := range u.Release {
		if c == 0 {
			break
		}
		rel = append(rel, byte(c))
	}
	var maj, min int
	if _, err := fmt.Sscanf(string(rel), "%d.%d", &maj, &min); err != nil {
		return false
	}
	return maj > 5 || maj == 5 && min >= 7
}

func cpuMax(quota string) (string, error) {
	const period = 100000
	pct, err := manifest.ParseCPUPercent(quota)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d %d", pct*period/100, period), nil
}

// applyCgroup creates the plugin's cgroup under trinetra-plugins with its limits; when the controllers are not delegated there it creates the directory alone for the bind filter (limited false), or returns nil (rlimit fallback) where the child cannot be born into it or this user cannot write trinetra-plugins or the root above it, and an error when a delegated cgroup could not be configured.
func applyCgroup(s Spec) (*cgroupHandle, error) {
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return nil, nil
	}
	cpu, err := cpuMax(s.Limits.CPUQuota)
	if err != nil {
		return nil, err
	}
	mem, err := manifest.ParseMemoryMiB(s.Limits.MemoryMax)
	if err != nil || s.Limits.TasksMax <= 0 {
		return nil, fmt.Errorf("invalid limits %+v", s.Limits)
	}
	parent := filepath.Join(cgroupRoot, "trinetra-plugins")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			return nil, nil
		}
		return nil, err
	}
	have, err := os.ReadFile(filepath.Join(parent, "cgroup.controllers"))
	if err != nil {
		return nil, err
	}
	limited := true
	for _, c := range []string{"memory", "cpu", "pids"} {
		if !strings.Contains(" "+strings.TrimSpace(string(have))+" ", " "+c+" ") {
			limited = false
		}
	}
	if !limited && !kernelHasCgroupFD() {
		return nil, nil
	}
	if limited {
		_ = os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+memory +cpu +pids"), 0o644)
	}
	dir := filepath.Join(parent, s.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			return nil, nil
		}
		return nil, err
	}
	if limited {
		for _, kv := range [][2]string{{"memory.max", strconv.FormatInt(int64(mem)<<20, 10)}, {"cpu.max", cpu}, {"pids.max", strconv.Itoa(s.Limits.TasksMax)}} {
			if err := os.WriteFile(filepath.Join(dir, kv[0]), []byte(kv[1]), 0o644); err != nil {
				_ = os.Remove(dir)
				return nil, err
			}
		}
		_ = os.WriteFile(filepath.Join(dir, "memory.swap.max"), []byte("0"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "memory.oom.group"), []byte("1"), 0o644)
	}
	if !kernelHasCgroupFD() {
		return &cgroupHandle{dir: dir, limited: limited}, nil
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	return &cgroupHandle{dir: dir, f: f, limited: limited}, nil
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
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	s := Spec{
		ID: "probe-" + hex.EncodeToString(rnd[:]), BinPath: self, UID: UIDMax, GID: UIDMax, SupGID: UIDMax, UserNS: userNS,
		DataDir: filepath.Join(tmp, "data"), RunDir: filepath.Join(tmp, "run"), HostDir: filepath.Join(tmp, "host"), RootDir: filepath.Join(tmp, "root"),
		TokenPath: filepath.Join(tmp, "token"), Limits: pluginrt.DefaultLimits, Env: []string{"PATH=/usr/bin:/bin"},
	}
	defer Cleanup(s)
	if err := os.Mkdir(s.HostDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(s.TokenPath, []byte("probe"), 0o600); err != nil {
		return err
	}
	if err := PrepareDirs(s); err != nil {
		return err
	}
	cmd, err := command(self, s, launchProbe)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Start()
	if serr := Started(cmd); err == nil {
		err = serr
	}
	if err == nil {
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		timer := time.NewTimer(probeTimeout)
		defer timer.Stop()
		select {
		case err = <-done:
		case <-timer.C:
			_ = cmd.Process.Kill()
			<-done
			return fmt.Errorf("namespace probe timed out after %s", probeTimeout)
		}
	}
	if err != nil {
		return fmt.Errorf("namespace probe: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return nil
}
