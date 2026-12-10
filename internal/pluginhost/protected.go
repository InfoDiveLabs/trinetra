package pluginhost

import "strings"

// TargetKind says what sort of object an action targets.
type TargetKind string

const (
	KindContainer TargetKind = "container"
	KindProject   TargetKind = "project"
	KindUnit      TargetKind = "unit"
	KindProcess   TargetKind = "process"
	KindGuest     TargetKind = "guest"
	KindFolder    TargetKind = "folder"
	KindHost      TargetKind = "host"
)

// Own identifies the container Trinetra itself runs in.
type Own struct {
	ContainerID string    // the container whose hostname file this process uses: its own, or the owner of the network it joined
	PIDHosts    [2]string // containers stopping which ends the process namespace Trinetra joined: pid 1's own, and its network anchor if different
	Unknown     bool
}

var protectedUnits = []string{"ssh*", "sshd*", "systemd-*", "dbus*", "getty@*", "serial-getty@*", "user@*", "NetworkManager*", "networking*", "wpa_supplicant*", "trinetra*"}

var protectedProcs = []string{"systemd", "init", "sshd", "dbus-daemon", "dbus-broker", "trinetra*"}

func globMatch(pat, name string) bool {
	if p, ok := strings.CutSuffix(pat, "*"); ok {
		return strings.HasPrefix(name, p)
	}
	return pat == name
}

func globAny(pats []string, name string) string {
	for _, p := range pats {
		if globMatch(p, name) {
			return p
		}
	}
	return ""
}

const ownUnknown = "Trinetra cannot identify its own container or rule one out; container control is off"

// ContainerFacts is what the daemon's own docker inspect reports about a target container.
type ContainerFacts struct {
	ID, HostnamePath, HostsPath, ResolvConfPath, NetworkMode, PidMode string
}

// Protected reports whether an action on name may proceed; when it may not, reason names the rule. The deny list applies to every kind.
func Protected(kind TargetKind, name string, f ContainerFacts, own Own, deny []string) (reason string, ok bool) {
	if p := globAny(deny, name); p != "" {
		return "plugins.control_deny lists " + p, false
	}
	switch kind {
	case KindUnit:
		if p := globAny(protectedUnits, name); p != "" {
			return "units matching " + p + " are protected", false
		}
	case KindProcess:
		if p := globAny(protectedProcs, name); p != "" {
			return "processes matching " + p + " are protected", false
		}
	case KindProject:
		if own.Unknown {
			return ownUnknown, false
		}
	case KindContainer:
		if own.Unknown {
			return ownUnknown, false
		}
		if !IsContainerID(f.ID) {
			return "the container id is not a full 64-character id", false
		}
		for _, h := range own.PIDHosts {
			if h != "" && f.ID == h {
				return "Trinetra runs in this container's process namespace", false
			}
		}
		if own.ContainerID == "" {
			break
		}
		if f.HostnamePath == "" && f.HostsPath == "" && f.ResolvConfPath == "" {
			return "Docker reports no hostname, hosts or resolv.conf file for this container; cannot rule out that it shares Trinetra's network", false
		}
		if f.ID == own.ContainerID || f.NetworkMode == "container:"+own.ContainerID ||
			underContainer(f.HostnamePath, own.ContainerID) || underContainer(f.HostsPath, own.ContainerID) || underContainer(f.ResolvConfPath, own.ContainerID) {
			return "this container shares Trinetra's network or is Trinetra's own container", false
		}
		if f.PidMode == "container:"+own.ContainerID {
			return "this container shares Trinetra's process namespace", false
		}
	}
	return "", true
}

// IsContainerID reports whether s is a full Docker container id: 64 lowercase hex characters.
func IsContainerID(s string) bool {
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

func underContainer(p, id string) bool {
	segs := strings.Split(p, "/")
	for i := 0; i+1 < len(segs); i++ {
		if segs[i] == "containers" && segs[i+1] == id {
			return true
		}
	}
	return false
}
