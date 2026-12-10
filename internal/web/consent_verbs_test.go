package web

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestPlanCardNamesGrantedVerbs(t *testing.T) {
	cards := buildPlanCards(plugin.InstallPlan{Steps: []plugin.PlanStep{{ID: "c", Permissions: []manifest.Permission{manifest.PermDockerControl, manifest.PermDockerRead},
		Details: []string{"docker.control: verbs: start, restart"}}}})
	if got := cards[0].Perms[0].Desc; got != "can start and restart these Docker containers when an admin asks" {
		t.Fatalf("%q", got)
	}
	if got := cards[0].Perms[1].Desc; got != manifest.Describe(manifest.PermDockerRead) {
		t.Fatalf("%q", got)
	}
}

func TestPlanCardDropsVerbsOutsideTheVocabulary(t *testing.T) {
	cards := buildPlanCards(plugin.InstallPlan{Steps: []plugin.PlanStep{{ID: "c", Permissions: []manifest.Permission{manifest.PermDockerControl},
		Details: []string{"docker.control: verbs: start, wipe the disk", "docker.control: flags: kernel", "docker.control: flags: "}}}})
	p := cards[0].Perms[0]
	if p.Desc != "can start these Docker containers when an admin asks" {
		t.Errorf("desc %q", p.Desc)
	}
	if len(p.Details) != 1 || p.Details[0] != "verbs: start" {
		t.Errorf("details %q", p.Details)
	}
}
