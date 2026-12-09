package registry

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const checksContract = `{"capability":"checks@1","minor":0,"title":"Checks","series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`

func sampleCatalog(t *testing.T, serial, indexSerial int64) CapCatalog {
	t.Helper()
	c, err := capability.ParseContract([]byte(checksContract))
	if err != nil {
		t.Fatal(err)
	}
	return CapCatalog{
		Schema: CapCatalogSchema, Serial: serial, IndexSerial: indexSerial,
		Issued:  testNow.Add(-time.Hour).Format(time.RFC3339),
		Expires: testNow.Add(20 * 24 * time.Hour).Format(time.RFC3339),
		Capabilities: []CapEntry{{
			Capability: "checks@1", DefaultProvider: "uptime", Providers: []string{"uptime"},
			Minors: []CapMinor{{Minor: 0, SHA256: c.Hash(), Contract: c}},
		}},
	}
}

func capSigned(t *testing.T, c CapCatalog, priv ed25519.PrivateKey) (b, sig []byte) {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return b, signWith(priv, plugin.CapabilitiesSigPrefix, b)
}

func (f *fakeServer) setCap(t *testing.T, c CapCatalog, priv byte) {
	b, sig := capSigned(t, c, testPriv(priv))
	f.mu.Lock()
	f.cap, f.capSig = b, sig
	f.mu.Unlock()
}

func refreshed(t *testing.T, f *fakeServer, now *time.Time) *Registry {
	t.Helper()
	r := f.registry(t, now, nil)
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCatalogVerifyAndCache(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 2, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	c, hash, ok := r.Contract("checks@1", 0)
	if !ok || c.Capability != "checks@1" || hash != c.Hash() {
		t.Fatalf("contract = %+v %q %v", c, hash, ok)
	}
	if id, verified, ok := r.DefaultProvider("checks@1"); !ok || id != "uptime" || !verified {
		t.Fatalf("default = %q %v %v", id, verified, ok)
	}
	if p := r.Providers("checks@1"); len(p) != 1 || p[0] != "uptime" {
		t.Fatalf("providers = %v", p)
	}
	r2 := New(Options{Dir: r.o.Dir, Keys: keys(), Now: func() time.Time { return now }})
	if _, _, ok := r2.Contract("checks@1", 0); !ok {
		t.Fatal("catalog did not survive reopen")
	}
	if _, _, ok := r2.Contract("checks@1", 1); ok {
		t.Fatal("unknown minor reported")
	}
	if _, err := os.Stat(r.path("capabilities.state.json")); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogMissingIsFine(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	if _, _, ok := r.Contract("checks@1", 0); ok {
		t.Fatal("contract from nowhere")
	}
	if r.CatalogError() != "" {
		t.Fatalf("error = %q", r.CatalogError())
	}
	if c, _ := r.Catalog(false); c.Serial != 3 || c.Error != "" {
		t.Fatalf("index not refreshed: %+v", c)
	}
}

func TestMissingCatalogLeavesPrevious(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 2, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	f.mu.Lock()
	f.cap, f.capSig = nil, nil
	f.mu.Unlock()
	f.set(t, sampleIndex(4), 7)
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := r.Contract("checks@1", 0); !ok || r.CatalogError() != "" {
		t.Fatalf("previous catalog lost: %q", r.CatalogError())
	}
}

func TestCatalogBadSigRejected(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 2, 3), 9)
	now := testNow
	r := refreshed(t, f, &now)
	if _, _, ok := r.Contract("checks@1", 0); ok {
		t.Fatal("badly signed catalog accepted")
	}
	if !strings.Contains(r.CatalogError(), protocol.ErrBadSignature.Error()) {
		t.Fatalf("error = %q", r.CatalogError())
	}
}

func TestCatalogSigNotValidAsIndex(t *testing.T) {
	b, sig := capSigned(t, sampleCatalog(t, 2, 3), testPriv(7))
	if _, _, err := VerifyIndex(keys(), b, sig, testNow, State{}); !errors.Is(err, protocol.ErrBadSignature) {
		t.Fatalf("err = %v", err)
	}
}

func TestIndexSigNotValidAsCatalog(t *testing.T) {
	b, err := json.Marshal(sampleCatalog(t, 2, 3))
	if err != nil {
		t.Fatal(err)
	}
	sig := signWith(testPriv(7), plugin.IndexSigPrefix, b)
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 0); !errors.Is(err, protocol.ErrBadSignature) {
		t.Fatalf("err = %v", err)
	}
}

