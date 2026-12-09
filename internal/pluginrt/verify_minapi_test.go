package pluginrt

import (
	"errors"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestVerifyChannelsNeedHostAPI11(t *testing.T) {
	for _, tc := range []struct {
		api string
		ok  bool
	}{{"^1.0", false}, {"^1.1", true}} {
		p := readPkg(t, testManifest("demo"), true)
		p.Manifest.HostAPI = tc.api
		p.Manifest.Contributes.Channels = []manifest.ChannelDecl{{Kind: "teams", Title: "Teams"}}
		_, err := Verify(p, &fakeRegistry{}, "linux", "amd64", "1.0.0")
		if tc.ok {
			if err != nil {
				t.Fatalf("%s: %v", tc.api, err)
			}
			continue
		}
		if !errors.Is(err, protocol.ErrIncompatible) || !strings.Contains(err.Error(), "contributes.channels needs host_api ^1.1") {
			t.Fatalf("%s: %v", tc.api, err)
		}
	}
}
