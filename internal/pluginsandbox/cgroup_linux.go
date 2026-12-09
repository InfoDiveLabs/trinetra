//go:build linux

package pluginsandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

// CgroupLimitsAvailable reports whether this host gives plugins real cgroup limits, by creating and removing a throwaway limited cgroup.
func CgroupLimitsAvailable() bool {
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return false
	}
	s := Spec{ID: "probe-" + hex.EncodeToString(rnd[:]), Limits: pluginrt.DefaultLimits}
	h, err := applyCgroup(s)
	if err != nil || h == nil {
		return false
	}
	h.release()
	_ = removeCgroup(h.dir)
	return h.limited
}

// moveSelfToLeaf moves this process (every thread) into <root>/trinetra-daemon when it runs directly in the root cgroup, because cgroup v2 refuses controllers for a cgroup that holds processes.
func moveSelfToLeaf() error {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	var own string
	for _, l := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(l, "0::"); ok {
			own = filepath.Join("/sys/fs/cgroup", p)
		}
	}
	if own != filepath.Clean(cgroupRoot) {
		return fmt.Errorf("the daemon runs in %q, not in the cgroup root", own)
	}
	leaf := filepath.Join(cgroupRoot, "trinetra-daemon")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(leaf, "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0o644)
}

// RemoveStaleProbeCgroups removes the empty probe-<hex> cgroups a limits probe left when its process died.
func RemoveStaleProbeCgroups() {
	parent := filepath.Join(cgroupRoot, "trinetra-plugins")
	ents, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range ents {
		h, ok := strings.CutPrefix(e.Name(), "probe-")
		if _, herr := hex.DecodeString(h); !ok || !e.IsDir() || len(h) != 8 || herr != nil {
			continue
		}
		_ = os.Remove(filepath.Join(parent, e.Name()))
	}
}

// DelegateCgroup creates the trinetra-plugins cgroup and enables the memory, cpu and pids controllers for it, so plugins get real limits; it returns every step that failed and does nothing when cgroup v2 is not mounted.
func DelegateCgroup() error {
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return nil
	}
	var errs []string
	moved := false
	have, _ := os.ReadFile(filepath.Join(cgroupRoot, "cgroup.subtree_control"))
	enabled := " " + strings.Join(strings.Fields(string(have)), " ") + " "
	for _, c := range []string{"memory", "cpu", "pids"} {
		if strings.Contains(enabled, " "+c+" ") {
			continue
		}
		err := os.WriteFile(filepath.Join(cgroupRoot, "cgroup.subtree_control"), []byte("+"+c), 0o644)
		if errors.Is(err, syscall.EBUSY) && !moved {
			moved = true
			if merr := moveSelfToLeaf(); merr != nil {
				errs = append(errs, "move the daemon out of the root cgroup: "+merr.Error())
			} else {
				err = os.WriteFile(filepath.Join(cgroupRoot, "cgroup.subtree_control"), []byte("+"+c), 0o644)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("enable %s in the root cgroup: %v", c, err))
		}
	}
	parent := filepath.Join(cgroupRoot, "trinetra-plugins")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		errs = append(errs, err.Error())
	} else if err := os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+memory +cpu +pids"), 0o644); err != nil {
		errs = append(errs, fmt.Sprintf("enable controllers in %s: %v", parent, err))
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
