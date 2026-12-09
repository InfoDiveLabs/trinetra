package pluginrt

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func contractSrc(minor int) string {
	return fmt.Sprintf(`{"capability":"checks@1","minor":%d,"title":"Checks","series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`, minor)
}

type capSpec struct {
	provides string
	minor    int
	requires []manifest.Requirement
	signed   bool
	version  string
	src      string
	perms    []manifest.Permission
}

// addCap stages a package; signed ones are served by the registry, others are written to a file whose path is returned.
func (e *env) addCap(id string, s capSpec) string {
	e.t.Helper()
	if s.version == "" {
		s.version = "1.0.0"
	}
	if s.src == "" {
		s.src = contractSrc(s.minor)
	}
	m := testManifest(id, func(m *manifest.Manifest) {
		m.Version = s.version
		m.HostAPI = "^1.2"
		m.Requires = s.requires
		if s.perms != nil {
			m.Permissions = s.perms
		}
		if s.provides != "" {
			m.Provides = []string{s.provides}
			m.Contracts = map[string]string{s.provides: contractHash(e.t, s.src)}
		}
	})
	files := packageFiles(e.t, m, s.signed)
	if s.provides != "" {
		files["contracts/"+s.provides+".json"] = []byte(s.src)
	}
	data := buildPackage(e.t, files)
	if !s.signed {
		return writeTar(e.t, data)
	}
	url := "https://reg.example/" + id + "-" + s.version + ".tgz"
	e.pkgs[url] = data
	if cur, ok := e.reg.latest[id]; !ok || cmpVersion(s.version, cur) > 0 {
		e.reg.latest[id] = s.version
	}
	return id
}

func (e *env) installCap(id string, s capSpec) {
	e.t.Helper()
	ref := e.addCap(id, s)
	if _, err := e.m.Install(plugin.InstallRequest{Ref: ref, Actor: "root", Via: "cli"}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) enable(id string) error {
	rec, err := e.store.Load(id)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.m.Enable(plugin.EnableRequest{ID: id, Actor: "root", Via: "cli", Accepted: rec.Manifest.Permissions, AcknowledgedRisk: true})
}

func (e *env) mustEnable(id string) {
	e.t.Helper()
	if err := e.enable(id); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) req(id string) plugin.RequirementStatus {
	e.t.Helper()
	st, err := e.m.Get(id)
	if err != nil || len(st.Requires) != 1 {
		e.t.Fatalf("status of %s: %+v %v", id, st.Requires, err)
	}
	return st.Requires[0]
}

func (e *env) bind(consumer, provider string) error {
	return e.m.Bind(plugin.BindRequest{Consumer: consumer, Capability: "checks@1", Provider: provider, Actor: "root", Via: "cli"})
}

func reqChecks(floor string) []manifest.Requirement {
	return []manifest.Requirement{{Capability: "checks@1" + floor}}
}

func verifiedProvider(string) capSpec { return capSpec{provides: "checks@1", signed: true} }

func TestAutoBindSingleVerifiedProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if got := e.req("slo"); got.State != plugin.ReqUnbound {
		t.Fatalf("%+v", got)
	}
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	got := e.req("slo")
	if got.State != plugin.ReqBound || got.Provider != "up" || got.Unverified {
		t.Fatalf("%+v", got)
	}
	st, _ := e.m.Get("up")
	if len(st.Provides) != 1 || st.Provides[0].Capability != "checks@1" || !st.Provides[0].Official || !slices.Equal(st.Provides[0].Consumers, []string{"slo"}) {
		t.Fatalf("%+v", st.Provides)
	}
	if !slices.Contains(e.auditActions(), "plugin.bind") {
		t.Fatal(e.auditActions())
	}
	b, err := e.m.Resolve("slo", "checks@1")
	if err != nil || b.Provider != "up" || b.Contract.Capability != "checks@1" || !b.Official || b.Explicit {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestNoAutoBindWithTwoProviders(t *testing.T) {
	e := newEnv(t)
	e.installCap("up1", verifiedProvider("up1"))
	e.installCap("up2", verifiedProvider("up2"))
	e.mustEnable("up1")
	e.mustEnable("up2")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if got := e.req("slo"); got.State != plugin.ReqChoose || got.Provider != "" {
		t.Fatalf("%+v", got)
	}
	if err := e.enable("slo"); !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "slo needs checks@1: checks@1 is not available: choose a provider") {
		t.Fatal(err)
	}
	if _, err := e.m.Resolve("slo", "checks@1"); !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "checks@1 is not available: choose a provider") {
		t.Fatal(err)
	}
	if err := e.bind("slo", "up2"); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.State != plugin.ReqBound || got.Provider != "up2" {
		t.Fatalf("%+v", got)
	}
}

func TestNoAutoBindToCommunityProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if got := e.req("slo"); got.State != plugin.ReqChoose {
		t.Fatalf("%+v", got)
	}
	if err := e.bind("slo", "comm"); err != nil {
		t.Fatal(err)
	}
	got := e.req("slo")
	if got.State != plugin.ReqBound || got.Provider != "comm" || !got.Unverified {
		t.Fatalf("%+v", got)
	}
	b, err := e.m.Resolve("slo", "checks@1")
	if err != nil || b.Official || !b.Explicit {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestBindRejectsNonProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("other", capSpec{signed: true})
	e.mustEnable("other")
	e.installCap("off", verifiedProvider("off"))
	for name, c := range map[string]plugin.BindRequest{
		"not a provider":        {Consumer: "slo", Capability: "checks@1", Provider: "other"},
		"missing provider":      {Consumer: "slo", Capability: "checks@1", Provider: "nope"},
		"disabled provider":     {Consumer: "slo", Capability: "checks@1", Provider: "off"},
		"missing consumer":      {Consumer: "nope", Capability: "checks@1", Provider: "off"},
		"not required":          {Consumer: "other", Capability: "checks@1", Provider: "off"},
		"capability with minor": {Consumer: "slo", Capability: "checks@1.0", Provider: "off"},
		"self":                  {Consumer: "slo", Capability: "checks@1", Provider: "slo"},
	} {
		if err := e.m.Bind(c); err == nil {
			t.Errorf("%s: bind succeeded", name)
		}
	}
	if err := e.bind("slo", "off"); err == nil || !strings.Contains(err.Error(), "provider off is disabled") {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.State != plugin.ReqUnbound {
		t.Fatalf("%+v", got)
	}
}

func TestBindRejectsMinorBelowFloor(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", capSpec{provides: "checks@1", signed: true, minor: 0})
	e.mustEnable("up")
	e.installCap("slo", capSpec{requires: reqChecks(".2"), signed: true})
	if err := e.bind("slo", "up"); err == nil {
		t.Fatal("bound a provider below the floor")
	}
	if got := e.req("slo"); got.State != plugin.ReqUnbound {
		t.Fatalf("no eligible provider must stay unbound: %+v", got)
	}
}

func TestTooOldAfterProviderDowngrade(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", capSpec{provides: "checks@1", signed: true, minor: 2})
	e.mustEnable("up")
	e.installCap("slo", capSpec{requires: reqChecks(".2"), signed: true})
	if got := e.req("slo"); got.State != plugin.ReqBound {
		t.Fatalf("%+v", got)
	}
	e.installCap("up", capSpec{provides: "checks@1", signed: true, minor: 0, version: "1.1.0"})
	if got := e.req("slo"); got.State != plugin.ReqTooOld || got.Provider != "up" {
		t.Fatalf("%+v", got)
	}
	_, err := e.m.Resolve("slo", "checks@1")
	if !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "provider implements checks@1.0, method needs 1.2") {
		t.Fatal(err)
	}
}

func TestManualBindSurvivesNewProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.bind("slo", "comm"); err != nil {
		t.Fatal(err)
	}
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	if got := e.req("slo"); got.Provider != "comm" {
		t.Fatalf("%+v", got)
	}
	if err := e.m.Disable("up", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.Provider != "comm" {
		t.Fatalf("%+v", got)
	}
}

func TestBindingKeptWhileProviderDisabled(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.mustEnable("slo")
	if err := e.m.Disable("up", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	got := e.req("slo")
	if got.State != plugin.ReqProviderDisabled || got.Provider != "up" {
		t.Fatalf("%+v", got)
	}
	if _, err := e.m.Resolve("slo", "checks@1"); !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "provider up is disabled") {
		t.Fatal(err)
	}
	e.mustEnable("up")
	if got := e.req("slo"); got.State != plugin.ReqBound {
		t.Fatalf("%+v", got)
	}
	e.sup.mu.Lock()
	delete(e.sup.running, "up")
	e.sup.mu.Unlock()
	if _, err := e.m.Resolve("slo", "checks@1"); !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "provider up is not running") {
		t.Fatal(err)
	}
}

func TestUninstallRebindsToVerifiedProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("up1", verifiedProvider("up1"))
	e.mustEnable("up1")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("up2", verifiedProvider("up2"))
	e.mustEnable("up2")
	if got := e.req("slo"); got.Provider != "up1" {
		t.Fatalf("%+v", got)
	}
	if err := e.m.Remove("up1", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.State != plugin.ReqBound || got.Provider != "up2" {
		t.Fatalf("%+v", got)
	}
	if !slices.Contains(e.auditActions(), "plugin.rebind") {
		t.Fatal(e.auditActions())
	}
}

func TestUninstallDoesNotRebindToCommunityProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("up1", verifiedProvider("up1"))
	e.mustEnable("up1")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.m.Remove("up1", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.State != plugin.ReqChoose || got.Provider != "" {
		t.Fatalf("%+v", got)
	}
	if slices.Contains(e.auditActions(), "plugin.rebind") {
		t.Fatal("rebound to a community provider")
	}
}

func TestManualBindingToRemovedProviderIsDropped(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.bind("slo", "comm"); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Remove("comm", "root", "cli"); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.State != plugin.ReqUnbound || got.Provider != "" {
		t.Fatalf("%+v", got)
	}
}

func TestEnableBlockedByUnboundMandatory(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	err := e.enable("slo")
	if !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "slo needs checks@1: checks@1 is not available: no provider installed") {
		t.Fatal(err)
	}
	if rec, _ := e.store.Load("slo"); rec.State == plugin.StateEnabled || e.sup.running["slo"] {
		t.Fatal("consumer was started")
	}
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.mustEnable("slo")
}

func TestOptionalUnboundEnables(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: []manifest.Requirement{{Capability: "checks@1", Optional: true}}, signed: true})
	e.mustEnable("slo")
	got := e.req("slo")
	if got.State != plugin.ReqUnbound || !got.Optional {
		t.Fatalf("%+v", got)
	}
}

