package plugincheck

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func rules(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Rule)
	}
	sort.Strings(out)
	return out
}

func eq(t *testing.T, got []Finding, want ...string) {
	t.Helper()
	sort.Strings(want)
	if g := strings.Join(rules(got), ","); g != strings.Join(want, ",") {
		t.Fatalf("rules = %s, want %s (%v)", g, strings.Join(want, ","), got)
	}
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func goodManifest() manifest.Manifest {
	return manifest.Manifest{
		Schema: 1, ID: "demo", Name: "Demo", Version: "1.0.0", Publisher: "Me", Description: "Demo plugin", License: "Apache-2.0",
		Homepage: "https://example.com/demo", HostAPI: "^1.0", Permissions: []manifest.Permission{manifest.PermMetricsPublish},
		PermissionReasons: map[manifest.Permission]string{manifest.PermMetricsPublish: "publishes demo series"},
	}
}

func TestManifestRulesByMode(t *testing.T) {
	eq(t, Manifest(goodManifest(), ModeRegistry))
	m := goodManifest()
	m.ID = "Bad ID"
	m.Version = "one"
	m.HostAPI = "1"
	m.Publisher = ""
	m.Description = strings.Repeat("x", 161)
	m.License = ""
	m.Homepage = ""
	m.PermissionReasons = nil
	m.ConfigSchema = &manifest.ConfigSchema{Type: "object", Properties: map[string]*manifest.SchemaProp{"a": {Type: "string", Title: "A"}}}
	m.Contributes.Channels = []manifest.ChannelDecl{{Kind: "x", Title: "X"}}
	host := []string{"id", "semver", "host_api", "config-title", "channels-api"}
	eq(t, Manifest(m, ModeHost), host...)
	eq(t, Manifest(m, ModeAuthor), host...)
	eq(t, Manifest(m, ModeRegistry), append(host, "publisher", "description", "license", "source", "perm-reason")...)
	if n := len(Errors([]Finding{{Rule: "a", Warn: true}, {Rule: "b"}}, ModeAuthor)); n != 1 {
		t.Fatalf("author errors = %d", n)
	}
	if n := len(Errors([]Finding{{Rule: "a", Warn: true}, {Rule: "b"}}, ModeRegistry)); n != 2 {
		t.Fatalf("registry errors = %d", n)
	}
}

func TestReadmePermsMismatch(t *testing.T) {
	dir := t.TempDir()
	m := goodManifest()
	write(t, dir, "README.md", "# Demo\n")
	fs, _ := readmeFindings(dir, m)
	eq(t, fs, "readme-perms")
	write(t, dir, "plugin.json", `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"^1.0","permissions":["metrics.publish"],"permission_reasons":{"metrics.publish":"publishes demo series"},"binaries":[],"contributes":{}}`)
	if err := Fix(dir); err != nil {
		t.Fatal(err)
	}
	fs, _ = readmeFindings(dir, m)
	eq(t, fs)
	b, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	if !strings.Contains(string(b), "- `metrics.publish` (low): publishes demo series") || !strings.Contains(string(b), "## Permissions") {
		t.Fatalf("%s", b)
	}
	write(t, dir, "README.md", strings.Replace(string(b), "publishes demo series", "stale", 1)+"tail\n")
	fs, _ = readmeFindings(dir, m)
	eq(t, fs, "readme-perms")
	if err := Fix(dir); err != nil {
		t.Fatal(err)
	}
	b2, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	if strings.Contains(string(b2), "stale") || !strings.HasSuffix(string(b2), "tail\n") || strings.Count(string(b2), "## Permissions") != 1 {
		t.Fatalf("%s", b2)
	}
	fs, _ = readmeFindings(dir, m)
	eq(t, fs)
}

func scopedManifest(perms []manifest.Permission, logs []string, res *manifest.Resources) manifest.Manifest {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Permissions = perms
	m.LogFiles = logs
	m.Resources = res
	m.PermissionReasons = map[manifest.Permission]string{}
	for _, p := range perms {
		m.PermissionReasons[p] = "needed"
	}
	return m
}

func TestPermAPIRule(t *testing.T) {
	m := scopedManifest([]manifest.Permission{manifest.PermNetICMP}, nil, nil)
	m.HostAPI = "^1.1"
	fs := Manifest(m, ModeHost)
	eq(t, fs, "perm-api")
	if fs[0].Warn || fs[0].Msg != "net.icmp needs host_api ^1.2; plugin declares ^1.1" {
		t.Fatalf("%+v", fs[0])
	}
}

func TestResourcesCeilingRule(t *testing.T) {
	m := scopedManifest([]manifest.Permission{manifest.PermResourcesRaise}, nil, &manifest.Resources{Memory: "2G"})
	fs := Manifest(m, ModeAuthor)
	eq(t, fs, "resources-ceiling")
	if !fs[0].Warn || len(Errors(fs, ModeAuthor)) != 0 || len(Errors(fs, ModeRegistry)) != 1 {
		t.Fatalf("%+v", fs)
	}
	eq(t, Manifest(m, ModeHost))
	m.Resources = &manifest.Resources{Memory: "1G", CPU: "200%", Tasks: 512}
	eq(t, Manifest(m, ModeRegistry))
	m.Resources = &manifest.Resources{CPU: "300%", Tasks: 600}
	eq(t, Manifest(m, ModeRegistry), "resources-ceiling", "resources-ceiling")
}

func TestLogfilesRootRule(t *testing.T) {
	m := scopedManifest([]manifest.Permission{manifest.PermLogsFiles}, []string{"/srv/app/logs/*.log"}, nil)
	fs := Manifest(m, ModeAuthor)
	eq(t, fs, "logfiles-root")
	if !fs[0].Warn || len(Errors(fs, ModeAuthor)) != 0 || len(Errors(fs, ModeRegistry)) != 1 {
		t.Fatalf("%+v", fs)
	}
	eq(t, Manifest(m, ModeHost))
	m.LogFiles = []string{"/var/log/nginx/*.log", "/var/log/syslog"}
	eq(t, Manifest(m, ModeRegistry))
}

func TestReadmeBlockListsScope(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "plugin.json", `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"^1.2","permissions":["logs.files","resources.raise"],"permission_reasons":{"logs.files":"tails nginx","resources.raise":"parses big logs"},"log_files":["/var/log/nginx/*.log"],"resources":{"memory":"1G"},"binaries":[],"contributes":{}}`)
	m := scopedManifest([]manifest.Permission{manifest.PermLogsFiles, manifest.PermResourcesRaise}, []string{"/var/log/nginx/*.log"}, &manifest.Resources{Memory: "1G"})
	m.PermissionReasons = map[manifest.Permission]string{manifest.PermLogsFiles: "tails nginx", manifest.PermResourcesRaise: "parses big logs"}
	block := PermissionsBlock(m)
	want := "- `logs.files` (medium): tails nginx\n  - `/var/log/nginx/*.log`\n- `resources.raise` (medium): parses big logs\n  - `memory 1G (default 256M)`\n"
	if !strings.Contains(block, want) {
		t.Fatalf("%s", block)
	}
	if err := Fix(dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	if !strings.Contains(string(b), want) {
		t.Fatalf("%s", b)
	}
	fs, _ := readmeFindings(dir, m)
	eq(t, fs)
}

func TestPermCountWarns(t *testing.T) {
	m := goodManifest()
	m.Permissions = []manifest.Permission{manifest.PermHostPower, manifest.PermPackagesUpgrade}
	m.PermissionReasons = map[manifest.Permission]string{manifest.PermHostPower: "r", manifest.PermPackagesUpgrade: "r"}
	m.HostAPI = "^1.3"
	fs := Manifest(m, ModeRegistry)
	eq(t, fs, "perm-count")
	if !fs[0].Warn {
		t.Fatal("not a warning")
	}
	eq(t, Manifest(m, ModeAuthor))
	m.Permissions = []manifest.Permission{manifest.PermHostPower}
	eq(t, Manifest(m, ModeRegistry))
	m.Permissions = []manifest.Permission{manifest.PermMetricsRead, manifest.PermMetricsPublish, manifest.PermAlertsRead, manifest.PermDockerRead, manifest.PermFleetRead, manifest.PermHWGPU, manifest.PermNetICMP, manifest.PermHostInfo, manifest.PermNetInfo}
	m.PermissionReasons = nil
	for _, p := range m.Permissions {
		if m.PermissionReasons == nil {
			m.PermissionReasons = map[manifest.Permission]string{}
		}
		m.PermissionReasons[p] = "r"
	}
	eq(t, Manifest(m, ModeRegistry), "perm-count")
}

func TestReadmeBlockListsTierAndVerbs(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = []manifest.Permission{manifest.PermDockerControl}
	m.PermissionReasons = map[manifest.Permission]string{manifest.PermDockerControl: "restarts containers"}
	m.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart", "stop"}}}
	want := "- `docker.control` (high): restarts containers\n  - `verbs: restart, stop`\n"
	if block := PermissionsBlock(m); !strings.Contains(block, want) {
		t.Fatalf("%s", block)
	}
}

const checksContract = `{"capability":"checks@1","minor":0,"title":"Checks","requires_permissions":["metrics.read"],
 "series":[{"pattern":"check.<name>.up"}],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}},
             {"method":"run","request":{"type":"object"},"response":{"type":"object"}}]}`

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
	cons.Permissions = []manifest.Permission{manifest.PermMetricsRead}
	cons.Requires = []manifest.Requirement{{Capability: "checks@1"}}
	eq(t, Caps(cons, nil, nil, ModeRegistry), "cap-catalog")
	eq(t, Caps(cons, nil, catWith(t, checksContract), ModeRegistry))
}

