package plugin

import (
	"reflect"
	"strings"
	"testing"
)

func ticketed(t *testing.T, ps PermScope, perms ...Permission) Manifest {
	t.Helper()
	grantable(t, PermDockerControl, PermCommandsRun, PermLogsJournal, PermCertsRead, PermDockerPrune, PermProcRead, PermCronRead)
	m := validManifest()
	m.HostAPI = "^1.3"
	m.Permissions = append([]Permission{PermMetricsRead}, perms...)
	if len(perms) == 0 {
		m.Permissions = append(m.Permissions, PermDockerControl)
	}
	m.PermScopes = map[Permission]PermScope{m.Permissions[len(m.Permissions)-1]: ps}
	return m
}

func TestManifestScopeRules(t *testing.T) {
	big := make([]string, 17)
	for i := range big {
		big[i] = "u" + string(rune('a'+i)) + ".service"
	}
	rows := []struct {
		name  string
		perms []Permission
		ps    PermScope
		extra func(*Manifest)
		want  string
	}{
		{"ok", nil, PermScope{Verbs: []string{"restart"}}, nil, ""},
		{"ok unattended", nil, PermScope{Verbs: []string{"restart"}, Unattended: true}, nil, ""},
		{"undeclared key", nil, PermScope{Verbs: []string{"restart"}}, func(m *Manifest) { m.PermScopes[PermDockerPrune] = PermScope{Verbs: []string{"dangling"}} }, "manifest: scope: docker.prune is not a declared permission"},
		{"no scope shape", nil, PermScope{Verbs: []string{"restart"}}, func(m *Manifest) { m.PermScopes[PermMetricsRead] = PermScope{Flags: []string{"x"}} }, "manifest: scope: metrics.read takes no scope"},
		{"empty verbs", nil, PermScope{}, nil, "manifest: scope: docker.control needs at least one verb"},
		{"unknown verb", nil, PermScope{Verbs: []string{"explode"}}, nil, `manifest: scope: docker.control: unknown verb "explode"`},
		{"dup verb", nil, PermScope{Verbs: []string{"stop", "stop"}}, nil, `manifest: scope: docker.control: duplicate verb "stop"`},
		{"missing entry", nil, PermScope{}, func(m *Manifest) { m.PermScopes = nil }, "manifest: scope: docker.control needs a scope entry"},
		{"unknown flag", []Permission{PermLogsJournal}, PermScope{Flags: []string{"root"}, Names: []string{"a.service"}}, nil, `manifest: scope: logs.journal: unknown flag "root"`},
		{"unit names", []Permission{PermLogsJournal}, PermScope{Names: []string{"nginx.service", "a*"}}, nil, ""},
		{"unit name bad", []Permission{PermLogsJournal}, PermScope{Names: []string{"a b"}}, nil, `manifest: scope: logs.journal: name "a b" is invalid`},
		{"unit name star only", []Permission{PermLogsJournal}, PermScope{Names: []string{"*"}}, nil, "is invalid"},
		{"unit name dash", []Permission{PermLogsJournal}, PermScope{Names: []string{"-x"}}, nil, `name "-x" is invalid`},
		{"unit name newline", []Permission{PermLogsJournal}, PermScope{Names: []string{"a\n"}}, nil, "is invalid"},
		{"too many units", []Permission{PermLogsJournal}, PermScope{Names: big}, nil, "17 names; at most 16"},
		{"journal zero names", []Permission{PermLogsJournal}, PermScope{}, nil, "manifest: scope: logs.journal needs at least one name"},
		{"journal kernel only", []Permission{PermLogsJournal}, PermScope{Flags: []string{"kernel"}}, nil, ""},
		{"command ok", []Permission{PermCommandsRun}, PermScope{Verbs: []string{"run"}, Names: []string{"backup-db"}}, nil, ""},
		{"command bad", []Permission{PermCommandsRun}, PermScope{Verbs: []string{"run"}, Names: []string{"Bad"}}, nil, `name "Bad" is invalid`},
		{"command dup", []Permission{PermCommandsRun}, PermScope{Verbs: []string{"run"}, Names: []string{"a", "a"}}, nil, `duplicate name "a"`},
		{"cert ok", []Permission{PermCertsRead}, PermScope{Names: []string{"/etc/letsencrypt/live/*/fullchain.pem"}}, nil, ""},
		{"cert bad", []Permission{PermCertsRead}, PermScope{Names: []string{"/etc/*/live/x.pem"}}, nil, "manifest: scope: certs.read: cert pattern"},
		{"unattended on read", []Permission{PermProcRead}, PermScope{Flags: []string{"cmdline"}, Unattended: true}, nil, "manifest: scope: proc.read: unattended is not allowed"},
		{"targets", nil, PermScope{Verbs: []string{"restart"}, Targets: []string{"all"}}, nil, "manifest: scope: docker.control: targets are chosen by the admin, not the manifest"},
	}
	for _, r := range rows {
		m := ticketed(t, r.ps, r.perms...)
		if r.extra != nil {
			r.extra(&m)
		}
		err := m.Validate()
		switch {
		case r.want == "" && err != nil:
			t.Errorf("%s: %v", r.name, err)
		case r.want != "" && (err == nil || !strings.Contains(err.Error(), r.want)):
			t.Errorf("%s: got %v, want %q", r.name, err, r.want)
		}
	}
}