func TestResolveRejectsContractNotMatchingManifestPin(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if _, err := e.m.Resolve("slo", "checks@1"); err != nil {
		t.Fatal(err)
	}
	rec, _ := e.store.Load("up")
	p := filepath.Join(e.store.VersionDir("up", rec.Version), "contracts", "checks@1.json")
	if err := os.WriteFile(p, []byte(strings.Replace(contractSrc(0), "check.<name>.up", "check.<name>.evil", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := e.m.Resolve("slo", "checks@1")
	if !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "pinned") {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Resolve("slo", "checks@1"); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestResolveRequiresDeclaredRequirement(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.installCap("plain", capSpec{signed: true})
	if _, err := e.m.Resolve("plain", "checks@1"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatal(err)
	}
	if _, err := e.m.Resolve("ghost", "checks@1"); err == nil {
		t.Fatal("resolved for an unknown consumer")
	}
	if _, err := e.m.Resolve("plain", "not a ref"); err == nil {
		t.Fatal("resolved a bad ref")
	}
}

type fakeCatalog map[string]map[int]string

func (c fakeCatalog) Contract(key string, minor int) (capability.Contract, string, bool) {
	h, ok := c[key][minor]
	return capability.Contract{}, h, ok
}
func (fakeCatalog) DefaultProvider(string) (string, bool, bool) { return "", false, false }
func (fakeCatalog) Providers(string) []string                   { return nil }

func TestResolveOfficialByTrustOrCatalog(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.bind("slo", "comm"); err != nil {
		t.Fatal(err)
	}
	official := func() bool {
		b, err := e.m.Resolve("slo", "checks@1")
		if err != nil {
			t.Fatal(err)
		}
		return b.Official
	}
	if official() {
		t.Fatal("no catalog: community contract is official")
	}
	hash := contractHash(t, contractSrc(0))
	e.m.d.Catalog = func() capability.Catalog { return fakeCatalog{"checks@1": {0: "ab" + hash[2:]}} }
	if official() {
		t.Fatal("catalog hash differs but contract is official")
	}
	e.m.d.Catalog = func() capability.Catalog { return fakeCatalog{"checks@1": {1: hash}} }
	if official() {
		t.Fatal("catalog entry for another minor made it official")
	}
	e.m.d.Catalog = func() capability.Catalog { return fakeCatalog{"checks@1": {0: hash}} }
	if !official() {
		t.Fatal("matching catalog hash is not official")
	}
	e.m.d.Catalog = func() capability.Catalog { return nil }
	if official() {
		t.Fatal("nil catalog")
	}
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	if err := e.bind("slo", "up"); err != nil {
		t.Fatal(err)
	}
	if !official() {
		t.Fatal("verified provider with no catalog must be official")
	}
}

func TestStartOrderProvidersFirst(t *testing.T) {
	e := newEnv(t)
	e.installCap("aa-consumer", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("zz-provider", verifiedProvider("zz"))
	e.mustEnable("zz-provider")
	e.mustEnable("aa-consumer")
	e.installCap("mm-free", capSpec{signed: true})
	e.mustEnable("mm-free")
	e.m.StopAll()
	e.sup.starts = nil
	m2 := NewManager(e.m.d)
	m2.StartEnabled()
	var order []string
	for _, s := range e.sup.starts {
		order = append(order, s.rec.ID)
	}
	if !slices.Equal(order, []string{"mm-free", "zz-provider", "aa-consumer"}) {
		t.Fatalf("order %v", order)
	}
}

func TestStartOrderCycleFallsBackToIDOrder(t *testing.T) {
	order := startOrder([]plugin.Installed{{ID: "b"}, {ID: "a"}, {ID: "c"}},
		[]Binding{{Consumer: "a", Provider: "b"}, {Consumer: "b", Provider: "a"}, {Consumer: "c", Provider: "a"}})
	ids := make([]string, len(order))
	for i, r := range order {
		ids[i] = r.ID
	}
	if !slices.Equal(ids, []string{"a", "b", "c"}) {
		t.Fatalf("order %v", ids)
	}
}

func TestBindingsPersistAcrossReopen(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.bind("slo", "comm"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.store.root(), "bindings.json")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	m2 := NewManager(e.m.d)
	st2, _ := m2.Get("slo")
	if len(st2.Requires) != 1 || st2.Requires[0].Provider != "comm" || st2.Requires[0].State != plugin.ReqBound {
		t.Fatalf("%+v", st2.Requires)
	}
	bs := m2.bindingsSnapshot()
	if len(bs) != 1 || !bs[0].Manual || bs[0].At == 0 || bs[0].Capability != "checks@1" {
		t.Fatalf("%+v", bs)
	}
}

func TestUpdateOfProviderDroppingCapabilityRebinds(t *testing.T) {
	e := newEnv(t)
	e.installCap("up1", verifiedProvider("up1"))
	e.mustEnable("up1")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("up2", verifiedProvider("up2"))
	e.mustEnable("up2")
	e.installCap("up1", capSpec{signed: true, version: "1.1.0"})
	if got := e.req("slo"); got.Provider != "up1" {
		t.Fatalf("update dropping a bound capability applied without consent: %+v", got)
	}
	rec, _ := e.store.Load("up1")
	if err := e.m.Enable(plugin.EnableRequest{ID: "up1", Actor: "root", Via: "cli", Accepted: rec.Pending.Manifest.Permissions, AcknowledgedRisk: true, Pending: true}); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.State != plugin.ReqBound || got.Provider != "up2" {
		t.Fatalf("%+v", got)
	}
	if !slices.Contains(e.auditActions(), "plugin.rebind") {
		t.Fatal(e.auditActions())
	}
}

func (e *env) auditDetails(action string) []string {
	b, _ := os.ReadFile(filepath.Join(e.store.root(), plugin.AuditFileName))
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var a plugin.AuditEntry
		if json.Unmarshal([]byte(l), &a) == nil && a.Action == action {
			out = append(out, a.Detail)
		}
	}
	return out
}

func TestFailedPendingEnableKeepsBindings(t *testing.T) {
	e := newEnv(t)
	e.installCap("up1", verifiedProvider("up1"))
	e.mustEnable("up1")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("up2", verifiedProvider("up2"))
	e.mustEnable("up2")
	e.installCap("slo2", capSpec{requires: reqChecks(""), signed: true})
	if err := e.m.Bind(plugin.BindRequest{Consumer: "slo2", Capability: "checks@1", Provider: "up1", Actor: "root", Via: "cli"}); err != nil {
		t.Fatal(err)
	}
	perms := []manifest.Permission{manifest.PermMetricsRead, manifest.PermNetOutbound}
	e.installCap("up1", capSpec{signed: true, version: "1.1.0", perms: perms})
	rec, _ := e.store.Load("up1")
	if rec.Pending == nil {
		t.Fatal("update is not pending")
	}
	e.sup.failStart = errors.New("boom")
	err := e.m.Enable(plugin.EnableRequest{ID: "up1", Actor: "root", Via: "cli", Accepted: perms, Pending: true})
	if err == nil {
		t.Fatal("enable should fail")
	}
	for _, id := range []string{"slo", "slo2"} {
		if got := e.req(id); got.Provider != "up1" {
			t.Fatalf("%s: %+v", id, got)
		}
	}
	if slices.Contains(e.auditActions(), "plugin.rebind") {
		t.Fatal("failed enable rebound consumers")
	}
}

func TestAutoBindingDroppedOnTrustDowngrade(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if got := e.req("slo"); got.State != plugin.ReqBound {
		t.Fatalf("%+v", got)
	}
	e.installCap("up", capSpec{provides: "checks@1", version: "1.1.0"})
	if err := e.m.Enable(plugin.EnableRequest{ID: "up", Actor: "root", Via: "cli", Accepted: []manifest.Permission{manifest.PermMetricsRead}, AcknowledgedRisk: true, Pending: true}); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.State != plugin.ReqChoose || got.Provider != "" {
		t.Fatalf("%+v", got)
	}
}

func TestManualBindingSurvivesTrustDowngrade(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if err := e.bind("slo", "up"); err != nil {
		t.Fatal(err)
	}
	e.installCap("up", capSpec{provides: "checks@1", version: "1.1.0"})
	if err := e.m.Enable(plugin.EnableRequest{ID: "up", Actor: "root", Via: "cli", Accepted: []manifest.Permission{manifest.PermMetricsRead}, AcknowledgedRisk: true, Pending: true}); err != nil {
		t.Fatal(err)
	}
	if got := e.req("slo"); got.Provider != "up" || !got.Unverified {
		t.Fatalf("%+v", got)
	}
	if b, err := e.m.Resolve("slo", "checks@1"); err != nil || b.Official || b.Explicit {
		t.Fatalf("a binding made while verified must not stay explicit after the downgrade: %+v %v", b, err)
	}
	if err := e.bind("slo", "up"); err != nil {
		t.Fatal(err)
	}
	if b, err := e.m.Resolve("slo", "checks@1"); err != nil || !b.Explicit {
		t.Fatalf("a fresh bind to the now-unofficial provider is explicit: %+v %v", b, err)
	}
}

func TestLegacyBindingIsNotExplicit(t *testing.T) {
	e := newEnv(t)
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	if err := e.bind("slo", "comm"); err != nil {
		t.Fatal(err)
	}
	e.m.bmu.Lock()
	e.m.bindings[0].BoundUnofficial = false
	e.m.bmu.Unlock()
	if b, err := e.m.Resolve("slo", "checks@1"); err != nil || b.Explicit {
		t.Fatalf("%+v %v", b, err)
	}
}

func TestUnreadableRecordKeepsItsBindings(t *testing.T) {
	for _, victim := range []string{"comm", "slo"} {
		e := newEnv(t)
		e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
		e.installCap("comm", capSpec{provides: "checks@1"})
		e.mustEnable("comm")
		if err := e.bind("slo", "comm"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.store.root(), victim, plugin.RecordFileName), []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		e.m.opMu.Lock()
		e.m.resolveBindingsLocked("root", "cli")
		e.m.opMu.Unlock()
		if bs := e.m.bindingsSnapshot(); len(bs) != 1 || bs[0].Provider != "comm" {
			t.Fatalf("%s unreadable: %+v", victim, bs)
		}
		onDisk, _ := e.store.LoadBindings()
		if len(onDisk) != 1 {
			t.Fatalf("%s unreadable: %+v", victim, onDisk)
		}
	}
}

func TestEnableGateRefusesBadBinding(t *testing.T) {
	e := newEnv(t)
	e.installCap("up", capSpec{provides: "checks@1", signed: true, minor: 2})
	e.mustEnable("up")
	e.installCap("slo", capSpec{requires: reqChecks(".2"), signed: true})
	e.installCap("up", capSpec{provides: "checks@1", signed: true, minor: 0, version: "1.1.0"})
	if err := e.enable("slo"); !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "method needs 1.2") {
		t.Fatal(err)
	}
	e2 := newEnv(t)
	e2.installCap("up", verifiedProvider("up"))
	e2.mustEnable("up")
	e2.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	rec, _ := e2.store.Load("up")
	p := filepath.Join(e2.store.VersionDir("up", rec.Version), "contracts", "checks@1.json")
	if err := os.WriteFile(p, []byte(strings.Replace(contractSrc(0), "check.<name>.up", "check.<name>.evil", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e2.enable("slo"); !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "pinned") {
		t.Fatal(err)
	}
}

func TestCorruptBindingsFileIsQuarantined(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.store.root(), "bindings.json")
	if err := os.WriteFile(p, []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	m2 := NewManager(e.m.d)
	if len(m2.bindingsSnapshot()) != 0 {
		t.Fatal("corrupt file produced bindings")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("corrupt file was not moved aside")
	}
	g, _ := filepath.Glob(p + ".corrupt-*")
	if len(g) != 1 {
		t.Fatalf("%v", g)
	}
	if b, _ := os.ReadFile(g[0]); string(b) != "{nope" {
		t.Fatal("quarantined content changed")
	}
}

func TestUnreadableBindingsFileIsNeverOverwritten(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.store.root(), "bindings.json")
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	e.installCap("up", verifiedProvider("up"))
	e.mustEnable("up")
	m2 := NewManager(e.m.d)
	if err := m2.Bind(plugin.BindRequest{Consumer: "slo", Capability: "checks@1", Provider: "up"}); err == nil {
		t.Fatal("bind succeeded with an unreadable bindings file")
	}
	m2.opMu.Lock()
	m2.resolveBindingsLocked("root", "cli")
	m2.opMu.Unlock()
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		t.Fatalf("bindings path was replaced: %v", err)
	}
}

func TestManualRebindAuditNamesPreviousProvider(t *testing.T) {
	e := newEnv(t)
	e.installCap("up1", verifiedProvider("up1"))
	e.installCap("up2", verifiedProvider("up2"))
	e.mustEnable("up1")
	e.mustEnable("up2")
	e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
	if err := e.bind("slo", "up1"); err != nil {
		t.Fatal(err)
	}
	if err := e.bind("slo", "up2"); err != nil {
		t.Fatal(err)
	}
	d := e.auditDetails("plugin.bind")
	if len(d) != 2 || strings.Contains(d[0], "from=") || !strings.Contains(d[1], "from=up1") {
		t.Fatalf("%v", d)
	}
}

func TestExplicitBindingPinnedToBoundProvider(t *testing.T) {
	for _, tc := range []struct {
		name  string
		minor int
		perms []manifest.Permission
	}{
		{"wider reads", 0, []manifest.Permission{manifest.PermMetricsRead, manifest.PermDockerRead}},
		{"new contract", 1, []manifest.Permission{manifest.PermMetricsRead}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.installCap("slo", capSpec{requires: reqChecks(""), signed: true})
			e.installCap("comm", capSpec{provides: "checks@1", perms: []manifest.Permission{manifest.PermMetricsRead}})
			e.mustEnable("comm")
			if err := e.bind("slo", "comm"); err != nil {
				t.Fatal(err)
			}
			if b, err := e.m.Resolve("slo", "checks@1"); err != nil || !b.Explicit {
				t.Fatalf("%+v %v", b, err)
			}
			e.installCap("comm", capSpec{provides: "checks@1", minor: tc.minor, version: "1.1.0", perms: tc.perms})
			rec, _ := e.store.Load("comm")
			if rec.Pending == nil || !slices.Equal(rec.Pending.Rebind, []string{"slo"}) {
				t.Fatalf("the pending update must name the consumer that needs a re-bind: %+v", rec.Pending)
			}
			{
				if err := e.m.Enable(plugin.EnableRequest{ID: "comm", Actor: "root", Via: "cli", Accepted: tc.perms, AcknowledgedRisk: true, Pending: true}); err != nil {
					t.Fatal(err)
				}
			}
			if b, err := e.m.Resolve("slo", "checks@1"); err != nil || b.Explicit {
				t.Fatalf("the update changed what the admin bound, so the binding is no longer explicit: %+v %v", b, err)
			}
			if err := e.bind("slo", "comm"); err != nil {
				t.Fatal(err)
			}
			if b, err := e.m.Resolve("slo", "checks@1"); err != nil || !b.Explicit {
				t.Fatalf("a re-bind is explicit again: %+v %v", b, err)
			}
		})
	}
}

func TestProvideStatusSaysWhetherTheCatalogWasCompared(t *testing.T) {
	e := newEnv(t)
	e.installCap("comm", capSpec{provides: "checks@1"})
	e.mustEnable("comm")
	compared := func() bool {
		st, err := e.m.Get("comm")
		if err != nil || len(st.Provides) != 1 {
			t.Fatalf("%+v %v", st, err)
		}
		return st.Provides[0].Compared
	}
	e.m.d.Catalog = func() capability.Catalog { return nil }
	if compared() {
		t.Fatal("no catalog, yet the contract counts as compared")
	}
	e.m.d.Catalog = func() capability.Catalog { return fakeCatalog{"checks@1": {0: "ab"}} }
	if !compared() {
		t.Fatal("a catalog was there to compare with")
	}
}
