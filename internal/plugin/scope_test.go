package plugin

import (
	"reflect"
	"strings"
	"testing"
)

func scoped(perms []Permission, logs []string, res *Resources) Manifest {
	m := validManifest()
	m.HostAPI = "^1.2"
	m.Permissions = perms
	m.LogFiles = logs
	m.Resources = res
	return m
}

func TestManifestScopeFieldsMatchPermissions(t *testing.T) {
	rows := []struct {
		name string
		m    Manifest
		want string
	}{
		{"log_files alone", scoped([]Permission{PermMetricsRead}, []string{"/var/log/syslog"}, nil), "log_files needs the logs.files permission"},
		{"logs.files alone", scoped([]Permission{PermLogsFiles}, nil, nil), "logs.files needs at least one log_files pattern"},
		{"resources alone", scoped([]Permission{PermMetricsRead}, nil, &Resources{Memory: "512M"}), "resources needs the resources.raise permission"},
		{"resources.raise alone", scoped([]Permission{PermResourcesRaise}, nil, nil), "resources.raise needs a resources request"},
	}
	for _, r := range rows {
		err := r.m.Validate()
		if err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%s: err = %v, want %q", r.name, err, r.want)
		}
	}
	ok := scoped([]Permission{PermLogsFiles, PermNetICMP, PermResourcesRaise}, []string{"/var/log/syslog"}, &Resources{Memory: "512M"})
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidLogPattern(t *testing.T) {
	for _, p := range []string{"/var/log/nginx/*.log", "/var/log/nginx/access.log", "/var/log/syslog", "/srv/app/logs/app-*.json"} {
		if err := ValidLogPattern(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	rows := []struct{ p, want string }{
		{"var/log/x.log", "absolute"},
		{"/var/log/../etc/shadow", ".."},
		{"/var/log//x.log", "clean"},
		{"/var/log/*/x.log", "directory"},
		{"/var/log/ng?nx/a.log", "directory"},
		{"/var/log/nginx/[a-z].log", "[ ? or"},
		{"/var/log/nginx/a?.log", "[ ? or"},
		{"/var/log/*", "literal characters"},
		{"/var/log/nginx/*.*", "literal characters"},
		{"/var/log/" + strings.Repeat("a", 192), "at most 200"},
		{"/var/log/a\x00b.log", "NUL"},
		{"/", "file name"},
	}
	for _, r := range rows {
		err := ValidLogPattern(r.p)
		if err == nil || !strings.Contains(err.Error(), r.want) {
			t.Errorf("%q: err = %v, want %q", r.p, err, r.want)
		}
	}
	if err := ValidLogPattern("/var/log/" + strings.Repeat("a", 191)); err != nil {
		t.Errorf("200 bytes: %v", err)
	}
	var nine []string
	for i := 0; i < 9; i++ {
		nine = append(nine, "/var/log/app"+string(rune('a'+i))+".log")
	}
	m := scoped([]Permission{PermLogsFiles}, nine, nil)
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "at most 8") {
		t.Errorf("nine patterns: %v", err)
	}
	m = scoped([]Permission{PermLogsFiles}, []string{"/var/log/a.log", "/var/log/a.log"}, nil)
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("duplicate: %v", err)
	}
}

func TestResourcesValidate(t *testing.T) {
	rows := []struct {
		r    Resources
		want string
	}{
		{Resources{Memory: "512M"}, ""},
		{Resources{Memory: "1G", CPU: "200%", Tasks: 256}, ""},
		{Resources{Memory: "128M"}, "below the default 256M"},
		{Resources{Memory: "256M", CPU: "50%", Tasks: 64}, "must raise at least one limit"},
		{Resources{}, "must raise at least one limit"},
		{Resources{CPU: "1.5"}, "cpu"},
		{Resources{CPU: "25%"}, "below the default 50%"},
		{Resources{Memory: "1T"}, "memory"},
		{Resources{Tasks: -1}, "tasks"},
		{Resources{Tasks: 10}, "below the default 64"},
	}
	for _, r := range rows {
		err := r.r.Validate()
		if r.want == "" && err != nil || r.want != "" && (err == nil || !strings.Contains(err.Error(), r.want)) {
			t.Errorf("%+v: err = %v, want %q", r.r, err, r.want)
		}
	}
	if DefaultResources != (Resources{Memory: "256M", CPU: "50%", Tasks: 64}) {
		t.Fatalf("defaults = %+v", DefaultResources)
	}
}

func TestNewPermissionsNeedHostAPI12(t *testing.T) {
	m := scoped([]Permission{PermNetICMP}, nil, nil)
	m.HostAPI = "^1.1"
	var got []string
	for _, e := range ManifestMinAPIErrors(m) {
		got = append(got, e.Error())
	}
	want := []string{"net.icmp needs host_api ^1.2; plugin declares ^1.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("errors = %q", got)
	}
	m.HostAPI = "^1.2"
	if errs := ManifestMinAPIErrors(m); len(errs) != 0 {
		t.Fatalf("1.2: %v", errs)
	}
}

