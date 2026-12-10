package trinetra

// PluginsShareDaemonUID reports whether plugins can run under the daemon's uid euid: a non-root daemon runs them as itself, unjailed or mapped by the user-namespace tier.
func PluginsShareDaemonUID(euid int) bool { return euid != 0 }

// composeOwnerUID is the uid besides root that may own files a compose update reads; 0 when that uid would be writable by plugins.
func composeOwnerUID(euid int) int {
	if PluginsShareDaemonUID(euid) {
		return 0
	}
	return euid
}
