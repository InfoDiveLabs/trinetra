package trinetra

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
	"github.com/InfoDiveLabs/trinetra/internal/update"
)

func toCoreSettings(s rollout.Settings) core.RolloutSettings {
	return core.RolloutSettings{
		Mode:           s.Mode,
		Window:         core.RolloutWindow{Weekdays: append([]int(nil), s.Window.Weekdays...), From: s.Window.From, To: s.Window.To, TZ: s.Window.TZ},
		CanaryTag:      s.CanaryTag,
		CanaryCount:    s.CanaryCount,
		BatchSize:      s.BatchSize,
		SoakSec:        int64(s.Soak.D() / time.Second),
		CanarySoakSec:  int64(s.CanarySoak.D() / time.Second),
		NodeTimeoutSec: int64(s.NodeTimeout.D() / time.Second),
		MaxFailures:    s.MaxFailures,
		IncludeMaster:  s.IncludeMaster,
	}
}

func fromCoreSettings(c core.RolloutSettings) rollout.Settings {
	return rollout.Settings{
		Mode:          c.Mode,
		Window:        rollout.Window{Weekdays: append([]int(nil), c.Window.Weekdays...), From: c.Window.From, To: c.Window.To, TZ: c.Window.TZ},
		CanaryTag:     c.CanaryTag,
		CanaryCount:   c.CanaryCount,
		BatchSize:     c.BatchSize,
		Soak:          rollout.Duration(time.Duration(c.SoakSec) * time.Second),
		CanarySoak:    rollout.Duration(time.Duration(c.CanarySoakSec) * time.Second),
		NodeTimeout:   rollout.Duration(time.Duration(c.NodeTimeoutSec) * time.Second),
		MaxFailures:   c.MaxFailures,
		IncludeMaster: c.IncludeMaster,
	}
}

// resolveNode maps a node id or name to its id; the master's own id passes through.
func (e *rolloutEngine) resolveNode(ref string) (string, bool) {
	if ref == rolloutSelfID {
		return ref, true
	}
	for _, n := range e.d.nodes() {
		if !n.Self && n.ID == ref {
			return n.ID, true
		}
	}
	for _, n := range e.d.nodes() {
		if !n.Self && n.Name == ref {
			return n.ID, true
		}
	}
	return "", false
}

