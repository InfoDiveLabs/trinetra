// Package pluginsandbox holds the Linux isolation primitives used to jail plugins.
// Weak mode stages the token from root into the plugin-owned run dir with O_EXCL|O_NOFOLLOW: an accepted exception to the rule that the plugin never owns what the daemon writes.
// In tier 3 the daemon's supplementary groups survive and abstract-socket peer credentials match the daemon user.
package pluginsandbox
