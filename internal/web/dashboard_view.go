package web

import (
	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// DashboardView and its nested types moved to internal/core/dto.go so both this package.
type DashboardView = protocol.DashboardView
type ProcessCounts = protocol.ProcessCounts
type ContainerView = protocol.ContainerView
type DiskView = protocol.DiskView
type NetIfaceView = protocol.NetIfaceView

// dashboardTopN bounds TopCPUContainers/TopMemContainers (the dashboard's 4-row "Top
// containers" hbar panels).
const dashboardTopN = 4

// DiskCriticalPct is the usage percentage at/above which a mount counts toward
// DashboardView.DisksCritical and renders with the "crit" meter/led color.
const DiskCriticalPct = core.DiskCriticalPct

// DiskWarnPct is the warn-level counterpart to DiskCriticalPct, same display-only caveat.
const DiskWarnPct = core.DiskWarnPct
