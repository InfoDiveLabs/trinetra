package pluginsdktest

import (
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func TestFakeBrokerTableCoversEveryTicketedMethod(t *testing.T) {
	n := 0
	for method, perms := range protocol.MethodPermissions {
		for _, p := range perms {
			if !manifest.InfoOf(p).Ticketed() {
				continue
			}
			n++
			row, ok := brokerCalls[method]
			if !ok {
				t.Errorf("%s needs %s, which is ticketed, and has no brokerCalls row", method, p)
				continue
			}
			if got, _, _, err := row([]byte(`{}`)); err != nil || got != p {
				t.Errorf("%s: row reports %s %v, want %s", method, got, err, p)
			}
		}
	}
	if n == 0 {
		t.Fatal("no ticketed method found")
	}
	for method := range brokerCalls {
		if _, ok := protocol.MethodPermissions[method]; !ok {
			t.Errorf("brokerCalls row %s is not a host method", method)
		}
	}
}