func TestManifestScopeNeedsHostAPI13(t *testing.T) {
	m := ticketed(t, PermScope{Verbs: []string{"restart"}})
	m.HostAPI = "^1.2"
	if errs := ManifestMinAPIErrors(m); len(errs) == 0 || !strings.Contains(errs[0].Error(), "scope needs host_api ^1.3") {
		t.Fatalf("%v", errs)
	}
	m.PermScopes = nil
	m.Contributes.Actions = []ActionDecl{{ID: "a", Label: "A", MinRole: RoleAdmin, Verb: "restart"}}
	if errs := ManifestMinAPIErrors(m); len(errs) == 0 || !strings.Contains(errs[0].Error(), "verb needs host_api ^1.3") {
		t.Fatalf("%v", errs)
	}
}

func TestActionRulesForTicketedPermission(t *testing.T) {
	act := func(mut func(*ActionDecl)) Manifest {
		m := ticketed(t, PermScope{Verbs: []string{"restart"}})
		a := ActionDecl{ID: "restart", Label: "Restart", MinRole: RoleAdmin, Permission: PermDockerControl, Mutating: true, Verb: "restart"}
		if mut != nil {
			mut(&a)
		}
		m.Contributes.Actions = []ActionDecl{a}
		return m
	}
	if err := act(nil).Validate(); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		name string
		mut  func(*ActionDecl)
		want string
	}{
		{"role", func(a *ActionDecl) { a.MinRole = RoleResponder }, `action "restart" needs min_role admin for docker.control`},
		{"mutating", func(a *ActionDecl) { a.Mutating = false }, `action "restart" needs mutating true for docker.control`},
		{"verb outside", func(a *ActionDecl) { a.Verb = "kill" }, `action "restart" needs a verb in the docker.control scope`},
		{"verb empty", func(a *ActionDecl) { a.Verb = "" }, `action "restart" needs a verb in the docker.control scope`},
		{"verb without permission", func(a *ActionDecl) { a.Permission = ""; a.Mutating = false }, `action "restart": verb needs a ticketed permission`},
		{"verb on read permission", func(a *ActionDecl) { a.Permission = PermMetricsRead }, `action "restart": verb needs a ticketed permission`},
	}
	for _, r := range rows {
		if err := act(r.mut).Validate(); err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%s: %v, want %q", r.name, err, r.want)
		}
	}
}

