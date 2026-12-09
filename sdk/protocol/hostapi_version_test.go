package protocol

import (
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
	for _, in := range []string{"^1.4", "^2.0", "^0.9", "bogus"} {
		if err := HostAPICompatible(in); err == nil {
			t.Fatalf("%q should be incompatible", in)
		}
	}
	if HostAPIString() != "1.3" {
		t.Fatal(HostAPIString())
	}
}