func TestProviderUnattendedWarns(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = []manifest.Permission{manifest.PermDockerControl}
	m.PermissionReasons = map[manifest.Permission]string{manifest.PermDockerControl: "restarts containers"}
	m.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}, Unattended: true}}
	m.Provides = []string{"restarter@1"}
	for _, mode := range []Mode{ModeAuthor, ModeRegistry} {
		fs := Manifest(m, mode)
		var got *Finding
		for i := range fs {
			if fs[i].Rule == "provider-unattended" {
				got = &fs[i]
			}
		}
		if got == nil || !got.Warn || !got.Note || !strings.Contains(got.Msg, "restarter@1") || !strings.Contains(got.Msg, "docker.control") {
			t.Fatalf("mode %d: %+v", mode, fs)
		}
		if errs := Errors(fs, mode); len(errs) != 0 {
			t.Fatalf("mode %d refuses: %+v", mode, errs)
		}
		kept, notes := splitNotes(fs)
		if len(kept) != len(fs)-1 || len(notes) != 1 || !strings.HasPrefix(notes[0], "provider-unattended: ") {
			t.Fatalf("%+v %q", kept, notes)
		}
	}
	if fs := Manifest(m, ModeHost); len(fs) != 0 {
		t.Fatalf("host mode: %+v", fs)
	}
	attended := m
	attended.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}}}
	notProvider := m
	notProvider.Provides = nil
	for _, x := range []manifest.Manifest{attended, notProvider} {
		if fs := Manifest(x, ModeRegistry); strings.Contains(strings.Join(rules(fs), ","), "provider-unattended") {
			t.Fatalf("%+v", fs)
		}
	}
}

func TestErrorsReadPermAPIRule(t *testing.T) {
	m := scopedManifest([]manifest.Permission{manifest.PermErrorsRead}, nil, nil)
	m.HostAPI = "^1.3"
	fs := Manifest(m, ModeHost)
	eq(t, fs, "perm-api")
	if fs[0].Msg != "errors.read needs host_api ^1.4; plugin declares ^1.3" {
		t.Fatalf("%+v", fs[0])
	}
	m.HostAPI = "^1.4"
	eq(t, Manifest(m, ModeHost))
}
