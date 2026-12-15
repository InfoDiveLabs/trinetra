package pluginrt

import "errors"

// Tier is the isolation level a host can give plugins.
type Tier string

const (
	TierSystemd Tier = "systemd"
	TierNSRoot  Tier = "namespaces-root"
	TierNSUser  Tier = "namespaces-user"
	TierNone    Tier = "none"
)

// Rank orders tiers by strength: systemd 3, namespaces-root 2, namespaces-user 1, none 0.
func (t Tier) Rank() int {
	switch t {
	case TierSystemd:
		return 3
	case TierNSRoot:
		return 2
	case TierNSUser:
		return 1
	}
	return 0
}

// ErrNoIsolation means the host cannot isolate plugins and the admin has not opted in to running them unisolated.
var ErrNoIsolation = errors.New("not started: this host cannot isolate plugins")
