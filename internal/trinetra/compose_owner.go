package trinetra

// PluginsShareDaemonUID reports whether plugins can run under the daemon's uid euid: a non-root daemon runs them as itself, unjailed or mapped by the user-namespace tier. Because of it, and because a root daemon's euid is 0, compose files an update reads must be owned by root.
func PluginsShareDaemonUID(euid int) bool { return euid != 0 }