func TestValidCertPattern(t *testing.T) {
	for _, p := range []string{"/etc/letsencrypt/live/*/fullchain.pem", "/etc/ssl/certs/host.pem", "/*/cert.pem"} {
		if err := ValidCertPattern(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"/etc/*/live/x.pem", "/etc/letsencrypt/*/*/cert.pem", "/etc/letsencrypt/live/ab*/cert.pem", "/etc/letsencrypt/live/*/*", "relative/*/x.pem", "/etc/letsencrypt/live/*/../x.pem"} {
		if err := ValidCertPattern(p); err == nil {
			t.Errorf("%s accepted", p)
		}
	}
}

func TestValidTargets(t *testing.T) {
	ok := []struct {
		p  Permission
		ts []string
	}{
		{PermDockerControl, []string{"all"}}, {PermDockerControl, []string{"label"}}, {PermDockerControl, []string{"db", "web-*"}},
		{PermDockerControl, nil}, {PermSystemdControl, []string{"nginx.service", "x.timer"}},
		{PermSystemdControl, []string{`foo\x2dbar.service`}}, {PermProcSignal, []string{"nginx"}}, {PermFilesUsage, []string{"/var/lib"}},
		{PermDockerUpdate, []string{"all"}}, {PermGuestsControl, []string{"vm1", "vm-*"}},
	}
	for _, r := range ok {
		if err := ValidTargets(r.p, r.ts); err != nil {
			t.Errorf("%s %v: %v", r.p, r.ts, err)
		}
	}
	many := make([]string, 65)
	for i := range many {
		many[i] = "c" + strings.Repeat("a", i)
	}
	bad := []struct {
		name string
		p    Permission
		ts   []string
		want string
	}{
		{"all with other", PermDockerControl, []string{"all", "db"}, "all must stand alone"},
		{"space", PermDockerControl, []string{"Web *"}, "invalid"},
		{"star", PermDockerControl, []string{"*"}, "invalid"},
		{"mid star", PermDockerControl, []string{"a*b"}, "invalid"},
		{"dash", PermDockerControl, []string{"-rf"}, "invalid"},
		{"dotdot", PermDockerControl, []string{"../x"}, "invalid"},
		{"long", PermDockerControl, []string{strings.Repeat("a", 200)}, "invalid"},
		{"many", PermDockerControl, many, "at most 64"},
		{"dup", PermDockerControl, []string{"db", "db"}, "duplicate"},
		{"newline", PermDockerControl, []string{"db\n"}, "invalid"},
		{"all units", PermSystemdControl, []string{"all"}, "not allowed"},
		{"prefix units", PermSystemdControl, []string{"nginx*"}, "not allowed"},
		{"label projects", PermDockerUpdate, []string{"label"}, "not allowed"},
		{"one segment", PermFilesUsage, []string{"/var"}, "two"},
		{"unclean", PermFilesUsage, []string{"/var/../etc"}, "clean"},
		{"glob folder", PermFilesUsage, []string{"/var/*"}, "invalid"},
		{"space folder", PermFilesUsage, []string{"/var/a b"}, "invalid"},
		{"relative", PermFilesUsage, []string{"var/lib"}, "absolute"},
		{"proc long", PermProcSignal, []string{"abcdefghijklmnop"}, "invalid"},
		{"no targets", PermDockerPrune, []string{"x"}, "takes no targets"},
		{"unit no suffix", PermSystemdControl, []string{"nginx"}, "invalid"},
		{"empty", PermDockerControl, []string{""}, "invalid"},
		{"unit dash", PermSystemdControl, []string{"-rf.service"}, "invalid"},
		{"proc dash", PermProcSignal, []string{"-rf"}, "invalid"},
		{"rule containers", PermDockerControl, []string{"a b"}, "containers: letters, digits, _ . -, up to 128, optional trailing *"},
		{"rule units", PermSystemdControl, []string{"nginx"}, "units: a unit name ending in .service or .timer"},
		{"rule folders", PermFilesUsage, []string{"/var/a b"}, "folders: absolute clean path"},
	}
	for _, r := range bad {
		if err := ValidTargets(r.p, r.ts); err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%s: %v, want %q", r.name, err, r.want)
		}
	}
}

func TestTargetMatch(t *testing.T) {
	rows := []struct {
		g        []string
		name     string
		labelled bool
		want     bool
	}{
		{[]string{"all"}, "anything", false, true},
		{[]string{"label"}, "x", true, true},
		{[]string{"label"}, "x", false, false},
		{[]string{"web-*"}, "web-1", false, true},
		{[]string{"web-*"}, "web", false, false},
		{[]string{"db"}, "db", false, true},
		{[]string{"db"}, "db2", false, false},
		{[]string{"*"}, "x", false, false},
		{nil, "x", true, false},
	}
	for _, r := range rows {
		if got := TargetMatch(r.g, r.name, r.labelled); got != r.want {
			t.Errorf("%v %q %v: %v", r.g, r.name, r.labelled, got)
		}
	}
}

func TestPermScopeAccessors(t *testing.T) {
	s := PermScope{Verbs: []string{"stop"}, Flags: []string{"kernel"}}
	if !s.AllowsVerb("stop") || s.AllowsVerb("kill") || !s.HasFlag("kernel") || s.HasFlag("x") || (PermScope{}).AllowsVerb("") {
		t.Fatal("accessors")
	}
}

func TestScopeWidenedPerms(t *testing.T) {
	with := func(f func(*PermScope)) Scope {
		s := PermScope{Verbs: []string{"stop"}, Flags: []string{"kernel"}, Names: []string{"a.service"}}
		f(&s)
		return Scope{Perms: map[Permission]PermScope{PermLogsJournal: s}}
	}
	g := with(func(*PermScope) {})
	rows := []struct {
		name string
		next Scope
		want []Permission
	}{
		{"same", with(func(*PermScope) {}), nil},
		{"verb", with(func(s *PermScope) { s.Verbs = append(s.Verbs, "kill") }), []Permission{PermLogsJournal}},
		{"flag", with(func(s *PermScope) { s.Flags = append(s.Flags, "cmdline") }), []Permission{PermLogsJournal}},
		{"name", with(func(s *PermScope) { s.Names = append(s.Names, "b.service") }), []Permission{PermLogsJournal}},
		{"unattended", with(func(s *PermScope) { s.Unattended = true }), []Permission{PermLogsJournal}},
		{"removed verb", with(func(s *PermScope) { s.Verbs = nil }), nil},
		{"targets", with(func(s *PermScope) { s.Targets = []string{"x"} }), nil},
		{"new perm", Scope{Perms: map[Permission]PermScope{PermDockerControl: {Verbs: []string{"stop"}}}}, []Permission{PermDockerControl}},
	}
	for _, r := range rows {
		if got := ScopeWidened(g, r.next); !reflect.DeepEqual(got, r.want) {
			t.Errorf("%s: %v, want %v", r.name, got, r.want)
		}
	}
	u := with(func(s *PermScope) { s.Unattended = true })
	if got := ScopeWidened(u, u); got != nil {
		t.Errorf("unattended unchanged: %v", got)
	}
}

