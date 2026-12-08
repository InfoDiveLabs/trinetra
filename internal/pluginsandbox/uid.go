package pluginsandbox

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Per-plugin UID range reserved for jailed plugins.
const (
	UIDMin = 64900
	UIDMax = 65499
)

// AllocateUID returns the lowest uid in the reserved range for which used is false.
func AllocateUID(used func(uid int) bool) (int, error) {
	for uid := UIDMin; uid <= UIDMax; uid++ {
		if !used(uid) {
			return uid, nil
		}
	}
	return 0, fmt.Errorf("pluginsandbox: no free plugin uid in %d-%d", UIDMin, UIDMax)
}

// SystemUIDInUse reports whether id appears as a uid in /etc/passwd or a gid in /etc/group, or is the real uid or gid of a running process.
func SystemUIDInUse(id int) bool {
	return fileHasID("/etc/passwd", id) || fileHasID("/etc/group", id) || procHasID("/proc", id)
}

// fileHasID reports whether the third colon-separated field of any line of a passwd or group file equals id.
func fileHasID(path string, id int) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) > 2 {
			if n, err := strconv.Atoi(parts[2]); err == nil && n == id {
				return true
			}
		}
	}
	return false
}

func procHasID(root string, id int) bool {
	for _, pid := range procPIDs(root) {
		if u, ok := procRealID(root, pid, "Uid"); ok && u == id {
			return true
		}
		if g, ok := procRealID(root, pid, "Gid"); ok && g == id {
			return true
		}
	}
	return false
}

// procRealID returns the real uid or gid ("Uid" or "Gid") from /proc/<pid>/status; the directory owner is root for non-dumpable processes.
func procRealID(procRoot string, pid int, key string) (int, bool) {
	b, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f, ok := strings.CutPrefix(l, key+":"); ok {
			if fs := strings.Fields(f); len(fs) > 0 {
				n, err := strconv.Atoi(fs[0])
				return n, err == nil
			}
		}
	}
	return 0, false
}

func procPIDs(procRoot string) []int {
	ents, _ := os.ReadDir(procRoot)
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, n)
		}
	}
	return out
}