func TestCatalogRollbackRefused(t *testing.T) {
	b, sig := capSigned(t, sampleCatalog(t, 5, 3), testPriv(7))
	_, st, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	older, osig := capSigned(t, sampleCatalog(t, 4, 3), testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), older, osig, testNow, st, 3); !errors.Is(err, ErrCapRollback) {
		t.Fatalf("older: %v", err)
	}
	same := sampleCatalog(t, 5, 3)
	same.Issued = testNow.Add(-2 * time.Hour).Format(time.RFC3339)
	other, ssig := capSigned(t, same, testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), other, ssig, testNow, st, 3); !errors.Is(err, ErrCapRollback) {
		t.Fatalf("same serial, other bytes: %v", err)
	}
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, st, 3); err != nil {
		t.Fatalf("same bytes: %v", err)
	}
}

func withDefault(c CapCatalog, id string) CapCatalog {
	c.Capabilities = append([]CapEntry(nil), c.Capabilities...)
	c.Capabilities[0].DefaultProvider = id
	return c
}

func TestCatalogOlderThanIndexRefused(t *testing.T) {
	b, sig := capSigned(t, sampleCatalog(t, 2, 3), testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 4); !errors.Is(err, ErrCapOlderThanIndex) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 3); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogExpiredCountsAsAbsent(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 2, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	now = testNow.Add(21 * 24 * time.Hour)
	if _, _, ok := r.Contract("checks@1", 0); ok {
		t.Fatal("expired catalog served")
	}
	if _, _, ok := r.DefaultProvider("checks@1"); ok {
		t.Fatal("expired default provider served")
	}
	r2 := New(Options{Dir: r.o.Dir, Keys: keys(), Now: func() time.Time { return now }})
	if _, _, ok := r2.Contract("checks@1", 0); ok {
		t.Fatal("expired cache loaded")
	}
	b, sig := capSigned(t, sampleCatalog(t, 2, 3), testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), b, sig, now, CapState{}, 0); !errors.Is(err, ErrCapExpired) {
		t.Fatalf("err = %v", err)
	}
}

func TestCatalogExpiredStillBlocksRollback(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 5, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	now = testNow.Add(21 * 24 * time.Hour)
	r2 := New(Options{Dir: r.o.Dir, Keys: keys(), Now: func() time.Time { return now }})
	if r2.capState.LastSerial != 5 {
		t.Fatalf("state = %+v", r2.capState)
	}
}

func TestCatalogHashMismatchRejected(t *testing.T) {
	c := sampleCatalog(t, 2, 3)
	c.Capabilities[0].Minors[0].SHA256 = strings.Repeat("a", 64)
	b, sig := capSigned(t, c, testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 0); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v", err)
	}
}

