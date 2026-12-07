package trinetra

import (
	"context"
	"fmt"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/rollout"
)

var _ core.RolloutAPI = fleetAPIImpl{}

func (f fleetAPIImpl) rolloutEngine() (*rolloutEngine, error) {
	m, err := f.requireMaster()
	if err != nil {
		return nil, err
	}
	if m.rollout == nil {
		return nil, core.ErrRolloutUnsupported
	}
	return m.rollout, nil
}

func (f fleetAPIImpl) Rollouts() (core.FleetUpdatesView, error) {
	e, err := f.rolloutEngine()
	if err != nil {
		return core.FleetUpdatesView{}, err
	}
	return e.View(), nil
}

func (f fleetAPIImpl) CheckReleases(ctx context.Context, actor string) (core.FleetUpdatesView, error) {
	e, err := f.rolloutEngine()
	if err != nil {
		return core.FleetUpdatesView{}, err
	}
	if err := e.Check(ctx, actor); err != nil {
		return core.FleetUpdatesView{}, err
	}
	return e.View(), nil
}

func (f fleetAPIImpl) StartRollout(spec core.RolloutSpec, actor string) (core.RolloutView, error) {
	e, err := f.rolloutEngine()
	if err != nil {
		return core.RolloutView{}, err
	}
	r, err := e.Start(spec, actor)
	if err != nil {
		return core.RolloutView{}, err
	}
	return rolloutView(r, false), nil
}

func (f fleetAPIImpl) PauseRollout(reason, actor string) error {
	e, err := f.rolloutEngine()
	if err != nil {
		return err
	}
	if reason == "" {
		reason = rollout.PauseOperator
	}
	return e.Pause(reason, actor)
}

func (f fleetAPIImpl) ResumeRollout(actor string) error {
	e, err := f.rolloutEngine()
	if err != nil {
		return err
	}
	return e.Resume(actor)
}

func (f fleetAPIImpl) AbortRollout(actor string) error {
	e, err := f.rolloutEngine()
	if err != nil {
		return err
	}
	return e.Abort(actor)
}

func (f fleetAPIImpl) RetryRolloutNode(nodeID, actor string) error {
	e, err := f.rolloutEngine()
	if err != nil {
		return err
	}
	id, ok := e.resolveNode(nodeID)
	if !ok {
		return fmt.Errorf("node %q: %w", nodeID, core.ErrNoSuchNode)
	}
	return e.Retry(id, actor)
}

func (f fleetAPIImpl) SetRolloutSettings(s core.RolloutSettings, actor string) error {
	e, err := f.rolloutEngine()
	if err != nil {
		return err
	}
	return e.SetSettings(fromCoreSettings(s), actor)
}

func (f fleetAPIImpl) PinRelease(version, actor string) error {
	e, err := f.rolloutEngine()
	if err != nil {
		return err
	}
	return e.SetPin(version, actor)
}

func (f fleetAPIImpl) HoldNode(target, reason, actor string, hold bool) error {
	e, err := f.rolloutEngine()
	if err != nil {
		return err
	}
	return e.SetHold(target, reason, actor, hold)
}

func (f fleetAPIImpl) ImportRelease(bundleDir, actor string) (string, error) {
	e, err := f.rolloutEngine()
	if err != nil {
		return "", err
	}
	return e.ImportRelease(context.Background(), bundleDir, actor)
}
