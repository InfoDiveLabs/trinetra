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
	ContainerID string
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

// Protected reports whether an action on name may proceed; when it may not, reason names the rule. The deny list applies to every kind.
func Protected(kind TargetKind, name, id string, own Own, deny []string) (reason string, ok bool) {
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
	case KindContainer:
		if own.Unknown {
			return "Trinetra runs in a container it cannot identify; container control is off", false
		}
		if own.ContainerID != "" && own.ContainerID == id {
			return "this is the container Trinetra runs in", false
		}
	}
	return "", true
}
