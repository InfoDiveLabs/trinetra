package pluginrt

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

type planCatalog struct {
	def       map[string]string
	unverif   map[string]bool
	providers map[string][]string
}

func (planCatalog) Contract(string, int) (capability.Contract, string, bool) {
	return capability.Contract{}, "", false
}
func (c planCatalog) DefaultProvider(key string) (string, bool, bool) {
	id, ok := c.def[key]
	return id, ok && !c.unverif[key], ok
}
func (c planCatalog) Providers(key string) []string { return c.providers[key] }

func (e *env) useCatalog(c planCatalog) { e.m.d.Catalog = func() capability.Catalog { return c } }

func namedContract(key string) string {
	return fmt.Sprintf(`{"capability":%q,"minor":0,"title":"T","services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`, key)
}

func namedCap(provides string, requires ...string) capSpec {
	s := capSpec{signed: true}
	if provides != "" {
		s.provides, s.src = provides, namedContract(provides)
	}
	for _, r := range requires {
		s.requires = append(s.requires, manifest.Requirement{Capability: r})
	}
	return s
}

func stepIDs(p plugin.InstallPlan) []string {
	var out []string
	for _, s := range p.Steps {
		out = append(out, s.ID)
	}
	return out
}

func TestPlanAutoAddsVerifiedDefaultProvider(t *testing.T) {
	e := newEnv(t)
	e.addCap("up", verifiedProvider("up"))
	e.addCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.useCatalog(planCatalog{def: map[string]string{"checks@1": "up"}})
	p, err := e.m.Plan("slo")
	if err != nil || !slices.Equal(stepIDs(p), []string{"up", "slo"}) {
		t.Fatalf("%+v %v", p, err)
	}
	if p.Steps[0].For != "slo" || p.Steps[0].Trust != plugin.TrustVerified || !slices.Equal(p.Steps[0].Provides, []string{"checks@1"}) || p.Steps[1].For != "" {
		t.Fatalf("%+v", p.Steps)
	}
}

func TestPlanUsesInstalledProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.addCap("slo", capSpec{requires: reqChecks(""), signed: true})
	p, err := e.m.Plan("slo")
	if err != nil || !slices.Equal(stepIDs(p), []string{"slo"}) {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestPlanNotesADisabledInstalledProvider(t *testing.T) {
	for _, state := range []plugin.State{plugin.StateInstalled, plugin.StateFailed} {
		e := newEnv(t)
		e.installCap("up", verifiedProvider("up"))
		rec, _ := e.store.Load("up")
		rec.State = state
		if err := e.store.Save(rec); err != nil {
			t.Fatal(err)
		}
		e.addCap("slo", capSpec{requires: reqChecks(""), signed: true})
		p, err := e.m.Plan("slo")
		if err != nil || !slices.Equal(stepIDs(p), []string{"slo"}) || !slices.Contains(p.Notes, "checks@1 is provided by up, which is not enabled: trinetra plugin enable up") {
			t.Fatalf("%s: %+v %v", state, p, err)
		}
	}
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.addCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if p, err := e.m.Plan("slo"); err != nil || len(p.Notes) != 0 {
		t.Fatalf("an enabled provider needs no note: %+v %v", p, err)
	}
}

func TestPlanOptionalNotInstalled(t *testing.T) {
	e := newEnv(t)
	e.addCap("up", verifiedProvider("up"))
	e.addCap("slo", capSpec{requires: []manifest.Requirement{{Capability: "checks@1", Optional: true}}, signed: true})
	e.useCatalog(planCatalog{def: map[string]string{"checks@1": "up"}})
	p, err := e.m.Plan("slo")
	if err != nil || !slices.Equal(stepIDs(p), []string{"slo"}) {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestPlanRefusesCommunityOnlyProvider(t *testing.T) {
	e := newEnv(t)
	e.addCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.useCatalog(planCatalog{def: map[string]string{"checks@1": "comm"}, unverif: map[string]bool{"checks@1": true},
		providers: map[string][]string{"checks@1": {"comm", "other"}}})
	_, err := e.m.Plan("slo")
	if err == nil || !strings.HasPrefix(err.Error(), "checks@1 has no verified provider") || !strings.Contains(err.Error(), "known providers: comm, other") {
		t.Fatal(err)
	}
	e.m.d.Catalog = nil
	if _, err := e.m.Plan("slo"); err == nil || !strings.HasPrefix(err.Error(), "checks@1 has no verified provider") {
		t.Fatal(err)
	}
}

func TestPlanDepth3(t *testing.T) {
	e := newEnv(t)
	e.addCap("p1", namedCap("cap-one@1", "cap-two@1"))
	e.addCap("p2", namedCap("cap-two@1", "cap-three@1"))
	e.addCap("p3", namedCap("cap-three@1"))
	e.addCap("root", namedCap("", "cap-one@1"))
	e.useCatalog(planCatalog{def: map[string]string{"cap-one@1": "p1", "cap-two@1": "p2", "cap-three@1": "p3"}})
	p, err := e.m.Plan("root")
	if err != nil || !slices.Equal(stepIDs(p), []string{"p3", "p2", "p1", "root"}) {
		t.Fatalf("%v %v", stepIDs(p), err)
	}
	e.addCap("p3", namedCap("cap-three@1", "cap-four@1"))
	e.addCap("p4", namedCap("cap-four@1"))
	e.useCatalog(planCatalog{def: map[string]string{"cap-one@1": "p1", "cap-two@1": "p2", "cap-three@1": "p3", "cap-four@1": "p4"}})
	if _, err := e.m.Plan("root"); err == nil || !strings.Contains(err.Error(), "deeper than 3") {
		t.Fatal(err)
	}
}

func TestPlanCycleRefused(t *testing.T) {
	e := newEnv(t)
	e.addCap("plug-a", capSpec{provides: "x-cap@1", src: namedContract("x-cap@1"), requires: reqChecks(""), signed: true})
	e.addCap("plug-b", namedCap("checks@1", "x-cap@1"))
	e.m.d.Catalog = nil
	e.useCatalog(planCatalog{def: map[string]string{"checks@1": "plug-b", "x-cap@1": "plug-a"}})
	_, err := e.m.Plan("plug-a")
	if err == nil || !strings.Contains(err.Error(), "plug-a → checks@1 → plug-b → x-cap@1 → plug-a") {
		t.Fatal(err)
	}
}

func TestPlanDefaultProviderTooOldIsRefused(t *testing.T) {
	e := newEnv(t)
	e.addCap("up", capSpec{provides: "checks@1", signed: true, minor: 0})
	e.addCap("slo", capSpec{requires: reqChecks(".3"), signed: true})
	e.useCatalog(planCatalog{def: map[string]string{"checks@1": "up"}})
	if _, err := e.m.Plan("slo"); err == nil || !strings.HasPrefix(err.Error(), "checks@1 has no verified provider") {
		t.Fatal(err)
	}
}

func TestPlanProceedsWithInstalledCommunityProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	e.addCap("slo", capSpec{requires: reqChecks(""), signed: true})
	p, err := e.m.Plan("slo")
	if err != nil || !slices.Equal(stepIDs(p), []string{"slo"}) {
		t.Fatalf("%+v %v", p, err)
	}
	want := "choose a provider: trinetra plugin bind slo checks@1 comm"
	if !slices.Contains(p.Notes, want) {
		t.Fatalf("%q", p.Notes)
	}
	if !slices.Equal(p.Choices, []plugin.PlanChoice{{Consumer: "slo", Capability: "checks@1", Provider: "comm"}}) {
		t.Fatalf("%+v", p.Choices)
	}
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if got := e.req("slo"); got.State == plugin.ReqBound {
		t.Fatalf("community provider was auto-bound: %+v", got)
	}
}

func TestPlanStepsArePinnedToTheirPackage(t *testing.T) {
	e := newEnv(t)
	e.addCap("slo", capSpec{signed: true})
	p, err := e.m.Plan("slo")
	if err != nil || len(p.Steps) != 1 || len(p.Steps[0].SHA256) != 64 {
		t.Fatalf("%+v %v", p, err)
	}
	e.addCap("slo", capSpec{signed: true, version: "1.1.0"})
	_, err = e.m.Install(plugin.InstallRequest{Ref: "slo", Actor: "root", Via: "cli", ExpectSHA256: p.Steps[0].SHA256})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatal(err)
	}
	if _, err := e.store.Load("slo"); err == nil {
		t.Fatal("moved package was installed")
	}
}

func TestCommunityNoteNamesVerifiedDefault(t *testing.T) {
	e := newEnv(t)
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	e.addCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.useCatalog(planCatalog{def: map[string]string{"checks@1": "up"}})
	p, err := e.m.Plan("slo")
	want := "choose a provider: trinetra plugin bind slo checks@1 comm (or install the verified default, up: trinetra plugin install up)"
	if err != nil || !slices.Equal(p.Notes, []string{want}) {
		t.Fatalf("%q %v", p.Notes, err)
	}
}
