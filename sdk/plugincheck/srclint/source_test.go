package srclint

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	. "github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const mainHead = "package main\n\nimport \"example.com/pluginsdk\"\n\nvar p = pluginsdk.New(pluginsdk.Options{})\n\n"

func srcFindings(t *testing.T, m manifest.Manifest, body string) []Finding {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "main.go", body)
	write(t, dir, "main_test.go", "package main\n\nimport \"net\"\n\nvar _ = net.Listen\n")
	fs, err := Source(dir, m, nil, nil)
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

func TestDirModes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "plugin.json", `{"schema":1,"id":"demo","name":"Demo","version":"1.0.0","publisher":"Me","description":"d","host_api":"^1.0","permissions":["metrics.publish","alerts.raise"],"binaries":[],"contributes":{}}`)
	write(t, dir, "main.go", mainHead+"func f() { p.Publish(0, nil); p.Notify(\"a\", \"b\", \"c\") }\n")
	fs, err := Lint(dir, ModeHost, Options{Source: Source})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, fs, "method-api")
	fs, _ = Lint(dir, ModeAuthor, Options{Source: Source})
	eq(t, fs, "method-api", "perm-undeclared", "perm-unused")
	fs, _ = Lint(dir, ModeRegistry, Options{Source: Source})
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

func TestResourcesRaiseCountsAsUsed(t *testing.T) {
	m := scopedManifest([]manifest.Permission{manifest.PermResourcesRaise}, nil, &manifest.Resources{Memory: "512M"})
	eq(t, srcFindings(t, m, "package main\n"))
	m.Resources = nil
	eq(t, srcFindings(t, m, "package main\n"), "perm-unused")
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

func TestContainerActionMapsToDockerControl(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = nil
	src := mainHead + "func f() { p.ContainerAction(protocol.ContainerActionRequest{Name: \"web\", Verb: \"restart\"}) }\n"
	eq(t, srcFindings(t, m, src), "perm-undeclared")
	m.Permissions = []manifest.Permission{manifest.PermDockerControl}
	eq(t, srcFindings(t, m, src))
	m.HostAPI = "^1.2"
	eq(t, srcFindings(t, m, src), "method-api")
}

func TestDockerPruneMapsToDockerPrune(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = nil
	src := mainHead + "func f() { p.DockerPrune(\"dangling\", \"\") }\n"
	eq(t, srcFindings(t, m, src), "perm-undeclared")
	m.Permissions = []manifest.Permission{manifest.PermDockerPrune}
	eq(t, srcFindings(t, m, src))
	m.HostAPI = "^1.2"
	eq(t, srcFindings(t, m, src), "method-api")
}

func TestComposeUpdateMapsToDockerUpdate(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = nil
	src := mainHead + "func f() { p.ComposeUpdate(\"shop\", \"\") }\n"
	eq(t, srcFindings(t, m, src), "perm-undeclared")
	m.Permissions = []manifest.Permission{manifest.PermDockerUpdate}
	eq(t, srcFindings(t, m, src))
	m.HostAPI = "^1.2"
	eq(t, srcFindings(t, m, src), "method-api")
}

func TestErrorsCallNeedsErrorsRead(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.4"
	m.Permissions = nil
	src := mainHead + "func f() { _, _ = p.JournalErrors(protocol.ErrorsQuery{}); _, _ = p.JournalError(\"e\") }\n"
	fs := srcFindings(t, m, src)
	eq(t, fs, "perm-undeclared")
	if !strings.Contains(fs[0].Msg, "errors.read") {
		t.Fatalf("%+v", fs[0])
	}
	m.Permissions = []manifest.Permission{manifest.PermErrorsRead}
	eq(t, srcFindings(t, m, src))
	m.HostAPI = "^1.3"
	eq(t, srcFindings(t, m, src), "method-api", "method-api")
}

func TestReportErrorNeedsNoPermission(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.4"
	m.Permissions = nil
	src := mainHead + "func f() { p.ReportError(nil, nil) }\n"
	eq(t, srcFindings(t, m, src))
}

func TestErrorMethodOfErrorsIsNoFinding(t *testing.T) {
	m := goodManifest()
	m.HostAPI = "^1.3"
	m.Permissions = nil
	src := "package main\n\nimport \"errors\"\n\ntype v struct{}\n\nfunc (v) Errors() []error { return nil }\n\n" +
		"func f(err error, x interface{ Errors() []error }) string {\n\t_ = x.Errors()\n\treturn err.Error() + errors.Join(err).Error()\n}\n"
	eq(t, srcFindings(t, m, src))
}
