package trinetra

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type helloRegistry struct {
	mu      sync.Mutex
	resets  []string
	refusal error
}

func (h *helloRegistry) Register(string, []manifest.Permission, bool) (string, error) { return "", nil }
func (h *helloRegistry) Unregister(string)                                            {}
func (h *helloRegistry) NotifyConfig(string, protocol.ConfigResponse)                 {}
func (h *helloRegistry) ValidateConfig(string, map[string]json.RawMessage) (manifest.FieldErrors, error) {
	return nil, nil
}
func (h *helloRegistry) Health(string) plugin.Health { return plugin.Health{} }
func (h *helloRegistry) ResolveAll(string, string)   {}
func (h *helloRegistry) HostSocket() string          { return "" }
func (h *helloRegistry) ResetHello(id string) {
	h.mu.Lock()
	h.resets = append(h.resets, id)
	h.mu.Unlock()
}
func (h *helloRegistry) HelloRefusal(string) error { return h.refusal }

func TestSupervisorResetsHelloBeforeEverySpawn(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	var mu sync.Mutex
	starts := 0
	reg := &helloRegistry{}
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		reg.mu.Lock()
		resets := len(reg.resets)
		reg.mu.Unlock()
		mu.Lock()
		starts++
		n := starts
		mu.Unlock()
		if resets != n {
			t.Errorf("spawn %d saw %d hello resets", n, resets)
		}
		p := newFakeProc()
		p.exit(errors.New("boom"))
		return p, nil
	})
	failed := make(chan string, 2)
	clock := time.Unix(1_700_000_000, 0)
	var cmu sync.Mutex
	d := &pluginDeps{hostReg: reg, deliverAlert: func(Alert) {}, logf: func(string, ...any) {}, now: func() time.Time {
		cmu.Lock()
		defer cmu.Unlock()
		clock = clock.Add(10 * time.Second)
		return clock
	}}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- reason })
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("breaker did not trip")
	}
	mu.Lock()
	defer mu.Unlock()
	if starts < 2 {
		t.Fatalf("starts = %d", starts)
	}
	_ = sup.Stop("demo")
}

func TestCrashLoopReasonNamesOldSDK(t *testing.T) {
	fastSupervisor(t)
	rec, bin := pluginTestRecord(t, "binary")
	reg := &helloRegistry{refusal: fmt.Errorf("sent no identity: %w: %w", protocol.ErrOldSDK, protocol.ErrIncompatible)}
	stubPluginStartProc(t, func(plugin.Installed, string, string) (supervisedProc, error) {
		p := newFakeProc()
		p.exit(errors.New("exit status 1"))
		return p, nil
	})
	sink := &alertSink{}
	failed := make(chan string, 2)
	clock := time.Unix(1_700_000_000, 0)
	var cmu sync.Mutex
	d := &pluginDeps{hostReg: reg, deliverAlert: sink.add, logf: func(string, ...any) {}, now: func() time.Time {
		cmu.Lock()
		defer cmu.Unlock()
		clock = clock.Add(10 * time.Second)
		return clock
	}}
	sup := newPluginSupervisor(d, func(id, reason string, _ func() bool) { failed <- reason })
	if err := sup.Start(rec, bin, "tok"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-failed:
		if !strings.Contains(got, "older pluginsdk; update the plugin") {
			t.Fatalf("reason = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("breaker did not trip")
	}
	if as := sink.all(); len(as) != 1 || !strings.Contains(as[0].Body, "older pluginsdk") {
		t.Fatalf("alerts = %+v", as)
	}
	_ = sup.Stop("demo")
}
