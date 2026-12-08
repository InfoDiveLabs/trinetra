package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
)

const checksContract = `{"capability":"checks@1","minor":0,"title":"Checks","requires_permissions":["metrics.read"],
 "series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}},
             {"method":"run","request":{"type":"object"},"response":{"type":"object"}}]}`

const providerJSON = `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"^1.2","provides":["checks@1"],"binaries":[],"contributes":{}}`

func consumerJSON(perms, extra string) string {
	return `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"^1.2","permissions":[` + perms + `],"requires":[{"capability":"checks@1"}` + extra + `],"binaries":[],"contributes":{}}`
}

const serveAll = "func f() { p.Serve(\"checks@1\", \"list\", h); p.Serve(\"checks@1\", \"run\", h) }\n"

type fakeCat struct {
	contracts map[string]capability.Contract
	defID     string
	verified  bool
}

func (f fakeCat) Contract(key string, minor int) (capability.Contract, string, bool) {
	c, ok := f.contracts[key]
	if !ok || c.Minor != minor {
		return capability.Contract{}, "", false
	}
	return c, c.Hash(), true
}

func (f fakeCat) DefaultProvider(string) (string, bool, bool) {
	return f.defID, f.verified, f.defID != ""
}
func (f fakeCat) Providers(string) []string { return nil }

