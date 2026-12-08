package plugin

import (
	"bytes"
	"testing"
)

func TestIdentityJSONIgnoresBinaries(t *testing.T) {
	a := validManifest()
	b := validManifest()
	b.Binaries = []Binary{{OS: "linux", Arch: "arm64", SHA256: hex64, Size: 99}}
	ja, err := a.IdentityJSON()
	if err != nil {
		t.Fatal(err)
	}
	jb, _ := b.IdentityJSON()
	if !bytes.Equal(ja, jb) {
		t.Fatalf("binaries changed the identity form:\n%s\n%s", ja, jb)
	}
	b.Version = "1.0.1"
	if jc, _ := b.IdentityJSON(); bytes.Equal(ja, jc) {
		t.Fatal("version change kept the identity form")
	}
	if a.Binaries == nil {
		t.Fatal("IdentityJSON mutated the receiver")
	}
}
