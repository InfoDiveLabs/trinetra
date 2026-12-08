package web

import (
	"context"

	"github.com/InfoDiveLabs/trinetra/internal/core"
)

// fakeRollouts records every core.RolloutAPI call a handler makes.
type fakeRollouts struct {
	view  core.FleetUpdatesView
	err   error
	calls []string

	settings core.RolloutSettings
	spec     core.RolloutSpec
}

func (r *fakeRollouts) rec(s string) error { r.calls = append(r.calls, s); return r.err }

func (f *fakeFleet) ro() (*fakeRollouts, error) {
	if f.rollout == nil {
		return nil, core.ErrRolloutUnsupported
	}
	return f.rollout, nil
}

func (f *fakeFleet) Rollouts() (core.FleetUpdatesView, error) {
	r, err := f.ro()
	if err != nil {
		return core.FleetUpdatesView{}, err
	}
	return r.view, nil
}

func (f *fakeFleet) CheckReleases(_ context.Context, actor string) (core.FleetUpdatesView, error) {
	r, err := f.ro()
	if err != nil {
		return core.FleetUpdatesView{}, err
	}
	return r.view, r.rec("check|" + actor)
}

func (f *fakeFleet) StartRollout(s core.RolloutSpec, actor string) (core.RolloutView, error) {
	r, err := f.ro()
	if err != nil {
		return core.RolloutView{}, err
	}
	r.spec = s
	return core.RolloutView{ID: "r1", Version: s.Version}, r.rec("start|" + s.Version + "|" + s.Channel + "|" + actor)
}

func (f *fakeFleet) PauseRollout(reason, actor string) error {
	r, err := f.ro()
	if err != nil {
		return err
	}
	return r.rec("pause|" + reason + "|" + actor)
}

func (f *fakeFleet) ResumeRollout(actor string) error {
	r, err := f.ro()
	if err != nil {
		return err
	}
	return r.rec("resume|" + actor)
}

func (f *fakeFleet) AbortRollout(actor string) error {
	r, err := f.ro()
	if err != nil {
		return err
	}
	return r.rec("abort|" + actor)
}

func (f *fakeFleet) RetryRolloutNode(id, actor string) error {
	r, err := f.ro()
	if err != nil {
		return err
	}
	return r.rec("retry|" + id + "|" + actor)
}

func (f *fakeFleet) SetRolloutSettings(s core.RolloutSettings, actor string) error {
	r, err := f.ro()
	if err != nil {
		return err
	}
	r.settings = s
	return r.rec("settings|" + actor)
}

func (f *fakeFleet) PinRelease(v, actor string) error {
	r, err := f.ro()
	if err != nil {
		return err
	}
	return r.rec("pin|" + v + "|" + actor)
}

func (f *fakeFleet) HoldNode(target, reason, actor string, hold bool) error {
	r, err := f.ro()
	if err != nil {
		return err
	}
	op := "release"
	if hold {
		op = "hold"
	}
	return r.rec(op + "|" + target + "|" + reason + "|" + actor)
}

func (f *fakeFleet) ImportRelease(dir, actor string) (string, error) {
	r, err := f.ro()
	if err != nil {
		return "", err
	}
	return "", r.rec("import|" + dir + "|" + actor)
}

var _ core.RolloutAPI = (*fakeFleet)(nil)
