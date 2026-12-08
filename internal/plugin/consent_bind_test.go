package plugin

import (
	"strings"
	"testing"
)

func TestNetOutboundConsentNamesUnrestrictedListening(t *testing.T) {
	m := Manifest{ID: "x", Version: "1.0.0", Permissions: []Permission{PermNetOutbound}}
	perms := []Permission{PermNetOutbound}
	t.Cleanup(func() { HostBindUnrestricted = nil })
	HostBindUnrestricted = func() bool { return false }
	plain := ConsentLines(m, perms)[0].Desc
	digest := ConsentDigest(m, perms)
	HostBindUnrestricted = func() bool { return true }
	noted := ConsentLines(m, perms)[0].Desc
	if !strings.Contains(noted, "may also receive connections on network ports") || strings.Contains(plain, "receive") {
		t.Fatalf("plain %q noted %q", plain, noted)
	}
	if got := ConsentDigest(m, perms); got != digest {
		t.Fatalf("the note changed the consent digest")
	}
	if l := ConsentLines(m, []Permission{PermNetListen})[0]; strings.Contains(l.Desc, "may also receive") {
		t.Fatalf("net.listen already says it: %q", l.Desc)
	}
}
