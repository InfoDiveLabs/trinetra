package plugin

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestScopeWidened(t *testing.T) {
	ng := manifest.Scope{LogFiles: []string{"/var/log/nginx/*.log"}}
	rows := []struct {
		name    string
		granted manifest.Scope
		next    manifest.Scope
		want    []manifest.Permission
	}{
		{"same", ng, ng, nil},
		{"removed", manifest.Scope{LogFiles: []string{"/var/log/nginx/*.log", "/var/log/syslog"}}, ng, nil},
		{"widened pattern", ng, manifest.Scope{LogFiles: []string{"/var/log/*.log"}}, []manifest.Permission{manifest.PermLogsFiles}},
		{"added pattern", ng, manifest.Scope{LogFiles: []string{"/var/log/nginx/*.log", "/var/log/mysql/*.log"}}, []manifest.Permission{manifest.PermLogsFiles}},
		{"memory up", manifest.Scope{Resources: &manifest.Resources{Memory: "512M"}}, manifest.Scope{Resources: &manifest.Resources{Memory: "1G"}}, []manifest.Permission{manifest.PermResourcesRaise}},
		{"memory down", manifest.Scope{Resources: &manifest.Resources{Memory: "1G"}}, manifest.Scope{Resources: &manifest.Resources{Memory: "512M"}}, nil},
		{"memory same unit", manifest.Scope{Resources: &manifest.Resources{Memory: "1G"}}, manifest.Scope{Resources: &manifest.Resources{Memory: "1024M"}}, nil},
		{"tasks newly stated", manifest.Scope{Resources: &manifest.Resources{Memory: "512M"}}, manifest.Scope{Resources: &manifest.Resources{Memory: "512M", Tasks: 128}}, []manifest.Permission{manifest.PermResourcesRaise}},
		{"first grant", manifest.Scope{}, manifest.Scope{Resources: &manifest.Resources{CPU: "100%"}}, []manifest.Permission{manifest.PermResourcesRaise}},
		{"cpu up", manifest.Scope{Resources: &manifest.Resources{CPU: "100%"}}, manifest.Scope{Resources: &manifest.Resources{CPU: "200%"}}, []manifest.Permission{manifest.PermResourcesRaise}},
		{"unparsable fails closed", manifest.Scope{Resources: &manifest.Resources{Memory: "512M"}}, manifest.Scope{Resources: &manifest.Resources{Memory: "lots"}}, []manifest.Permission{manifest.PermResourcesRaise}},
	}
	for _, r := range rows {
		if got := ScopeWidened(r.granted, r.next); !reflect.DeepEqual(got, r.want) {
			t.Errorf("%s: %v, want %v", r.name, got, r.want)
		}
	}
}

