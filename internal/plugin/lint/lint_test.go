package lint

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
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

const mainHead = "package main\n\nimport \"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk\"\n\nvar p = pluginsdk.New(pluginsdk.Options{})\n\n"

func srcFindings(t *testing.T, m manifest.Manifest, body string) []Finding {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "main.go", body)
	write(t, dir, "main_test.go", "package main\n\nimport \"net\"\n\nvar _ = net.Listen\n")
	fs, err := Source(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestSourceDetectsUndeclaredNet(t *testing.T) {
	m := goodManifest()
	fs := srcFindings(t, m, "package main\n\nimport \"net/http\"\n\nfunc f() { _, _ = http.Get(\"x\") }\n")
	eq(t, fs, "perm-undeclared", "perm-unused")
	if !fs[0].Warn && !fs[1].Warn {
		t.Fatal("perm-unused must warn")
	}
	m.Permissions = append(m.Permissions, manifest.PermNetOutbound)
	eq(t, srcFindings(t, m, "package main\n\nimport \"net/http\"\n\nvar c = http.Client{}\n"), "perm-unused")
}

func TestSourceMappings(t *testing.T) {
	m := goodManifest()
	m.Permissions = nil
	cases := []struct {
		name, src string
		want      []string
	}{
		{"listen", "package main\n\nimport \"net\"\n\nfunc f() { net.Listen(\"tcp\", \":1\") }\n", []string{"perm-undeclared"}},
		{"gpu", "package main\n\nvar s = \"/usr/bin/nvidia-smi\"\n", []string{"perm-undeclared"}},
		{"sdk", mainHead + "func f() { p.Snapshot(); p.ContainerLogs(\"a\", 1) }\n", []string{"perm-undeclared", "perm-undeclared", "perm-undeclared"}},
		{"local method not sdk", "package main\n\ntype S struct{}\n\nfunc (S) Notify() {}\n\nfunc f(s S) { s.Notify() }\n", nil},
	}
	for _, c := range cases {
		eq(t, srcFindings(t, m, c.src), c.want...)
	}
}

func TestSourceMethodAPI(t *testing.T) {
	m := goodManifest()
	m.Permissions = []manifest.Permission{manifest.PermNotifySend}
	eq(t, srcFindings(t, m, mainHead+"func f() { p.Notify(\"a\", \"b\", \"info\") }\n"), "method-api")
	m.HostAPI = "^1.1"
	eq(t, srcFindings(t, m, mainHead+"func f() { p.Notify(\"a\", \"b\", \"info\") }\n"))
}

func TestSourceUnusedPermWithReasonStillWarns(t *testing.T) {
	m := goodManifest()
	m.Permissions = append(m.Permissions, manifest.PermAlertsRaise)
	m.PermissionReasons[manifest.PermAlertsRaise] = "raises alerts"
	fs := srcFindings(t, m, mainHead+"func f() { p.Publish(0, nil) }\n")
	eq(t, fs, "perm-unused")
	if !fs[0].Warn {
		t.Fatal("not a warning")
	}
}

func TestSourceSeriesPrefix(t *testing.T) {
	m := goodManifest()
	m.Permissions = []manifest.Permission{manifest.PermMetricsPublish, manifest.PermAlertsRaise}
	fs := srcFindings(t, m, mainHead+"func f() {\n\tp.Publish(0, map[string]float64{\"demo.x\": 1, \"ok\": 2})\n\tp.RaiseAlert(\"demo.k\", \"warn\", \"t\", \"b\")\n\tp.ResolveAlert(\"fine\", \"b\")\n}\n")
	eq(t, fs, "series-prefix", "series-prefix")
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

func TestDirModes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "plugin.json", `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"^1.0","permissions":["metrics.publish","alerts.raise"],"binaries":[],"contributes":{}}`)
	write(t, dir, "main.go", mainHead+"func f() { p.Publish(0, nil); p.Notify(\"a\", \"b\", \"c\") }\n")
	fs, err := Dir(dir, ModeHost)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, fs, "method-api")
	fs, _ = Dir(dir, ModeAuthor)
	eq(t, fs, "method-api", "perm-undeclared", "perm-unused")
	fs, _ = Dir(dir, ModeRegistry)
	if len(Errors(fs, ModeRegistry)) != len(fs) || len(fs) < 8 {
		t.Fatalf("%v", fs)
	}
}

