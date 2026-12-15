package protocol

import (
	"reflect"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestCapsMinAPIError(t *testing.T) {
	m := capsManifest()
	m.HostAPI = "^1.1"
	if err := manifest.CapsMinAPIError(m); err == nil || !strings.Contains(err.Error(), "^1.2") {
		t.Fatalf("%v", err)
	}
	m.HostAPI = "^1.2"
	if err := manifest.CapsMinAPIError(m); err != nil {
		t.Fatal(err)
	}
	m = validManifest()
	m.HostAPI = "^1.0"
	if err := manifest.CapsMinAPIError(m); err != nil {
		t.Fatal(err)
	}
	m.Requires = []manifest.Requirement{{Capability: "x1@1"}}
	if err := manifest.CapsMinAPIError(m); err == nil {
		t.Fatal("requires below 1.2 accepted")
	}
	m.HostAPI = "garbage"
	if err := manifest.CapsMinAPIError(m); err == nil {
		t.Fatal("bad host_api accepted")
	}
	if len(ManifestMinAPIErrors(m)) == 0 {
		t.Fatal("ManifestMinAPIErrors misses it")
	}
}

func TestMethodMinHostAPIForCaps(t *testing.T) {
	if MethodMinHostAPI[MethodCapSeries] != "1.2" || MethodMinHostAPI[MethodCallCapability] != "1.2" {
		t.Fatal(MethodMinHostAPI)
	}
}

func TestHostAPIIs15(t *testing.T) {
	if HostAPIString() != "1.5" {
		t.Fatal(HostAPIString())
	}
	if err := HostAPICompatible("^1.4"); err != nil {
		t.Fatal(err)
	}
	if err := HostAPICompatible("^1.3"); err != nil {
		t.Fatal(err)
	}
	if err := HostAPICompatible("^1.5"); err != nil {
		t.Fatal(err)
	}
	if err := HostAPICompatible("^1.6"); err == nil {
		t.Fatal("1.6 accepted")
	}
}

func TestManifestScopeNeedsHostAPI13(t *testing.T) {
	m := ticketed(t, manifest.PermScope{Verbs: []string{"restart"}})
	m.HostAPI = "^1.2"
	if errs := ManifestMinAPIErrors(m); len(errs) == 0 || !strings.Contains(errs[0].Error(), "scope needs host_api ^1.3") {
		t.Fatalf("%v", errs)
	}
	m.PermScopes = nil
	m.Contributes.Actions = []manifest.ActionDecl{{ID: "a", Label: "A", MinRole: manifest.RoleAdmin, Verb: "restart"}}
	if errs := ManifestMinAPIErrors(m); len(errs) == 0 || !strings.Contains(errs[0].Error(), "verb needs host_api ^1.3") {
		t.Fatalf("%v", errs)
	}
}

func TestNewPermissionsNeedHostAPI12(t *testing.T) {
	m := scoped([]manifest.Permission{manifest.PermNetICMP}, nil, nil)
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
