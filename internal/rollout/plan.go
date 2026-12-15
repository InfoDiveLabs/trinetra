package rollout

import (
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/update"
)

// PlanResult is the frozen plan of a rollout: the master's own stage, the canary group,
// the ordered batches and every node left out with its reason.
type PlanResult struct {
	Self    SelfStage
	Canary  []string
	Batches [][]string
	Skipped map[string]SkipReason
}

// Eligibility returns why a node cannot take release rel, or SkipNone.
func Eligibility(rel ReleaseInfo, n NodeInput, holds Holds) SkipReason {
	if n.Revoked {
		return SkipRevoked
	}
	r := n.Report
	if r == nil {
		return SkipUnsupported
	}
	running, err := update.ParseVersion(r.Running)
	if err != nil {
		return SkipUnsupported
	}
	if !n.Self && !r.Accept {
		return SkipRefuses
	}
	if !update.ChannelAccepts(r.Channel, rel.Channel) {
		return SkipChannel
	}
	if !n.Self && held(n, holds) {
		return SkipHeld
	}
	if min, err := update.ParseVersion(rel.MinUpgradeFrom); err == nil && update.CompareVersions(running, min) < 0 {
		return SkipBlocked
	}
	target, err := update.ParseVersion(rel.Version)
	if err != nil {
		return SkipUnsupported
	}
	if update.CompareVersions(running, target) >= 0 {
		return SkipCurrent
	}
	if floor, err := update.ParseVersion(r.Floor); err == nil && update.CompareVersions(floor, target) >= 0 {
		return SkipCurrent
	}
	for _, b := range r.Bad {
		if v, err := update.ParseVersion(b); err == nil && update.CompareVersions(v, target) == 0 {
			return SkipBad
		}
	}
	return SkipNone
}

func held(n NodeInput, holds Holds) bool {
	if _, ok := holds[n.ID]; ok {
		return true
	}
	for _, t := range n.Tags {
		if _, ok := holds["tag:"+t]; ok {
			return true
		}
	}
	return false
}

func hasTag(n NodeInput, tag string) bool {
	for _, t := range n.Tags {
		if strings.EqualFold(t, tag) {
			return true
		}
	}
	return false
}

// BatchSizeFor returns the node count of a batch given the nodes remaining at plan time.
// A percentage rounds up, with a minimum of 1.
func BatchSizeFor(spec string, remaining int) int {
	n, pct, err := ParseBatchSize(spec)
	if err != nil {
		return 1
	}
	if pct {
		n = (remaining*n + 99) / 100
	}
	if n < 1 {
		n = 1
	}
	return n
}

// Plan decides the master stage, the canary group and the batches for a release. It is
// deterministic: nodes are ordered by (name, id).
func Plan(rel ReleaseInfo, nodes []NodeInput, s Settings, holds Holds) PlanResult {
	out := PlanResult{Skipped: map[string]SkipReason{}, Self: SelfStage{Reason: SkipExcluded}}
	sorted := append([]NodeInput(nil), nodes...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Name != sorted[j].Name {
			return sorted[i].Name < sorted[j].Name
		}
		return sorted[i].ID < sorted[j].ID
	})
	var eligible []NodeInput
	for _, n := range sorted {
		if n.Self {
			switch reason := Eligibility(rel, n, holds); {
			case !s.IncludeMaster:
				out.Self = SelfStage{Reason: SkipExcluded}
			case reason != SkipNone:
				out.Self = SelfStage{Reason: reason}
			default:
				out.Self = SelfStage{Run: true}
			}
			continue
		}
		if reason := Eligibility(rel, n, holds); reason != SkipNone {
			out.Skipped[n.ID] = reason
			continue
		}
		eligible = append(eligible, n)
	}

	var rest []string
	for _, n := range eligible {
		if hasTag(n, s.CanaryTag) {
			out.Canary = append(out.Canary, n.ID)
		}
	}
	if len(out.Canary) == 0 {
		for i := 0; i < len(eligible) && i < s.CanaryCount; i++ {
			out.Canary = append(out.Canary, eligible[i].ID)
		}
	}
	inCanary := map[string]bool{}
	for _, id := range out.Canary {
		inCanary[id] = true
	}
	for _, n := range eligible {
		if !inCanary[n.ID] {
			rest = append(rest, n.ID)
		}
	}
	size := BatchSizeFor(s.BatchSize, len(rest))
	for len(rest) > 0 {
		k := min(size, len(rest))
		out.Batches = append(out.Batches, rest[:k:k])
		rest = rest[k:]
	}
	return out
}