// SetPin caps rollouts at version; an empty version removes the pin.
func (e *rolloutEngine) SetPin(version, actor string) error {
	pin := ""
	if version != "" {
		v, err := update.ParseVersion(version)
		if err != nil {
			return err
		}
		pin = v.String()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.usable(); err != nil {
		return err
	}
	if err := e.d.store.Mutate(func(st *rolloutState) error { st.Pin = pin; return nil }); err != nil {
		return err
	}
	action, detail := "fleet.rollout.pin", pin
	if pin == "" {
		action, detail = "fleet.rollout.unpin", ""
	}
	e.d.audit(actor, action, "pin", detail, e.d.now().Unix())
	return nil
}

// SetHold holds or releases a node (id or name) or "tag:<name>" for rollouts.
func (e *rolloutEngine) SetHold(target, reason, actor string, hold bool) error {
	key := target
	if tag, ok := strings.CutPrefix(target, "tag:"); ok {
		if !rollout.ValidTag(tag) {
			return fmt.Errorf("tag %q is not a valid tag", tag)
		}
	} else {
		id, ok := e.resolveNode(target)
		if !ok {
			return fmt.Errorf("node %q: %w", target, core.ErrNoSuchNode)
		}
		if id == rolloutSelfID {
			return errors.New("the master cannot be held; set include_master=false instead")
		}
		key = id
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.usable(); err != nil {
		return err
	}
	now := e.d.now().Unix()
	if err := e.d.store.Mutate(func(st *rolloutState) error {
		if hold {
			if st.Holds == nil {
				st.Holds = rollout.Holds{}
			}
			st.Holds[key] = rollout.Hold{Reason: reason, By: actor, At: now}
			return nil
		}
		if _, ok := st.Holds[key]; !ok {
			return fmt.Errorf("no hold on %q: %w", target, core.ErrNotFound)
		}
		delete(st.Holds, key)
		return nil
	}); err != nil {
		return err
	}
	action := "fleet.rollout.release"
	if hold {
		action = "fleet.rollout.hold"
	}
	e.d.audit(actor, action, key, reason, now)
	return nil
}

// Start creates a manual rollout, resolving an empty version to the newest released one and
// an empty channel to the channel whose pointer names the version.
func (e *rolloutEngine) Start(spec core.RolloutSpec, actor string) (rollout.Rollout, error) {
	st, err := e.usable()
	if err != nil {
		return rollout.Rollout{}, err
	}
	if spec.Channel != "" && spec.Channel != "stable" && spec.Channel != "beta" {
		return rollout.Rollout{}, fmt.Errorf("channel %q must be stable or beta", spec.Channel)
	}
	version, channel := spec.Version, spec.Channel
	if version == "" {
		version, channel = latestRelease(st.Channels, spec.Channel)
		if version == "" {
			return rollout.Rollout{}, errors.New("no release is known yet; run a release check first")
		}
	}
	v, err := update.ParseVersion(version)
	if err != nil {
		return rollout.Rollout{}, err
	}
	if channel == "" {
		for _, ch := range []string{"stable", "beta"} {
			if rec := st.Channels[ch]; rec.Error == "" && rec.Version != "" {
				if pv, err := update.ParseVersion(rec.Version); err == nil && update.CompareVersions(pv, v) == 0 {
					channel = ch
					break
				}
			}
		}
	}
	if channel == "" {
		return rollout.Rollout{}, fmt.Errorf("version %s is not named by a channel pointer; pass a channel (stable or beta)", v)
	}
	return e.Create(v.String(), channel, actor, false)
}

func latestRelease(chs map[string]ChannelRecord, only string) (version, channel string) {
	var best update.Version
	for _, ch := range []string{"stable", "beta"} {
		rec := chs[ch]
		if rec.Error != "" || rec.Version == "" || (only != "" && only != ch) {
			continue
		}
		v, err := update.ParseVersion(rec.Version)
		if err != nil {
			continue
		}
		if channel == "" || update.CompareVersions(v, best) > 0 {
			version, channel, best = v.String(), ch, v
		}
	}
	return version, channel
}

func rolloutView(r rollout.Rollout, cached bool) core.RolloutView {
	v := core.RolloutView{ID: r.ID, Version: r.Version, Channel: r.Channel, Auto: r.Auto, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
		StartedAt: r.StartedAt, Phase: string(r.Phase), Paused: r.Paused, PauseReason: r.PauseReason, PausedBy: r.PausedBy, PausedAt: r.PausedAt,
		Failures: r.Failures, Cached: cached}
	count := func(s rollout.NodeState) {
		if s == rollout.NodeSkipped {
			return
		}
		v.Total++
		if s == rollout.NodeHealthy {
			v.Healthy++
		}
	}
	for _, n := range r.Nodes {
		count(n.State)
	}
	if r.Self != nil {
		count(r.Self.State)
	}
	return v
}

func groupLabel(r *rollout.Rollout, id string) string {
	if id == rolloutSelfID {
		if r.Self != nil {
			return "master"
		}
		return ""
	}
	for _, c := range r.Canary {
		if c == id {
			return "canary"
		}
	}
	for i, b := range r.Batches {
		for _, c := range b {
			if c == id {
				return fmt.Sprintf("batch %d", i+1)
			}
		}
	}
	return ""
}

// View assembles the Updates page and `fleet rollout status` data.
func (e *rolloutEngine) View() core.FleetUpdatesView {
	st := e.d.store.Snapshot()
	now := e.d.now()
	v := core.FleetUpdatesView{Settings: toCoreSettings(st.Settings), Pin: st.Pin}
	if err := e.d.store.Inert(); err != nil {
		v.Error = err.Error()
	}
	v.WindowOpen = st.Settings.Window.Open(now)
	if !v.WindowOpen {
		if t, ok := st.Settings.Window.NextOpen(now); ok {
			v.NextOpen = t.Unix()
		}
	}
	targets := make([]string, 0, len(st.Holds))
	for t := range st.Holds {
		targets = append(targets, t)
	}
	sort.Strings(targets)
	for _, t := range targets {
		h := st.Holds[t]
		v.Holds = append(v.Holds, core.RolloutHoldView{Target: t, Reason: h.Reason, By: h.By, At: h.At})
	}

	in := e.inputs(st)
	var cache rolloutCache
	if st.Active != nil || len(st.Channels) > 0 {
		if c, err := e.d.cache(); err == nil {
			cache = c
		}
	}
	arches := rolloutArches(in.Nodes)
	for _, ch := range []string{"stable", "beta"} {
		rec, ok := st.Channels[ch]
		if !ok {
			continue
		}
		cv := core.RolloutChannelView{Channel: ch, Version: rec.Version, Issued: rec.Issued, CheckedAt: rec.CheckedAt, Error: rec.Error}
		if cache != nil && rec.Version != "" && rec.Error == "" {
			cv.Cached = cache.Has(rec.Version, arches)
		}
		v.Channels = append(v.Channels, cv)
	}
	v.Available, v.AvailableCh = latestRelease(st.Channels, "")

	rel := in.Release
	if st.Active != nil {
		v.Active = new(core.RolloutView)
		*v.Active = rolloutView(*st.Active, in.Cached)
		if b := rollout.ResumeBlock(*st.Active); b != nil && st.Active.Paused {
			v.Active.ResumeBlocked = b.Message(e.nodeName)
		}
	} else if v.Available != "" {
		rel = rollout.ReleaseInfo{Version: v.Available, Channel: v.AvailableCh}
		if cache != nil && cache.Has(v.Available, arches) {
			if m, err := cache.Manifest(v.Available); err == nil {
				rel.MinUpgradeFrom = m.MinUpgradeFrom
			}
		}
	}
	for _, h := range st.History {
		v.History = append(v.History, core.RolloutHistoryView{ID: h.ID, Version: h.Version, Channel: h.Channel, Outcome: string(h.Outcome),
			CreatedBy: h.CreatedBy, CreatedAt: h.CreatedAt, FinishedAt: h.FinishedAt, Healthy: h.Healthy, Failed: h.Failed, Skipped: h.Skipped})
	}

	for _, n := range in.Nodes {
		nv := core.RolloutNodeView{ID: n.ID, Name: n.Name, Tags: n.Tags, Self: n.Self, Link: n.Link}
		if r := n.Report; r != nil {
			nv.Reported, nv.Arch, nv.Channel, nv.Accept, nv.Running = true, r.Arch, r.Channel, r.Accept || n.Self, r.Running
		}
		_, nv.Held = st.Holds[n.ID]
		if !nv.Held {
			for _, t := range n.Tags {
				if _, ok := st.Holds["tag:"+t]; ok {
					nv.Held = true
				}
			}
		}
		var rec *rollout.NodeRecord
		if a := st.Active; a != nil {
			nv.Group = groupLabel(a, n.ID)
			if n.Self && a.Self != nil {
				rec = &rollout.NodeRecord{State: a.Self.State, Reason: a.Self.Reason, Skip: a.Self.Skip, OfferedAt: a.Self.StartedAt, DoneAt: a.Self.DoneAt}
			} else if !n.Self {
				rec = a.Nodes[n.ID]
			}
		}
		if rec != nil {
			nv.State, nv.Skip, nv.Reason, nv.Attempts, nv.OfferedAt, nv.DoneAt = string(rec.State), string(rec.Skip), rec.Reason, rec.Attempts, rec.OfferedAt, rec.DoneAt
		} else if rel.Version != "" {
			nv.Skip = string(rollout.Eligibility(rel, n, st.Holds))
		}
		v.Nodes = append(v.Nodes, nv)
	}
	sort.SliceStable(v.Nodes, func(i, j int) bool {
		if v.Nodes[i].Self != v.Nodes[j].Self {
			return v.Nodes[i].Self
		}
		return v.Nodes[i].Name < v.Nodes[j].Name
	})
	return v
}