func TestConsentLinesPermScope(t *testing.T) {
	grantable(t, PermDockerControl, PermCommandsRun, PermLogsJournal)
	m := validManifest()
	m.HostAPI = "^1.3"
	m.Permissions = []Permission{PermMetricsRead, PermLogsJournal, PermDockerControl, PermCommandsRun}
	m.PermScopes = map[Permission]PermScope{
		PermDockerControl: {Verbs: []string{"stop", "restart"}, Unattended: true},
		PermLogsJournal:   {Flags: []string{"kernel"}, Names: []string{"a.service", "b*"}},
		PermCommandsRun:   {Verbs: []string{"run"}, Names: []string{"backup"}},
	}
	type row struct {
		name, tier string
		details    []string
	}
	var got []row
	for _, l := range ConsentLines(m, m.Permissions) {
		got = append(got, row{l.Name, l.Tier, l.Details})
	}
	want := []row{
		{"commands.run", "critical", []string{"verbs: run", "backup"}},
		{"docker.control", "high", []string{"verbs: stop, restart", "unattended: can act on its own, without anyone asking"}},
		{"logs.journal", "medium", []string{"flags: kernel", "a.service", "b*"}},
		{"metrics.read", "low", nil},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestConsentDigestStableForOldManifests(t *testing.T) {
	a := validManifest()
	a.ID = "gold-a"
	a.Permissions = []Permission{PermMetricsRead, PermNetICMP}
	b := scoped([]Permission{PermLogsFiles, PermMetricsRead}, []string{"/var/log/nginx/*.log", "/var/log/syslog"}, nil)
	b.ID = "gold-b"
	c := scoped([]Permission{PermResourcesRaise, PermNetOutbound}, nil, &Resources{Memory: "1G", CPU: "200%", Tasks: 256})
	c.ID = "gold-c"
	want := map[string]string{
		"gold-a": "fc60b6bc6a4e3a10e1d17a95fe6de23018488a14ec3384e9e4e1cce3afdf5bb8",
		"gold-b": "731724556538b2aab3a45074b43c99f943cc05e4d21fce63ad20f66443d7965c",
		"gold-c": "61b8a2e8c3168cdff228fde2642beaa431bdfb44dccb63fd50a5dd1927d037ed",
	}
	for _, m := range []Manifest{a, b, c} {
		if got := ConsentDigest(m, m.Permissions, "abc"); got != want[m.ID] {
			t.Errorf("%s: %s", m.ID, got)
		}
	}
}

func TestConsentDigestCoversPermScope(t *testing.T) {
	m := ticketed(t, PermScope{Verbs: []string{"restart"}})
	d := ConsentDigest(m, m.Permissions, "")
	m2 := ticketed(t, PermScope{Verbs: []string{"restart", "stop"}})
	if ConsentDigest(m2, m2.Permissions, "") == d {
		t.Fatal("digest ignores a verb")
	}
	m3 := ticketed(t, PermScope{Verbs: []string{"restart"}, Unattended: true})
	if ConsentDigest(m3, m3.Permissions, "") == d {
		t.Fatal("digest ignores unattended")
	}
	for _, v := range []PermScope{{Verbs: []string{"restart"}, Flags: []string{"x"}}, {Verbs: []string{"restart"}, Names: []string{"n"}}} {
		a := digestLines("p", "1", []ConsentLine{{Name: "docker.control", Details: permDetails(PermScope{Verbs: []string{"restart"}})}})
		b := digestLines("p", "1", []ConsentLine{{Name: "docker.control", Details: permDetails(v)}})
		if a == b {
			t.Fatalf("digest ignores %+v", v)
		}
	}
	g := Scope{Perms: map[Permission]PermScope{PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"web"}}}}
	g2 := Scope{Perms: map[Permission]PermScope{PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"db"}}}}
	if len(ScopeWidened(g, g2)) != 0 {
		t.Fatal("targets widen")
	}
}