func TestConsentLinesDetails(t *testing.T) {
	m := scoped([]manifest.Permission{manifest.PermLogsFiles, manifest.PermNetICMP, manifest.PermResourcesRaise, manifest.PermMetricsRead},
		[]string{"/var/log/nginx/*.log", "/var/log/syslog"}, &manifest.Resources{Memory: "1G", CPU: "200%", Tasks: 256})
	got := ConsentLines(m, m.Permissions)
	want := []ConsentLine{
		{Name: "logs.files", Tier: "medium", Desc: "can read these log files on this host, which may contain secrets", Details: []string{"/var/log/nginx/*.log", "/var/log/syslog"}},
		{Name: "resources.raise", Tier: "medium", Desc: "can use more memory, CPU or tasks than the default plugin limits",
			Details: []string{"memory 1G (default 256M)", "cpu 200% (default 50%)", "tasks 256 (default 64)"}},
		{Name: "metrics.read", Tier: "low", Desc: "can read this host's metrics and history"},
		{Name: "net.icmp", Tier: "low", Desc: "can send ping (ICMP echo) requests to any address and look up host names"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	m.Resources = &manifest.Resources{Tasks: 256}
	if d := ConsentLines(m, []manifest.Permission{manifest.PermResourcesRaise})[0].Details; !reflect.DeepEqual(d, []string{"tasks 256 (default 64)"}) {
		t.Fatalf("partial = %v", d)
	}
}

func TestConsentDigest(t *testing.T) {
	a := scoped([]manifest.Permission{manifest.PermLogsFiles, manifest.PermMetricsRead}, []string{"/var/log/nginx/*.log"}, nil)
	b := scoped([]manifest.Permission{manifest.PermMetricsRead, manifest.PermLogsFiles}, []string{"/var/log/nginx/*.log"}, nil)
	d := ConsentDigest(a, a.Permissions, "")
	if len(d) != 64 || d != ConsentDigest(b, b.Permissions, "") {
		t.Fatalf("digest %q not stable across permission order", d)
	}
	c := a
	c.LogFiles = []string{"/var/log/nginx/*.log", "/var/log/mysql/*.log"}
	r := scoped([]manifest.Permission{manifest.PermResourcesRaise}, nil, &manifest.Resources{Memory: "1G"})
	r2 := scoped([]manifest.Permission{manifest.PermResourcesRaise}, nil, &manifest.Resources{Memory: "1G", Tasks: 100})
	if ConsentDigest(c, c.Permissions, "") == d || ConsentDigest(r, r.Permissions, "") == ConsentDigest(r2, r2.Permissions, "") {
		t.Fatal("digest ignores scope")
	}
	if !HasConsentDetails(a) || HasConsentDetails(validManifest()) {
		t.Fatal("HasConsentDetails wrong")
	}
}

func TestConsentDigestIgnoresDescriptions(t *testing.T) {
	a := []ConsentLine{{Name: "logs.files", Desc: "old wording", Details: []string{"/var/log/a.log"}}, {Name: "net.icmp", Desc: "x"}}
	b := []ConsentLine{{Name: "net.icmp", Desc: "reworded"}, {Name: "logs.files", Desc: "new wording", Details: []string{"/var/log/a.log"}}}
	if digestLines("p", "1.0.0", a) != digestLines("p", "1.0.0", b) {
		t.Fatal("digest depends on the description text")
	}
	b[1].Details = []string{"/var/log/b.log"}
	if digestLines("p", "1.0.0", a) == digestLines("p", "1.0.0", b) {
		t.Fatal("digest ignores details")
	}
}

func TestConsentDigestGolden(t *testing.T) {
	m := scoped([]manifest.Permission{manifest.PermNetICMP, manifest.PermLogsFiles}, []string{"/var/log/nginx/*.log"}, nil)
	m.ID, m.Version = "probe", "1.2.3"
	if got := ConsentDigest(m, m.Permissions, ""); got != "c9da38d4f63afc6220c779b40b211f97f4ca903eab2016f611a3ff9aa0082c76" {
		t.Fatalf("digest = %s", got)
	}
}

func TestConsentDigestCoversCapabilitiesAndPackage(t *testing.T) {
	m := validManifest()
	sha := strings.Repeat("a", 64)
	d := ConsentDigest(m, m.Permissions, sha)
	if ConsentDigest(m, m.Permissions, strings.ToUpper(sha)) != d {
		t.Fatal("hex case changed the digest")
	}
	if ConsentDigest(m, m.Permissions, strings.Repeat("b", 64)) == d {
		t.Fatal("digest ignores the package sha256")
	}
	r := m
	r.Requires = []manifest.Requirement{{Capability: "checks@1"}}
	if ConsentDigest(r, r.Permissions, sha) == d {
		t.Fatal("digest ignores requires")
	}
	o := r
	o.Requires = []manifest.Requirement{{Capability: "checks@1", Optional: true}}
	if ConsentDigest(o, o.Permissions, sha) == ConsentDigest(r, r.Permissions, sha) {
		t.Fatal("digest ignores whether a requirement is optional")
	}
	p := m
	p.Provides = []string{"checks@1"}
	if ConsentDigest(p, p.Permissions, sha) == d {
		t.Fatal("digest ignores provides")
	}
}

func controlManifest(verbs []string, unattended bool, provides ...string) manifest.Manifest {
	m := validManifest()
	m.HostAPI = "^1.3"
	m.Permissions = []manifest.Permission{manifest.PermDockerControl}
	m.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerControl: {Verbs: verbs, Unattended: unattended}}
	m.Provides = provides
	return m
}

func TestConsentSentenceFromVerbs(t *testing.T) {
	for _, c := range []struct {
		verbs []string
		desc  string
	}{
		{[]string{"start", "stop", "restart"}, "can start, stop and restart these Docker containers when an admin asks"},
		{[]string{"restart"}, "can restart these Docker containers when an admin asks"},
		{[]string{"stop", "kill"}, "can stop and kill these Docker containers when an admin asks"},
	} {
		m := controlManifest(c.verbs, false)
		l := ConsentLines(m, m.Permissions)[0]
		if l.Desc != c.desc || len(l.Details) == 0 || l.Details[0] != "verbs: "+strings.Join(c.verbs, ", ") {
			t.Errorf("%+v", l)
		}
	}
}

func TestProviderUnattendedConsentLine(t *testing.T) {
	const shared = "shared: other plugins that use this plugin's capabilities can make it act"
	p := controlManifest([]string{"restart"}, true, "restarter@1")
	l := ConsentLines(p, p.Permissions)[0]
	want := []string{"verbs: restart", "unattended: can act on its own, without anyone asking", shared}
	if !reflect.DeepEqual(l.Details, want) {
		t.Fatalf("%q", l.Details)
	}
	stripped := l
	stripped.Details = want[:2]
	if digestLines(p.ID, p.Version, []ConsentLine{l}) == digestLines(p.ID, p.Version, []ConsentLine{stripped}) {
		t.Fatal("the shared line is not in the digest")
	}
	attended := controlManifest([]string{"restart"}, false, "restarter@1")
	if ConsentDigest(p, p.Permissions, "") == ConsentDigest(attended, attended.Permissions, "") {
		t.Fatal("digest ignores unattended on a provider")
	}
	for _, m := range []manifest.Manifest{attended, controlManifest([]string{"restart"}, true)} {
		for _, d := range ConsentLines(m, m.Permissions)[0].Details {
			if strings.HasPrefix(d, "shared:") {
				t.Fatalf("%+v: %q", m.PermScopes, d)
			}
		}
	}
}

func TestPruneConsentUnusedLine(t *testing.T) {
	const unused = "unused: including every image no container uses"
	m := validManifest()
	m.HostAPI = "^1.3"
	m.Permissions = []manifest.Permission{manifest.PermDockerPrune}
	m.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerPrune: {Verbs: []string{"dangling", "unused"}}}
	l := ConsentLines(m, m.Permissions)[0]
	if l.Desc != "can delete unused Docker images and build cache to free disk space" || !reflect.DeepEqual(l.Details, []string{"verbs: dangling, unused", unused}) {
		t.Fatalf("%+v", l)
	}
	narrow := m
	narrow.PermScopes = map[manifest.Permission]manifest.PermScope{manifest.PermDockerPrune: {Verbs: []string{"dangling", "build-cache"}}}
	if d := ConsentLines(narrow, narrow.Permissions)[0].Details; slices.Contains(d, unused) {
		t.Fatalf("%q", d)
	}
	if ConsentDigest(m, m.Permissions, "") == ConsentDigest(narrow, narrow.Permissions, "") {
		t.Fatal("digest ignores the verbs")
	}
	stripped := l
	stripped.Details = l.Details[:1]
	if digestLines(m.ID, m.Version, []ConsentLine{l}) == digestLines(m.ID, m.Version, []ConsentLine{stripped}) {
		t.Fatal("the unused line is not in the digest")
	}
}