func mustContract(t *testing.T, s string) capability.Contract {
	t.Helper()
	c, err := capability.ParseContract([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func catWith(t *testing.T, s string) fakeCat {
	c := mustContract(t, s)
	return fakeCat{contracts: map[string]capability.Contract{c.Capability: c}, defID: "uptime", verified: true}
}

func capTree(t *testing.T, manifest, contract, body string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "plugin.json", manifest)
	write(t, dir, "main.go", mainHead+body)
	if contract != "" {
		if err := os.Mkdir(filepath.Join(dir, "contracts"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "contracts/checks@1.json", contract)
	}
	return dir
}

func lintTree(t *testing.T, dir string, mode Mode, cat capability.Catalog) []Finding {
	t.Helper()
	fs, err := DirWith(dir, mode, Options{Catalog: cat})
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func warns(fs []Finding, rule string) bool {
	for _, f := range fs {
		if f.Rule == rule {
			return f.Warn
		}
	}
	return false
}

func TestCapProviderClean(t *testing.T) {
	eq(t, lintTree(t, capTree(t, providerJSON, checksContract, serveAll), ModeAuthor, nil))
}

func TestCapContractMissing(t *testing.T) {
	eq(t, lintTree(t, capTree(t, providerJSON, "", serveAll), ModeHost, nil), "cap-contract-missing")
}

func TestCapUnknown(t *testing.T) {
	body := "func f() { p.Serve(\"checks@1\", \"list\", h); p.Serve(\"checks@1\", \"run\", h); p.Serve(\"checks@1\", \"ghost\", h) }\n"
	eq(t, lintTree(t, capTree(t, providerJSON, checksContract, body), ModeAuthor, nil), "cap-unknown")

	cons := consumerJSON("", "")
	use := "func f() { p.Call(ctx, \"checks@1\", \"list\", nil, nil) }\n"
	eq(t, lintTree(t, capTree(t, cons, "", use), ModeAuthor, nil))
	eq(t, lintTree(t, capTree(t, cons, "", use), ModeAuthor, fakeCat{}), "cap-unknown")
	cons = consumerJSON(`"metrics.read"`, "")
	eq(t, lintTree(t, capTree(t, cons, "", use), ModeAuthor, catWith(t, checksContract)))
	ghost := "func f() { p.Call(ctx, \"checks@1\", \"ghost\", nil, nil) }\n"
	eq(t, lintTree(t, capTree(t, cons, "", ghost), ModeAuthor, catWith(t, checksContract)), "cap-unknown")
	cons = consumerJSON("", "")
	undeclared := "func f() { p.Call(ctx, \"other@1\", \"list\", nil, nil); p.Call(ctx, \"checks@1\", \"list\", nil, nil) }\n"
	eq(t, lintTree(t, capTree(t, cons, "", undeclared), ModeAuthor, nil), "cap-unknown")
}

func TestCapContractDrift(t *testing.T) {
	cat := catWith(t, strings.Replace(checksContract, `"title":"Checks"`, `"title":"Other"`, 1))
	eq(t, lintTree(t, capTree(t, providerJSON, checksContract, serveAll), ModeAuthor, cat), "cap-contract-drift")
	eq(t, lintTree(t, capTree(t, providerJSON, checksContract, serveAll), ModeAuthor, catWith(t, checksContract)))
}

func TestCapUnserved(t *testing.T) {
	body := "func f() { p.Serve(\"checks@1\", \"list\", h) }\n"
	fs := lintTree(t, capTree(t, providerJSON, checksContract, body), ModeAuthor, nil)
	eq(t, fs, "cap-unserved")
	if warns(fs, "cap-unserved") {
		t.Fatal("cap-unserved must be an error")
	}
}

func TestCapUnusedIsWarning(t *testing.T) {
	cons := consumerJSON("", "")
	fs := lintTree(t, capTree(t, cons, "", "func f() {}\n"), ModeAuthor, nil)
	eq(t, fs, "cap-unused")
	if !warns(fs, "cap-unused") {
		t.Fatal("not a warning")
	}
	eq(t, lintTree(t, capTree(t, cons, "", "func f() { p.CapSeries(\"checks@1\") }\n"), ModeAuthor, nil))
}

func TestCapDynamicIsWarning(t *testing.T) {
	cons := consumerJSON("", "")
	fs := lintTree(t, capTree(t, cons, "", "func f(ref string) { p.Call(ctx, ref, \"list\", nil, nil) }\n"), ModeAuthor, nil)
	eq(t, fs, "cap-dynamic")
	if !warns(fs, "cap-dynamic") {
		t.Fatal("not a warning")
	}
	fs = lintTree(t, capTree(t, providerJSON, checksContract, serveAll+"func g(m string) { p.Serve(\"checks@1\", m, h) }\n"), ModeAuthor, nil)
	eq(t, fs, "cap-dynamic")
}

func TestCapSelf(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Provides = []string{"checks@1"}
	m.Permissions = []plugin.Permission{plugin.PermMetricsRead}
	m.Requires = []plugin.Requirement{{Capability: "checks@1"}}
	c := mustContract(t, checksContract)
	for _, mode := range []Mode{ModeHost, ModeAuthor, ModeRegistry} {
		eq(t, Caps(m, map[string]capability.Contract{"checks@1": c}, catWith(t, checksContract), mode), "cap-self")
	}
}

func TestCapAPI(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.0"
	m.Requires = []plugin.Requirement{{Capability: "checks@1"}}
	for _, mode := range []Mode{ModeHost, ModeAuthor, ModeRegistry} {
		fs := Caps(m, nil, nil, mode)
		if len(fs) == 0 || fs[0].Rule != "cap-api" {
			t.Fatalf("%v", fs)
		}
	}
	eq(t, Manifest(m, ModeHost))
}

func TestCapPerm(t *testing.T) {
	cat := catWith(t, checksContract)
	use := "func f() { p.Call(ctx, \"checks@1\", \"list\", nil, nil) }\n"
	eq(t, lintTree(t, capTree(t, consumerJSON("", ""), "", use), ModeAuthor, cat), "cap-perm")
	eq(t, lintTree(t, capTree(t, consumerJSON(`"metrics.read"`, ""), "", use), ModeAuthor, cat))
}

func TestPermUnusedExemptForImpliedPermission(t *testing.T) {
	cat := catWith(t, checksContract)
	use := "func f() { p.Call(ctx, \"checks@1\", \"list\", nil, nil) }\n"
	eq(t, lintTree(t, capTree(t, consumerJSON(`"metrics.read","alerts.read"`, ""), "", use), ModeAuthor, cat), "perm-unused")
}

func TestCapDefaultVerified(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Permissions = []plugin.Permission{plugin.PermMetricsRead}
	m.Requires = []plugin.Requirement{{Capability: "checks@1"}}
	c := mustContract(t, checksContract)
	cat := fakeCat{contracts: map[string]capability.Contract{"checks@1": c}, defID: "uptime", verified: true}
	eq(t, Caps(m, nil, cat, ModeRegistry))
	cat.verified = false
	eq(t, Caps(m, nil, cat, ModeRegistry), "cap-default-verified")
	eq(t, Caps(m, nil, cat, ModeAuthor))
	cat.defID = ""
	eq(t, Caps(m, nil, cat, ModeRegistry), "cap-default-verified")
	m.Requires[0].Optional = true
	eq(t, Caps(m, nil, cat, ModeRegistry))
}

func TestUnrelatedCallMethodIgnored(t *testing.T) {
	m := goodManifest()
	m.Permissions = nil
	body := "func f(c client) { c.Call(\"Svc.M\", 1, nil); c.Call(1, 2, 3, 4, 5, 6); c.Serve(1) }\n"
	eq(t, srcFindings(t, m, mainHead+body))
}

func TestHostModeRunsOnlyHardCapRules(t *testing.T) {
	manifest := strings.Replace(providerJSON, `"host_api":"^1.2"`, `"host_api":"^1.0","requires":[{"capability":"extra@1"}]`, 1)
	body := "func f(r string) { p.Call(ctx, r, \"x\", nil, nil); p.Serve(\"checks@1\", \"ghost\", h) }\n"
	dir := capTree(t, manifest, "", body)
	eq(t, lintTree(t, dir, ModeHost, fakeCat{}), "cap-contract-missing", "cap-api", "method-api")
	got := rules(lintTree(t, dir, ModeAuthor, fakeCat{}))
	for _, want := range []string{"cap-dynamic", "cap-unknown"} {
		if !strings.Contains(strings.Join(got, ","), want) {
			t.Fatalf("author lacks %s: %v", want, got)
		}
	}
}

func TestCapRegistryNeedsCatalogedContract(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Provides = []string{"checks@1"}
	c := mustContract(t, checksContract)
	own := map[string]capability.Contract{"checks@1": c}
	eq(t, Caps(m, own, nil, ModeRegistry), "cap-catalog")
	eq(t, Caps(m, own, fakeCat{defID: "uptime", verified: true}, ModeRegistry), "cap-unknown")
	other := mustContract(t, strings.Replace(checksContract, `"minor":0`, `"minor":1`, 1))
	eq(t, Caps(m, own, fakeCat{contracts: map[string]capability.Contract{"checks@1": other}}, ModeRegistry), "cap-unknown")
	eq(t, Caps(m, own, catWith(t, checksContract), ModeRegistry))
	eq(t, Caps(m, own, nil, ModeAuthor))
	cons := goodManifest()
	cons.HostAPI = "^1.2"
	cons.Permissions = []plugin.Permission{plugin.PermMetricsRead}
	cons.Requires = []plugin.Requirement{{Capability: "checks@1"}}
	eq(t, Caps(cons, nil, nil, ModeRegistry), "cap-catalog")
	eq(t, Caps(cons, nil, catWith(t, checksContract), ModeRegistry))
}
