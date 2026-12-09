package plugin

import (
	"reflect"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestScopeWidenedPerms(t *testing.T) {
	with := func(f func(*manifest.PermScope)) manifest.Scope {
		s := manifest.PermScope{Verbs: []string{"stop"}, Flags: []string{"kernel"}, Names: []string{"a.service"}}
		f(&s)
		return manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermLogsJournal: s}}
	}
	g := with(func(*manifest.PermScope) {})
	rows := []struct {
		name string
		next manifest.Scope
		want []manifest.Permission
	}{
		{"same", with(func(*manifest.PermScope) {}), nil},
		{"verb", with(func(s *manifest.PermScope) { s.Verbs = append(s.Verbs, "kill") }), []manifest.Permission{manifest.PermLogsJournal}},
		{"flag", with(func(s *manifest.PermScope) { s.Flags = append(s.Flags, "cmdline") }), []manifest.Permission{manifest.PermLogsJournal}},
		{"name", with(func(s *manifest.PermScope) { s.Names = append(s.Names, "b.service") }), []manifest.Permission{manifest.PermLogsJournal}},
		{"unattended", with(func(s *manifest.PermScope) { s.Unattended = true }), []manifest.Permission{manifest.PermLogsJournal}},
		{"removed verb", with(func(s *manifest.PermScope) { s.Verbs = nil }), nil},
		{"targets", with(func(s *manifest.PermScope) { s.Targets = []string{"x"} }), nil},
		{"new perm", manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"stop"}}}}, []manifest.Permission{manifest.PermDockerControl}},
	}
	for _, r := range rows {
		if got := ScopeWidened(g, r.next); !reflect.DeepEqual(got, r.want) {
			t.Errorf("%s: %v, want %v", r.name, got, r.want)
		}
	}
	u := with(func(s *manifest.PermScope) { s.Unattended = true })
	if got := ScopeWidened(u, u); got != nil {
		t.Errorf("unattended unchanged: %v", got)
	}
}

func TestConsentLinesPermScope(t *testing.T) {
	grantable(t, manifest.PermDockerControl, manifest.PermCommandsRun, manifest.PermLogsJournal)
	m := validManifest()
	m.HostAPI = "^1.3"
	m.Permissions = []manifest.Permission{manifest.PermMetricsRead, manifest.PermLogsJournal, manifest.PermDockerControl, manifest.PermCommandsRun}
	m.PermScopes = map[manifest.Permission]manifest.PermScope{
		manifest.PermDockerControl: {Verbs: []string{"stop", "restart"}, Unattended: true},
		manifest.PermLogsJournal:   {Flags: []string{"kernel"}, Names: []string{"a.service", "b*"}},
		manifest.PermCommandsRun:   {Verbs: []string{"run"}, Names: []string{"backup"}},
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
	a.Permissions = []manifest.Permission{manifest.PermMetricsRead, manifest.PermNetICMP}
	b := scoped([]manifest.Permission{manifest.PermLogsFiles, manifest.PermMetricsRead}, []string{"/var/log/nginx/*.log", "/var/log/syslog"}, nil)
	b.ID = "gold-b"
	c := scoped([]manifest.Permission{manifest.PermResourcesRaise, manifest.PermNetOutbound}, nil, &manifest.Resources{Memory: "1G", CPU: "200%", Tasks: 256})
	c.ID = "gold-c"
	want := map[string]string{
		"gold-a": "fc60b6bc6a4e3a10e1d17a95fe6de23018488a14ec3384e9e4e1cce3afdf5bb8",
		"gold-b": "731724556538b2aab3a45074b43c99f943cc05e4d21fce63ad20f66443d7965c",
		"gold-c": "61b8a2e8c3168cdff228fde2642beaa431bdfb44dccb63fd50a5dd1927d037ed",
	}
	for _, m := range []manifest.Manifest{a, b, c} {
		if got := ConsentDigest(m, m.Permissions, "abc"); got != want[m.ID] {
			t.Errorf("%s: %s", m.ID, got)
		}
	}
}

func TestConsentDigestCoversPermScope(t *testing.T) {
	m := ticketed(t, manifest.PermScope{Verbs: []string{"restart"}})
	d := ConsentDigest(m, m.Permissions, "")
	m2 := ticketed(t, manifest.PermScope{Verbs: []string{"restart", "stop"}})
	if ConsentDigest(m2, m2.Permissions, "") == d {
		t.Fatal("digest ignores a verb")
	}
	m3 := ticketed(t, manifest.PermScope{Verbs: []string{"restart"}, Unattended: true})
	if ConsentDigest(m3, m3.Permissions, "") == d {
		t.Fatal("digest ignores unattended")
	}
	for _, v := range []manifest.PermScope{{Verbs: []string{"restart"}, Flags: []string{"x"}}, {Verbs: []string{"restart"}, Names: []string{"n"}}} {
		a := digestLines("p", "1", []ConsentLine{{Name: "docker.control", Details: manifest.PermDetails(manifest.PermScope{Verbs: []string{"restart"}})}})
		b := digestLines("p", "1", []ConsentLine{{Name: "docker.control", Details: manifest.PermDetails(v)}})
		if a == b {
			t.Fatalf("digest ignores %+v", v)
		}
	}
	g := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"web"}}}}
	g2 := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: []string{"restart"}, Targets: []string{"db"}}}}
	if len(ScopeWidened(g, g2)) != 0 {
		t.Fatal("targets widen")
	}
}
