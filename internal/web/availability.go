package web

import (
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// AvailabilityBlock, Availability, and ComputeAvailability moved to
// internal/core/availability.go.
type AvailabilityBlock = protocol.AvailabilityBlock
type Availability = protocol.Availability

// ComputeAvailability builds the last-24h Availability ending at now (Unix seconds) from
// store's downtime events.
func ComputeAvailability(store EventsStore, now int64) Availability {
	return core.ComputeAvailability(store, now)
}
