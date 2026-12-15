// Package rollout is the pure policy core of fleet staged rollouts: settings, the
// maintenance window, planning and the rollout state machine. It performs no I/O and
// reads no clock; callers inject both.
package rollout
