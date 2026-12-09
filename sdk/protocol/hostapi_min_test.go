package protocol

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestMethodAllowedFor(t *testing.T) {
	err := MethodAllowedFor(MethodNotify, "^1.0")
	if !errors.Is(err, ErrPermissionDenied) || !strings.Contains(err.Error(), "^1.1") {
		t.Fatalf("notify ^1.0: %v", err)
	}
	if err := MethodAllowedFor(MethodNotify, "^1.1"); err != nil {
		t.Fatal(err)
	}
	if err := MethodAllowedFor(MethodAlertHistory, "^1.0"); err == nil {
		t.Fatal("alert history ^1.0 allowed")
	}
	if err := MethodAllowedFor(MethodPublishSeries, "^1.0"); err != nil {
		t.Fatal(err)
	}
}

func TestHostAPIFloor(t *testing.T) {
	if maj, min, err := manifest.HostAPIFloor("^1.1"); err != nil || maj != 1 || min != 1 {
		t.Fatal(maj, min, err)
	}
}

func TestManifestMinAPIErrors(t *testing.T) {
	m := manifest.Manifest{HostAPI: "^1.0", Contributes: manifest.Contributes{Channels: []manifest.ChannelDecl{{Kind: "teams", Title: "T"}}}}
	if len(ManifestMinAPIErrors(m)) != 1 {
		t.Fatal("want one error")
	}
	m.HostAPI = "^1.1"
	if errs := ManifestMinAPIErrors(m); len(errs) != 0 {
		t.Fatal(errs)
	}
	if errs := ManifestMinAPIErrors(manifest.Manifest{HostAPI: "^1.0"}); len(errs) != 0 {
		t.Fatal(errs)
	}
}
