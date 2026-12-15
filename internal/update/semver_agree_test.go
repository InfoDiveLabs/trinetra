package update

import (
	"encoding/json"
	"os"
	"testing"
)

func TestSemverAgreesWithSDKTable(t *testing.T) {
	raw, err := os.ReadFile("../../sdk/internal/semver/testdata/versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var tab struct{ Valid, Invalid, Ascending []string }
	if err := json.Unmarshal(raw, &tab); err != nil {
		t.Fatal(err)
	}
	for _, s := range tab.Valid {
		if _, err := ParseVersion(s); err != nil {
			t.Errorf("ParseVersion(%q): %v", s, err)
		}
	}
	for _, s := range tab.Invalid {
		if _, err := ParseVersion(s); err == nil {
			t.Errorf("ParseVersion(%q) succeeded, want error", s)
		}
	}
	for i := 1; i < len(tab.Ascending); i++ {
		a, err := ParseVersion(tab.Ascending[i-1])
		if err != nil {
			t.Fatal(err)
		}
		b, err := ParseVersion(tab.Ascending[i])
		if err != nil {
			t.Fatal(err)
		}
		if got := CompareVersions(a, b); got != -1 {
			t.Errorf("CompareVersions(%s, %s) = %d, want -1", a, b, got)
		}
		if got := CompareVersions(b, a); got != 1 {
			t.Errorf("CompareVersions(%s, %s) = %d, want 1", b, a, got)
		}
	}
}
