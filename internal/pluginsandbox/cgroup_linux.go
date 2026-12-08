//go:build linux

package pluginsandbox

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	return true
}

// DelegateCgroup creates the trinetra-plugins cgroup and enables the memory, cpu and pids controllers for it, so plugins get real limits; it returns every step that failed and does nothing when cgroup v2 is not mounted.
func DelegateCgroup() error {
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return nil
	}
	var errs []string
	have, _ := os.ReadFile(filepath.Join(cgroupRoot, "cgroup.subtree_control"))
	enabled := " " + strings.Join(strings.Fields(string(have)), " ") + " "
	for _, c := range []string{"memory", "cpu", "pids"} {
		if strings.Contains(enabled, " "+c+" ") {
			continue
		}
		if err := os.WriteFile(filepath.Join(cgroupRoot, "cgroup.subtree_control"), []byte("+"+c), 0o644); err != nil {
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