func TestSourceMethodValueCountsAsUse(t *testing.T) {
	m := goodManifest()
	m.Permissions = []manifest.Permission{manifest.PermNotifySend}
	m.HostAPI = "^1.1"
	eq(t, srcFindings(t, m, mainHead+"func f() { g := p.Notify; _ = g }\n"))
}

func TestSourceServerOnlyNetIsNotOutbound(t *testing.T) {
	m := goodManifest()
	m.Permissions = nil
	src := "package main\n\nimport (\n\t\"net\"\n\t\"net/http\"\n)\n\nvar _ = http.Server{}\n\nfunc f() { _, _, _ = net.SplitHostPort(\"a:1\"); _ = net.ParseIP(\"::1\") }\n"
	eq(t, srcFindings(t, m, src))
}

func TestSourceClientCallsAreOutbound(t *testing.T) {
	m := goodManifest()
	m.Permissions = nil
	for _, body := range []string{
		"func f() { http.Post(\"x\", \"\", nil) }",
		"func f() { _ = http.DefaultClient }",
		"func f() { http.NewRequest(\"GET\", \"x\", nil) }",
	} {
		eq(t, srcFindings(t, m, "package main\n\nimport \"net/http\"\n\n"+body+"\n"), "perm-undeclared")
	}
	eq(t, srcFindings(t, m, "package main\n\nimport \"net\"\n\nfunc f() { net.LookupHost(\"x\") }\n"), "perm-undeclared")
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

func TestResourcesRaiseCountsAsUsed(t *testing.T) {
	m := scopedManifest([]manifest.Permission{manifest.PermResourcesRaise}, nil, &manifest.Resources{Memory: "512M"})
	eq(t, srcFindings(t, m, "package main\n"))
	m.Resources = nil
	eq(t, srcFindings(t, m, "package main\n"), "perm-unused")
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

func TestPingMapsToNetICMP(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Permissions = nil
	eq(t, srcFindings(t, m, mainHead+"func f() { p.Ping(plugin.PingRequest{Host: \"a\"}) }\n"), "perm-undeclared")
	m.Permissions = []manifest.Permission{manifest.PermNetICMP}
	eq(t, srcFindings(t, m, mainHead+"func f() { p.Ping(plugin.PingRequest{Host: \"a\"}) }\n"))
	fs := srcFindings(t, m, mainHead+"func f() {}\n")
	eq(t, fs, "perm-unused")
	if !fs[0].Warn {
		t.Fatal("not a warning")
	}
}

func TestICMPDirectWarns(t *testing.T) {
	m := goodManifest()
	m.Permissions = nil
	for _, src := range []string{
		"package main\n\nvar n = \"ip4:icmp\"\n",
		"package main\n\nvar n = \"ip6:ipv6-icmp\"\n",
		"package main\n\nimport \"syscall\"\n\nvar p = syscall.IPPROTO_ICMP\n",
		"package main\n\nimport \"syscall\"\n\nvar t = syscall.SOCK_RAW\n",
		"package main\n\nimport _ \"golang.org/x/net/icmp\"\n",
	} {
		fs := srcFindings(t, m, src)
		eq(t, fs, "icmp-direct")
		if !fs[0].Warn || !strings.Contains(fs[0].Msg, "Plugin.Ping") {
			t.Errorf("%q: %+v", src, fs)
		}
	}
	eq(t, srcFindings(t, m, "package main\n\nvar n = \"tcp\"\n"))
}

func TestLogMethodsMapToLogsFiles(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Permissions = nil
	m.LogFiles = nil
	for _, call := range []string{
		"p.LogFiles()", "p.ReadLogFile(plugin.ReadLogFileRequest{})", "p.FollowLogFile(nil, \"/x\", nil)", "p.FollowLogFileWith(nil, \"/x\", pluginsdk.LogFollowOptions{}, nil)",
	} {
		eq(t, srcFindings(t, m, mainHead+"func f() { "+call+" }\n"), "perm-undeclared")
	}
	m.Permissions = []manifest.Permission{manifest.PermLogsFiles}
	m.LogFiles = []string{"/var/log/nginx/*.log"}
	eq(t, srcFindings(t, m, mainHead+"func f() { p.FollowLogFile(nil, \"/var/log/nginx/access.log\", nil) }\n"))
	fs := srcFindings(t, m, mainHead+"func f() {}\n")
	eq(t, fs, "perm-unused")
	m.HostAPI = "^1.1"
	eq(t, srcFindings(t, m, mainHead+"func f() { p.LogFiles() }\n"), "method-api")
}

func TestLogfilesDirectWarns(t *testing.T) {
	m := goodManifest()
	m.Permissions = nil
	for _, src := range []string{
		"package main\n\nvar f = \"/var/log/nginx/access.log\"\n",
		"package main\n\nvar f = \"/var/log\"\n",
		"package main\n\nvar f = \"/var/log/\"\n",
		"package main\n\nimport \"os\"\n\nfunc f() { os.Open(\"/var/log/syslog\") }\n",
	} {
		fs := srcFindings(t, m, src)
		eq(t, fs, "logfiles-direct")
		if !fs[0].Warn || !strings.Contains(fs[0].Msg, "logs.files") {
			t.Errorf("%q: %+v", src, fs)
		}
	}
	eq(t, srcFindings(t, m, "package main\n\nvar f = \"/var/logs/x\"\n"))
	eq(t, srcFindings(t, m, "package main\n\nvar f = \"/srv/var/log/x\"\n"))
}

func TestLogfilesDirectSkipsPathsGivenToHostMethods(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.2"
	m.Permissions = []manifest.Permission{manifest.PermLogsFiles}
	m.LogFiles = []string{"/var/log/nginx/*.log"}
	eq(t, srcFindings(t, m, mainHead+"const logPath = \"/var/log/nginx/access.log\"\n\nfunc f() { p.FollowLogFile(nil, logPath, nil) }\n"))
	eq(t, srcFindings(t, m, mainHead+"func f() { p.ReadLogFile(plugin.ReadLogFileRequest{Path: \"/var/log/nginx/access.log\"}) }\n"))
	eq(t, srcFindings(t, m, mainHead+"const other = \"/var/log/nginx/error.log\"\n\nfunc f() { p.LogFiles() }\n"), "logfiles-direct")
}

func withProbe(t *testing.T, name string, p manifest.Permission) {
	t.Helper()
	protocol.ProbePerm[name] = p
	t.Cleanup(func() { delete(protocol.ProbePerm, name) })
}

func TestProbeLiteralMapsToPermission(t *testing.T) {
	withProbe(t, "ps-list", manifest.PermProcRead)
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = nil
	src := mainHead + "func f() { p.Probe(\"ps-list\", \"\") }\n"
	eq(t, srcFindings(t, m, src), "perm-undeclared")
	m.Permissions = []manifest.Permission{manifest.PermProcRead}
	eq(t, srcFindings(t, m, src))
	m.HostAPI = "^1.2"
	eq(t, srcFindings(t, m, src), "method-api")
}

func TestProbeDynamicWarns(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = nil
	fs := srcFindings(t, m, mainHead+"func f(n string) { p.Probe(n, \"\") }\n")
	eq(t, fs, "probe-dynamic")
	if !fs[0].Warn {
		t.Fatal("not a warning")
	}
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

func TestProbeUnknownWarns(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = nil
	fs := srcFindings(t, m, mainHead+"func f() { p.Probe(\"no-such-probe\", \"\") }\n")
	eq(t, fs, "probe-unknown")
	if !fs[0].Warn {
		t.Fatal("not a warning")
	}
}
