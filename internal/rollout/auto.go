package rollout

import "github.com/InfoDiveLabs/trinetra/internal/update"

// Decide picks the release an auto-mode master should roll out next. pointers maps a
// channel to the version its verified pointer names. A non-nil create is the release to
// start; supersede says the active catchup rollout must be superseded first. A paused or
// still-running rollout is never replaced. A version in aborted is never chosen.
func Decide(mode string, pointers map[string]string, active *Rollout, nodes []NodeInput, pin string, aborted map[string]bool) (create *ReleaseChoice, supersede bool) {
	if mode != ModeAuto {
		return nil, false
	}
	var activeVersion *update.Version
	if active != nil && !active.Phase.Terminal() {
		if active.Paused || active.Phase != PhaseCatchup {
			return nil, false
		}
		v, err := update.ParseVersion(active.Version)
		if err != nil {
			return nil, false
		}
		activeVersion = &v
	}
	var pinV *update.Version
	if pin != "" {
		v, err := update.ParseVersion(pin)
		if err != nil {
			return nil, false
		}
		pinV = &v
	}

	var best *ReleaseChoice
	var bestV update.Version
	for _, ch := range []string{"stable", "beta"} {
		raw, ok := pointers[ch]
		if !ok {
			continue
		}
		v, err := update.ParseVersion(raw)
		if err != nil {
			continue
		}
		if pinV != nil && update.CompareVersions(v, *pinV) > 0 {
			v = *pinV
		}
		if aborted[v.String()] {
			continue
		}
		if !anyEligible(v.String(), ch, nodes) {
			continue
		}
		if best == nil || update.CompareVersions(v, bestV) > 0 {
			best, bestV = &ReleaseChoice{Version: v.String(), Channel: ch}, v
		}
	}
	if best == nil {
		return nil, false
	}
	if activeVersion != nil {
		if update.CompareVersions(bestV, *activeVersion) <= 0 {
			return nil, false
		}
		return best, true
	}
	return best, false
}

func anyEligible(version, channel string, nodes []NodeInput) bool {
	rel := ReleaseInfo{Version: version, Channel: channel}
	for _, n := range nodes {
		if Eligibility(rel, n, nil) == SkipNone {
			return true
		}
	}
	return false
}
