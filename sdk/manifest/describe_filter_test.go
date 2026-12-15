package manifest

import (
	"slices"
	"testing"
)

func TestDescribeVerbsDropsUnknownVerbs(t *testing.T) {
	want := DescribeVerbs(PermDockerControl, []string{"restart"})
	if got := DescribeVerbs(PermDockerControl, []string{"restart", "rm -rf /", "restart", "everything"}); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := DescribeVerbs(PermDockerControl, []string{"everything"}); got != Describe(PermDockerControl) {
		t.Errorf("only unknown verbs must name every verb: %q", got)
	}
}

func TestScopeDetailsDropUnknownEntries(t *testing.T) {
	sc := Scope{Perms: map[Permission]PermScope{
		PermDockerControl: {Verbs: []string{"restart", "and delete every volume"}, Flags: []string{"kernel"}, Names: []string{"pretend: harmless"}, Unattended: true},
		PermLogsJournal:   {Verbs: []string{"run"}, Flags: []string{"kernel", "root"}, Names: []string{"ssh.service", "not a unit"}},
	}}
	for p, want := range map[Permission][]string{
		PermDockerControl: {"verbs: restart", "unattended: can act on its own, without anyone asking"},
		PermLogsJournal:   {"flags: kernel", "ssh.service"},
	} {
		if got := ScopeDetails(sc, p); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", p, got, want)
		}
	}
}
