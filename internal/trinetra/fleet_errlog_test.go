package trinetra

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/config"
	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/fleet"
)

func TestFleetLogLinesUnchanged(t *testing.T) {
	buf, _ := withJournal(t)
	dir := t.TempDir()
	ob, err := fleet.OpenOutbox(filepath.Join(dir, "outbox"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	tee := newOutboxTee(ob, errlog.For("fleet"))
	tee.Samples(1, MetricSet{"cpu": math.NaN()})
	_, appendErr := json.Marshal(fleet.SamplesData{TS: 1, Metrics: map[string]float64{"cpu": math.NaN()}})
	if appendErr == nil {
		t.Fatal("NaN marshalled")
	}
	want := "fleet: outbox append failed (1 so far): " + appendErr.Error() + "\n"

	cfg := config.Default()
	d, _ := testDeps(t, t.TempDir())
	d.log = errlog.For("fleet")
	cfg.Fleet.Role = config.RoleMaster
	startFleet(context.Background(), cfg, d).stop()
	pki := fleetPKIDir(d.stateDir)
	_, caErr := fleet.LoadCA(filepath.Join(pki, "ca.crt"), filepath.Join(pki, "ca.key"))
	want += "fleet: master failed to start, running as solo: load CA (run `trinetra fleet init`): " + caErr.Error() + "\n"

	cfg.Fleet.Role = config.RoleChild
	cfg.Fleet.MasterURL = "https://127.0.0.1:1"
	startFleet(context.Background(), cfg, d).stop()
	_, idErr := fleet.LoadIdentity(fleetChildDir(d.stateDir))
	want += "fleet: child link failed to start, running as solo: load identity (re-run `trinetra fleet join`): " + idErr.Error() + "\n"

	if got := buf.String(); got != want {
		t.Fatalf("stderr:\n%q\nwant:\n%q", got, want)
	}
}

func TestDispatchPanicNoLongerSilent(t *testing.T) {
	initTestSafego()
	_, j := withJournal(t)
	d := newKeyedDispatcher()
	ran := false
	d.Enqueue("k", func() { panic(errors.New("delivery boom")) })
	d.Enqueue("k", func() { ran = true })
	d.waitIdleForTest()
	if !ran {
		t.Fatal("job after the panicking one did not run")
	}
	var found bool
	for _, r := range flushedRecords(t, j) {
		if r.Component == "fleet:dispatch" && strings.Contains(r.Msg, "delivery boom") && r.Stack != "" {
			found = true
		}
	}
	if !found {
		t.Fatal("no journal record for the dispatch panic")
	}
}

type funcHandler func(string, ...any)

func (funcHandler) Enabled(context.Context, slog.Level) bool { return true }

func (f funcHandler) Handle(_ context.Context, r slog.Record) error {
	f("%s", r.Message)
	return nil
}

func (f funcHandler) WithAttrs([]slog.Attr) slog.Handler { return f }

func (f funcHandler) WithGroup(string) slog.Handler { return f }

func funcLog(f func(string, ...any)) errlog.Logger {
	if f == nil {
		f = func(string, ...any) {}
	}
	return errlog.NewLogger(funcHandler(f), "test")
}
