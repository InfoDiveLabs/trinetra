package protocol

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestParseHostAPI(t *testing.T) {
	ok := map[string][2]int{"^1.0": {1, 0}, "1.2": {1, 2}}
	for in, want := range ok {
		maj, min, err := manifest.ParseHostAPI(in)
		if err != nil || maj != want[0] || min != want[1] {
			t.Fatalf("%q -> %d %d %v", in, maj, min, err)
		}
	}
	for _, in := range []string{"", "1", "^x.1", ">=1.0"} {
		if _, _, err := manifest.ParseHostAPI(in); err == nil {
			t.Fatalf("%q should fail", in)
		}
	}
}

func TestHostAPICompatible(t *testing.T) {
	if err := HostAPICompatible("^1.1"); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"^1.6", "^2.0", "^0.9", "bogus"} {
		if err := HostAPICompatible(in); err == nil {
			t.Fatalf("%q should be incompatible", in)
		}
	}
	if HostAPIString() != "1.5" {
		t.Fatal(HostAPIString())
	}
}

func manifest15(t *testing.T, hostAPI, slots string) manifest.Manifest {
	t.Helper()
	m, err := manifest.DecodeLoose([]byte(fmt.Sprintf(`{"schema":1,"id":"demo","host_api":%q,"contributes":{"slots":[%s]}}`, hostAPI, slots)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func oneErrorContaining(t *testing.T, errs []error, want string) {
	t.Helper()
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), want) {
		t.Fatalf("errors = %v, want one containing %q", errs, want)
	}
}

func TestSlot15NeedsHostAPI15(t *testing.T) {
	oneErrorContaining(t, ManifestMinAPIErrors(manifest15(t, "^1.4", `{"slot":"dashboard.stat","id":"s","title":"S"}`)), `slot dashboard.stat/s needs host_api ^1.5; plugin declares ^1.4`)
	oneErrorContaining(t, ManifestMinAPIErrors(manifest15(t, "^1.4", `{"slot":"nav.page","id":"p","title":"P","order":10}`)), `order needs host_api ^1.5`)
	for _, f := range []string{`"section":"monitor"`, `"icon":"bell"`, `"action":"a"`, `"states":["x"]`, `"align":"end"`} {
		name := strings.SplitN(f, `"`, 3)[1]
		oneErrorContaining(t, ManifestMinAPIErrors(manifest15(t, "^1.4", `{"slot":"container.action","id":"p","title":"P",`+f+`}`)), name+` needs host_api ^1.5`)
	}
	for _, s := range []string{"node.action", "alert.action", "error.action", "container.column", "service.column", "process.column", "node.column", "alert.column", "error.column", "alert.section", "dashboard.stat"} {
		oneErrorContaining(t, ManifestMinAPIErrors(manifest15(t, "^1.4", `{"slot":"`+s+`","id":"x","title":"X"}`)), s+`/x needs host_api ^1.5`)
		if errs := ManifestMinAPIErrors(manifest15(t, "^1.5", `{"slot":"`+s+`","id":"x","title":"X","order":3}`)); len(errs) != 0 {
			t.Fatalf("%s at 1.5: %v", s, errs)
		}
	}
	if errs := ManifestMinAPIErrors(manifest15(t, "^1.4", `{"slot":"container.action","id":"x","title":"X"},{"slot":"nav.page","id":"p","title":"P"}`)); len(errs) != 0 {
		t.Fatalf("1.4 slots: %v", errs)
	}
	if errs := ManifestMinAPIErrors(manifest15(t, "^1.4", `{"slot":"node.column","id":"x","title":"X","align":"end"}`)); len(errs) != 2 {
		t.Fatalf("slot and field: %v", errs)
	}
}

func TestReadGatesNeedHostAPI15(t *testing.T) {
	for _, p := range []manifest.Permission{manifest.PermSystemdRead, manifest.PermProcRead} {
		m := manifest.Manifest{HostAPI: "^1.4", Permissions: []manifest.Permission{p}}
		oneErrorContaining(t, ManifestMinAPIErrors(m), string(p)+" needs host_api ^1.5")
		m.HostAPI = "^1.5"
		if errs := ManifestMinAPIErrors(m); len(errs) != 0 {
			t.Fatal(errs)
		}
	}
}

func TestReadGatesOpenNoHostMethod(t *testing.T) {
	gates := []manifest.Permission{manifest.PermSystemdRead, manifest.PermProcRead}
	for method, perms := range MethodPermissions {
		for _, p := range perms {
			for _, g := range gates {
				if p == g {
					t.Errorf("method %s is gated by %s", method, g)
				}
			}
		}
	}
	for probe, p := range ProbePerm {
		for _, g := range gates {
			if p == g {
				t.Errorf("probe %s is gated by %s", probe, g)
			}
		}
	}
}

func TestSlots15AreTheNewV1Slots(t *testing.T) {
	if !slices.Equal(slots15, manifest.V1Slots[7:]) {
		t.Fatalf("slots15 %v, V1Slots tail %v", slots15, manifest.V1Slots[7:])
	}
}
