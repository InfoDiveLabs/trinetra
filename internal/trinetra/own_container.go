package trinetra

import (
	"errors"
	"os"
	"path"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
)

var ownAnchors = map[string]bool{"/etc/hostname": true, "/etc/hosts": true, "/etc/resolv.conf": true}

var detectOwnContainer = func() (pluginhost.Own, string) { return detectOwn(osFS{}, pathExists) }

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, os.ErrNotExist)
}

// ownContainer identifies the Docker container whose hostname file the daemon uses; any doubt gives Unknown, never a guessed id.
func ownContainer(fs FileSource, exists func(string) bool) pluginhost.Own {
	own, _ := detectOwn(fs, exists)
	return own
}

const (
	ownOff         = "; container control is off"
	ownInContainer = "Trinetra runs in a container it cannot identify" + ownOff
	ownDoubt       = "could not tell whether Trinetra runs in a container" + ownOff
)

func detectOwn(fs FileSource, exists func(string) bool) (pluginhost.Own, string) {
	unknown := pluginhost.Own{Unknown: true}
	inContainer, doubt := ownInContainer, ownDoubt
	mi, err := fs.Read("/proc/self/mountinfo")
	if err != nil {
		return unknown, doubt + ": " + err.Error()
	}
	mids, anchors, ok := mountinfoIDs(string(mi))
	if !ok {
		return unknown, doubt + ": unreadable mountinfo"
	}
	if len(mids) > 1 {
		return unknown, inContainer
	}
	cg, err := fs.Read("/proc/self/cgroup")
	if err != nil {
		return unknown, doubt + ": " + err.Error()
	}
	cids, ok := cgroupIDs(string(cg))
	if !ok || len(cids) > 1 {
		return unknown, inContainer
	}
	for id := range mids {
		for cid := range cids {
			if cid != id {
				return unknown, "Trinetra uses the hostname file of container " + id[:12] + " but its cgroup names container " + cid[:12] +
					": most likely it shares the network of container " + id[:12] + " and the host's cgroup namespace, so it cannot tell which container it is" + ownOff
			}
		}
		return withPIDHost(fs, pluginhost.Own{ContainerID: id}, "Trinetra uses the hostname file of container "+id+" (its own, or the owner of the network it joined)")
	}
	dockerenv := exists("/.dockerenv")
	for cid := range cids {
		if len(anchors) == 0 && !dockerenv {
			return unknown, inContainer
		}
		return withPIDHost(fs, pluginhost.Own{ContainerID: cid}, "Trinetra runs in container "+cid)
	}
	if anchors["/etc/hostname"] || dockerenv || exists("/run/.containerenv") {
		return unknown, inContainer
	}
	if len(anchors) > 0 {
		return unknown, doubt
	}
	return pluginhost.Own{}, "Trinetra is not in a container"
}

// withPIDHost names the containers whose stop would end the process namespace Trinetra joined (docker run --pid container:X): pid 1's container from its cgroup, and the network anchor its hostname file names when that differs.
func withPIDHost(fs FileSource, own pluginhost.Own, msg string) (pluginhost.Own, string) {
	const doubt = "could not tell whose process namespace Trinetra runs in; container control is off"
	cg, err := fs.Read("/proc/1/cgroup")
	if err != nil {
		return pluginhost.Own{Unknown: true}, doubt
	}
	byCgroup := pid1CgroupIDs(string(cg))
	byMount := map[string]bool{}
	if mi, err := fs.Read("/proc/1/mountinfo"); err == nil {
		ids, _, ok := mountinfoIDs(string(mi))
		if !ok {
			return pluginhost.Own{Unknown: true}, doubt
		}
		byMount = ids
	}
	var hosts []string
	for _, ids := range []map[string]bool{byCgroup, byMount} {
		delete(ids, own.ContainerID)
		if len(ids) > 1 {
			return pluginhost.Own{Unknown: true}, doubt
		}
		for id := range ids {
			if len(hosts) == 0 || hosts[0] != id {
				hosts = append(hosts, id)
			}
		}
	}
	if len(hosts) == 0 {
		return own, msg
	}
	copy(own.PIDHosts[:], hosts)
	return own, msg + "; it runs in the process namespace of container " + strings.Join(hosts, ", which joined the network of container ")
}

func pid1CgroupIDs(s string) map[string]bool {
	ids := map[string]bool{}
	for line := range strings.Lines(s) {
		parts := strings.SplitN(strings.TrimRight(line, "\n"), ":", 3)
		if len(parts) != 3 {
			continue
		}
		for _, seg := range strings.Split(parts[2], "/") {
			if id, ok := strings.CutPrefix(seg, "docker-"); ok {
				seg = strings.TrimSuffix(id, ".scope")
			}
			if pluginhost.IsContainerID(seg) {
				ids[seg] = true
			}
		}
	}
	return ids
}

func mountinfoIDs(s string) (ids, anchors map[string]bool, ok bool) {
	ids, anchors = map[string]bool{}, map[string]bool{}
	for line := range strings.Lines(s) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) < 5 {
			return nil, nil, false
		}
		mp := f[4]
		if !ownAnchors[mp] {
			continue
		}
		anchors[mp] = true
		dir, file := path.Split(f[3])
		dir, id := path.Split(strings.TrimSuffix(dir, "/"))
		if file == path.Base(mp) && pluginhost.IsContainerID(id) && path.Base(dir) == "containers" {
			ids[id] = true
		}
	}
	return ids, anchors, true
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
			id, isDocker := "", false
			if seg == "docker" && i+1 < len(segs) {
				id, isDocker = segs[i+1], true
			} else if rest, ok := strings.CutPrefix(seg, "docker-"); ok && strings.HasSuffix(rest, ".scope") {
				id, isDocker = strings.TrimSuffix(rest, ".scope"), true
			}
			if !isDocker {
				continue
			}
			if !pluginhost.IsContainerID(id) {
				return nil, false
			}
			ids[id] = true
		}
	}
	return ids, true
}