func TestScopeWidened(t *testing.T) {
	ng := Scope{LogFiles: []string{"/var/log/nginx/*.log"}}
	rows := []struct {
		name    string
		granted Scope
		next    Scope
		want    []Permission
	}{
		{"same", ng, ng, nil},
		{"removed", Scope{LogFiles: []string{"/var/log/nginx/*.log", "/var/log/syslog"}}, ng, nil},
		{"widened pattern", ng, Scope{LogFiles: []string{"/var/log/*.log"}}, []Permission{PermLogsFiles}},
		{"added pattern", ng, Scope{LogFiles: []string{"/var/log/nginx/*.log", "/var/log/mysql/*.log"}}, []Permission{PermLogsFiles}},
		{"memory up", Scope{Resources: &Resources{Memory: "512M"}}, Scope{Resources: &Resources{Memory: "1G"}}, []Permission{PermResourcesRaise}},
		{"memory down", Scope{Resources: &Resources{Memory: "1G"}}, Scope{Resources: &Resources{Memory: "512M"}}, nil},
		{"memory same unit", Scope{Resources: &Resources{Memory: "1G"}}, Scope{Resources: &Resources{Memory: "1024M"}}, nil},
		{"tasks newly stated", Scope{Resources: &Resources{Memory: "512M"}}, Scope{Resources: &Resources{Memory: "512M", Tasks: 128}}, []Permission{PermResourcesRaise}},
		{"first grant", Scope{}, Scope{Resources: &Resources{CPU: "100%"}}, []Permission{PermResourcesRaise}},
		{"cpu up", Scope{Resources: &Resources{CPU: "100%"}}, Scope{Resources: &Resources{CPU: "200%"}}, []Permission{PermResourcesRaise}},
		{"unparsable fails closed", Scope{Resources: &Resources{Memory: "512M"}}, Scope{Resources: &Resources{Memory: "lots"}}, []Permission{PermResourcesRaise}},
	}
	for _, r := range rows {
		if got := ScopeWidened(r.granted, r.next); !reflect.DeepEqual(got, r.want) {
			t.Errorf("%s: %v, want %v", r.name, got, r.want)
		}
	}
}

func TestConsentLinesDetails(t *testing.T) {
	m := scoped([]Permission{PermLogsFiles, PermNetICMP, PermResourcesRaise, PermMetricsRead},
		[]string{"/var/log/nginx/*.log", "/var/log/syslog"}, &Resources{Memory: "1G", CPU: "200%", Tasks: 256})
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
	m.Resources = &Resources{Tasks: 256}
	if d := ConsentLines(m, []Permission{PermResourcesRaise})[0].Details; !reflect.DeepEqual(d, []string{"tasks 256 (default 64)"}) {
		t.Fatalf("partial = %v", d)
	}
}

func TestParsersRefuseNonCanonicalNumbers(t *testing.T) {
	for _, s := range []string{"0999M", "0400M", "+5M", "-5M", " 5M", "5 M", "05G", "0M", "1.5G", "0x10M", "٣M", "5m", "5"} {
		if n, err := ParseMemoryMiB(s); err == nil {
			t.Errorf("memory %q accepted as %d", s, n)
		}
	}
	for _, s := range []string{"0400%", "+50%", " 50%", "50 %", "-50%", "0%", "5e1%", "50", "00%"} {
		if n, err := ParseCPUPercent(s); err == nil {
			t.Errorf("cpu %q accepted as %d", s, n)
		}
	}
	if n, err := ParseMemoryMiB("512M"); err != nil || n != 512 {
		t.Fatal(n, err)
	}
	if n, err := ParseCPUPercent("200%"); err != nil || n != 200 {
		t.Fatal(n, err)
	}
	if err := (Resources{Memory: "0400M"}).Validate(); err == nil {
		t.Fatal("0400M validated")
	}
}

func TestLogPatternPrintableASCIIOnly(t *testing.T) {
	for _, p := range []string{"/var/log/a\x1b[31mb.log", "/var/log/a\nb.log", "/var/log/a‮b.log", "/var/log/a b.log", "/var/log/a\tb.log", "/var/log/café.log", "/var/log/a\x7fb.log"} {
		if err := ValidLogPattern(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestConsentDigest(t *testing.T) {
	a := scoped([]Permission{PermLogsFiles, PermMetricsRead}, []string{"/var/log/nginx/*.log"}, nil)
	b := scoped([]Permission{PermMetricsRead, PermLogsFiles}, []string{"/var/log/nginx/*.log"}, nil)
	d := ConsentDigest(a, a.Permissions, "")
	if len(d) != 64 || d != ConsentDigest(b, b.Permissions, "") {
		t.Fatalf("digest %q not stable across permission order", d)
	}
	c := a
	c.LogFiles = []string{"/var/log/nginx/*.log", "/var/log/mysql/*.log"}
	r := scoped([]Permission{PermResourcesRaise}, nil, &Resources{Memory: "1G"})
	r2 := scoped([]Permission{PermResourcesRaise}, nil, &Resources{Memory: "1G", Tasks: 100})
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
	m := scoped([]Permission{PermNetICMP, PermLogsFiles}, []string{"/var/log/nginx/*.log"}, nil)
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
	r.Requires = []Requirement{{Capability: "checks@1"}}
	if ConsentDigest(r, r.Permissions, sha) == d {
		t.Fatal("digest ignores requires")
	}
	o := r
	o.Requires = []Requirement{{Capability: "checks@1", Optional: true}}
	if ConsentDigest(o, o.Permissions, sha) == ConsentDigest(r, r.Permissions, sha) {
		t.Fatal("digest ignores whether a requirement is optional")
	}
	p := m
	p.Provides = []string{"checks@1"}
	if ConsentDigest(p, p.Permissions, sha) == d {
		t.Fatal("digest ignores provides")
	}
}
