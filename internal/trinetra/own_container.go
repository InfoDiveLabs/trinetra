package trinetra

import (
	"os"
	"path"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
)

var ownAnchors = map[string]bool{"/etc/hostname": true, "/etc/hosts": true, "/etc/resolv.conf": true}

var detectOwnContainer = func() pluginhost.Own { return ownContainer(osFS{}, pathExists) }

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// ownContainer identifies the Docker container the daemon runs in; any doubt gives Unknown, never a guessed id.
func ownContainer(fs FileSource, exists func(string) bool) pluginhost.Own {
	unknown := pluginhost.Own{Unknown: true}
	mi, err := fs.Read("/proc/self/mountinfo")
	if err != nil {
		return unknown
	}
	mids, anchored, ok := mountinfoIDs(string(mi))
	if !ok || len(mids) > 1 {
		return unknown
	}
	cg, err := fs.Read("/proc/self/cgroup")
	if err != nil {
		return unknown
	}
	cids, ok := cgroupIDs(string(cg))
	if !ok || len(cids) > 1 {
		return unknown
	}
	for id := range mids {
		for cid := range cids {
			if cid != id {
				return unknown
			}
		}
		return pluginhost.Own{ContainerID: id}
	}
	for cid := range cids {
		return pluginhost.Own{ContainerID: cid}
	}
	if anchored || exists("/.dockerenv") || exists("/run/.containerenv") {
		return unknown
	}
	return pluginhost.Own{}
}

func mountinfoIDs(s string) (ids map[string]bool, anchored, ok bool) {
	ids = map[string]bool{}
	for line := range strings.Lines(s) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) < 5 {
			return nil, false, false
		}
		mp := f[4]
		if !ownAnchors[mp] {
			continue
		}
		anchored = true
		root := f[3]
		dir, file := path.Split(root)
		dir, id := path.Split(strings.TrimSuffix(dir, "/"))
		if file == path.Base(mp) && isContainerID(id) && path.Base(dir) == "containers" {
			ids[id] = true
		}
	}
	return ids, anchored, true
}

func cgroupIDs(s string) (map[string]bool, bool) {
	ids := map[string]bool{}
	for line := range strings.Lines(s) {
		line = strings.TrimRight(line, "\n")
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			return nil, false
		}
		segs := strings.Split(parts[2], "/")
		for i, seg := range segs {
			if seg == "docker" && i+1 < len(segs) && isContainerID(segs[i+1]) {
				ids[segs[i+1]] = true
			}
			if id, ok := strings.CutPrefix(seg, "docker-"); ok {
				if id, ok = strings.CutSuffix(id, ".scope"); ok && isContainerID(id) {
					ids[id] = true
				}
			}
		}
	}
	return ids, true
}

func isContainerID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
