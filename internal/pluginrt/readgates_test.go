package pluginrt

import (
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func TestReadGatesGrantable(t *testing.T) {
	rec := recWith(plugin.TrustVerified, manifest.PermSystemdRead, manifest.PermProcRead)
	if err := rec.Manifest.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckEnable(rec, plugin.EnableRequest{Accepted: rec.Manifest.Permissions}, testPolicy, 1); err != nil {
		t.Fatal(err)
	}
	for _, p := range []manifest.Permission{"systemd.control", "proc.signal"} {
		rec := recWith(plugin.TrustVerified, p)
		err := rec.Manifest.Validate()
		if err == nil || !strings.Contains(err.Error(), string(p)) {
			t.Errorf("%s: enable not refused: %v", p, err)
		}
	}
}