func TestCatalogStrictDecode(t *testing.T) {
	good, err := json.Marshal(sampleCatalog(t, 2, 3))
	if err != nil {
		t.Fatal(err)
	}
	for name, doc := range map[string][]byte{
		"unknown field": []byte(strings.Replace(string(good), `"schema":1`, `"schema":1,"extra":1`, 1)),
		"trailing":      append(append([]byte{}, good...), []byte(` {}`)...),
		"bad schema":    []byte(strings.Replace(string(good), `"schema":1`, `"schema":2`, 1)),
	} {
		sig := signWith(testPriv(7), plugin.CapabilitiesSigPrefix, doc)
		if _, _, err := VerifyCapCatalog(keys(), doc, sig, testNow, CapState{}, 0); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCatalogRejectsInconsistentEntries(t *testing.T) {
	for name, mut := range map[string]func(*CapCatalog){
		"minor mismatch":      func(c *CapCatalog) { c.Capabilities[0].Minors[0].Minor = 1 },
		"capability mismatch": func(c *CapCatalog) { c.Capabilities[0].Capability = "other@1" },
		"duplicate":           func(c *CapCatalog) { c.Capabilities = append(c.Capabilities, c.Capabilities[0]) },
		"bad default":         func(c *CapCatalog) { c.Capabilities[0].DefaultProvider = "../x" },
		"minor in key":        func(c *CapCatalog) { c.Capabilities[0].Capability = "checks@1.0" },
	} {
		c := sampleCatalog(t, 2, 3)
		mut(&c)
		b, sig := capSigned(t, c, testPriv(7))
		if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 0); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCatalogLifetimeAndFuture(t *testing.T) {
	c := sampleCatalog(t, 2, 3)
	c.Expires = testNow.Add(40 * 24 * time.Hour).Format(time.RFC3339)
	b, sig := capSigned(t, c, testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 0); err == nil {
		t.Fatal("over-long lifetime accepted")
	}
	c = sampleCatalog(t, 2, 3)
	c.Issued = testNow.Add(3 * time.Hour).Format(time.RFC3339)
	b, sig = capSigned(t, c, testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 0); err == nil {
		t.Fatal("future issue accepted")
	}
}

func TestRejectedCatalogKeepsPrevious(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 5, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	f.setCap(t, sampleCatalog(t, 4, 3), 7)
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatalf("index refresh failed on a bad catalog: %v", err)
	}
	if _, _, ok := r.Contract("checks@1", 0); !ok {
		t.Fatal("previous catalog dropped")
	}
	if !strings.Contains(r.CatalogError(), "older") {
		t.Fatalf("error = %q", r.CatalogError())
	}
	f.setCap(t, sampleCatalog(t, 6, 3), 7)
	if err := r.Refresh(context.Background()); err != nil || r.CatalogError() != "" {
		t.Fatalf("err = %v, catalog error %q", err, r.CatalogError())
	}
	r2 := New(Options{Dir: r.o.Dir, Keys: keys(), Now: func() time.Time { return now }})
	if r2.capState.LastSerial != 6 {
		t.Fatalf("persisted state = %+v", r2.capState)
	}
}

func TestCatalogOlderThanFetchedIndexKeepsPrevious(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 5, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	f.set(t, sampleIndex(4), 7)
	f.setCap(t, sampleCatalog(t, 6, 3), 7)
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.CatalogError() == "" {
		t.Fatal("catalog built against an older index accepted")
	}
	r.mu.Lock()
	got := r.capState.LastSerial
	r.mu.Unlock()
	if got != 5 {
		t.Fatalf("state advanced to %d", got)
	}
}

func TestDefaultProviderVerifiedOnlyWhenInIndex(t *testing.T) {
	f := newFakeServer(t)
	ix := sampleIndex(3)
	f.set(t, ix, 7)
	c := sampleCatalog(t, 2, 3)
	c.Capabilities[0].Providers = []string{"uptime", "ghost"}
	f.setCap(t, c, 7)
	now := testNow
	r := refreshed(t, f, &now)
	if _, verified, ok := r.DefaultProvider("checks@1"); !ok || !verified {
		t.Fatalf("verified = %v ok = %v", verified, ok)
	}
	c.Serial = 3
	f.setCap(t, withDefault(c, "ghost"), 7)
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if id, verified, ok := r.DefaultProvider("checks@1"); !ok || id != "ghost" || verified {
		t.Fatalf("ghost: %q %v %v", id, verified, ok)
	}

	f.set(t, sampleIndex(4), 7)
	f.setCap(t, sampleCatalog(t, 4, 4), 7)
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.index.Revoked = []plugin.Revocation{{ID: "uptime", Reason: "bad"}}
	r.mu.Unlock()
	if _, verified, ok := r.DefaultProvider("checks@1"); !ok || verified {
		t.Fatalf("wholly revoked default still verified: %v %v", verified, ok)
	}
	r.mu.Lock()
	r.index.Revoked = []plugin.Revocation{{ID: "uptime", Versions: []string{"1.0.0"}, Reason: "bad"}}
	r.mu.Unlock()
	if _, verified, _ := r.DefaultProvider("checks@1"); !verified {
		t.Fatal("partly revoked default reported unverified")
	}
}

func TestLatestSkipsIncompatibleHostAPI(t *testing.T) {
	f := newFakeServer(t)
	ix := sampleIndex(3)
	pk := ix.Plugins[0].Versions[0].Packages
	ix.Plugins[0].Versions = []IndexVersion{
		{Version: "0.2.0", HostAPI: "^1.1", Permissions: []manifest.Permission{}, Published: "2026-11-01", Packages: pk},
		{Version: "9.0.0", HostAPI: "^1.9", Permissions: []manifest.Permission{}, Published: "2026-11-02", Packages: pk},
	}
	f.set(t, ix, 7)
	now := testNow
	r := refreshed(t, f, &now)
	if v, ok := r.Latest("uptime"); !ok || v != "0.2.0" {
		t.Fatalf("Latest = %q %v", v, ok)
	}
	ref, err := r.Resolve("uptime", "", "linux", "amd64")
	if err != nil || ref.Version != "0.2.0" {
		t.Fatalf("Resolve = %+v %v", ref, err)
	}
	c, _ := r.Catalog(false)
	if c.Entries[0].Latest != "0.2.0" {
		t.Fatalf("catalog latest = %q", c.Entries[0].Latest)
	}
}

func TestLatestFallsBackWhenNothingCompatible(t *testing.T) {
	f := newFakeServer(t)
	ix := sampleIndex(3)
	ix.Plugins[0].Versions = ix.Plugins[0].Versions[:1]
	ix.Plugins[0].Versions[0].HostAPI = "^1.9"
	f.set(t, ix, 7)
	now := testNow
	r := refreshed(t, f, &now)
	if v, ok := r.Latest("uptime"); !ok || v != "1.0.0" {
		t.Fatalf("Latest = %q %v", v, ok)
	}
}

func TestCatalogStateSurvivesMissingIndexCache(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 5, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	_ = os.Remove(r.path("index.json"))
	r2 := New(Options{Dir: r.o.Dir, BaseURL: r.o.BaseURL, Keys: keys(), HTTP: f.srv.Client(), Now: func() time.Time { return now }})
	f.setCap(t, sampleCatalog(t, 4, 3), 7)
	if err := r2.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r2.CatalogError(), "older") {
		t.Fatalf("replayed catalog accepted: %q", r2.CatalogError())
	}
}

func TestUnreadableCatalogStateRefusesCatalogs(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 5, 3), 7)
	now := testNow
	r := refreshed(t, f, &now)
	if err := os.WriteFile(r.path("capabilities.state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r2 := New(Options{Dir: r.o.Dir, BaseURL: r.o.BaseURL, Keys: keys(), HTTP: f.srv.Client(), Now: func() time.Time { return now }})
	f.setCap(t, sampleCatalog(t, 6, 3), 7)
	if err := r2.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r2.CatalogError() == "" {
		t.Fatal("catalog accepted with unreadable state")
	}
	if _, _, ok := r2.Contract("checks@1", 0); ok {
		t.Fatal("catalog served with unreadable state")
	}
}

func TestDefaultProviderNeedsFreshIndexAndLiveVersion(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	c := sampleCatalog(t, 2, 3)
	c.Expires = testNow.Add(28 * 24 * time.Hour).Format(time.RFC3339)
	f.setCap(t, c, 7)
	now := testNow
	r := refreshed(t, f, &now)
	r.mu.Lock()
	r.index.Revoked = []plugin.Revocation{{ID: "uptime", Versions: []string{"1.0.0", "1.1.0"}, Reason: "bad"}}
	r.mu.Unlock()
	if _, verified, ok := r.DefaultProvider("checks@1"); !ok || verified {
		t.Fatalf("every version revoked still verified: %v %v", verified, ok)
	}
	r.mu.Lock()
	r.index.Revoked = nil
	r.mu.Unlock()
	if _, verified, _ := r.DefaultProvider("checks@1"); !verified {
		t.Fatal("not verified")
	}
	now = testNow.Add(25 * 24 * time.Hour)
	if _, verified, ok := r.DefaultProvider("checks@1"); !ok || verified {
		t.Fatalf("stale index still verified: %v %v", verified, ok)
	}
}

func TestMissingCatalogClearsError(t *testing.T) {
	f := newFakeServer(t)
	f.set(t, sampleIndex(3), 7)
	f.setCap(t, sampleCatalog(t, 2, 3), 9)
	now := testNow
	r := refreshed(t, f, &now)
	if r.CatalogError() == "" {
		t.Fatal("no error to clear")
	}
	f.mu.Lock()
	f.cap, f.capSig = nil, nil
	f.mu.Unlock()
	if err := r.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.CatalogError() != "" {
		t.Fatalf("error = %q", r.CatalogError())
	}
}

func TestCatalogMinorLimit(t *testing.T) {
	c := sampleCatalog(t, 2, 3)
	base := c.Capabilities[0].Minors[0].Contract
	var minors []CapMinor
	for i := 0; i <= maxCapMinors; i++ {
		m := base
		m.Minor = i
		minors = append(minors, CapMinor{Minor: i, SHA256: m.Hash(), Contract: m})
	}
	c.Capabilities[0].Minors = minors
	b, sig := capSigned(t, c, testPriv(7))
	if _, _, err := VerifyCapCatalog(keys(), b, sig, testNow, CapState{}, 0); err == nil || !strings.Contains(err.Error(), "minors") {
		t.Fatalf("err = %v", err)
	}
}

func TestIndexNotFoundTextUnchanged(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	r := New(Options{Dir: t.TempDir(), BaseURL: func() string { return srv.URL + "/index/" }, Keys: keys(), HTTP: srv.Client()})
	err := r.Refresh(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "registry: GET ") {
		t.Fatalf("err = %v", err)
	}
}
