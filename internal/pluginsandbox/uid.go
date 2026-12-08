package pluginsandbox

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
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

// SystemUIDInUse reports whether uid appears in /etc/passwd or owns a running process.
func SystemUIDInUse(uid int) bool {
	return passwdHasUID("/etc/passwd", uid) || procOwnedBy("/proc", uid)
}

func passwdHasUID(path string, uid int) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), ":")
		if len(parts) > 2 {
			if n, err := strconv.Atoi(parts[2]); err == nil && n == uid {
				return true
			}
		}
	}
	return false
}

func procOwnedBy(root string, uid int) bool {
	ents, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) == uid {
			return true
		}
	}
	return false
}
