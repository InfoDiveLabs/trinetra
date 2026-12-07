package trinetra

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
	"github.com/InfoDiveLabs/trinetra/internal/update"
	"github.com/InfoDiveLabs/trinetra/internal/version"
)

const updateReportProto = 1

// updateReporter builds the update posture a child sends on every live tick.
type updateReporter struct {
	cfg     func() *config.Config
	paths   updatePaths
	running func() string
	// offer returns the record of the last rollout offer, or nil.
	offer func() *fleet.OfferReport
}

func newUpdateReporter(cfg func() *config.Config) *updateReporter {
	return &updateReporter{cfg: cfg, paths: defaultUpdatePaths(), running: version.String}
}

// Report returns the child's current update posture; it never fails, a missing or
// unreadable state file just means no floor, pending update or result.
func (r *updateReporter) Report() *fleet.UpdateReport {
	c := r.cfg()
	rep := &fleet.UpdateReport{
		Proto:   updateReportProto,
		Arch:    runtime.GOARCH,
		Channel: c.UpdateChannel(),
		Accept:  c.UpdateFleetRollout() != "refuse",
		Running: strings.TrimPrefix(r.running(), "v"),
	}
	for _, name := range updateBinaries {
		if fi, err := os.Stat(filepath.Join(r.paths.BinDir, name)); err == nil && fi.Mode().IsRegular() {
			rep.Binaries = append(rep.Binaries, name)
		}
	}
	if st, err := update.LoadState(r.paths.dir()); err == nil {
		rep.Floor = st.Floor
		rep.Bad = st.Bad
		if p := st.Pending; p != nil {
			rep.Pending = &fleet.UpdatePendingReport{Version: p.Version, Phase: p.Phase, Origin: p.Origin}
		}
		if l := st.Last; l != nil {
			rep.Last = &fleet.UpdateResultReport{Version: l.Version, From: l.From, Outcome: l.Outcome, Detail: l.Detail, At: l.At, Origin: l.Origin}
		}
	}
	if r.offer != nil {
		rep.Offer = r.offer()
	}
	return rep
}
