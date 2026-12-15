package plugincheck_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/internal/semver"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestSDKVersionTable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(sdkDir(t), "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	headings := regexp.MustCompile(`(?m)^## (v\d+\.\d+\.\d+)\s*$`).FindAllStringSubmatch(string(raw), -1)
	if len(headings) == 0 {
		t.Fatal("CHANGELOG.md has no version headings")
	}
	for _, h := range headings {
		if _, ok := plugincheck.SDKHostAPI[h[1]]; !ok {
			t.Errorf("%s has no SDKHostAPI row", h[1])
		}
	}
	if len(headings) != len(plugincheck.SDKHostAPI) {
		t.Errorf("%d headings, %d rows", len(headings), len(plugincheck.SDKHostAPI))
	}
	newest, newestAPI := "", ""
	for v, api := range plugincheck.SDKHostAPI {
		if newest == "" {
			newest, newestAPI = v, api
			continue
		}
		a, _ := semver.Parse(v)
		b, _ := semver.Parse(newest)
		if semver.Compare(a, b) > 0 {
			newest, newestAPI = v, api
		}
	}
	if newestAPI != protocol.HostAPIString() {
		t.Fatalf("newest row %s is host_api %s, protocol is %s", newest, newestAPI, protocol.HostAPIString())
	}
}
