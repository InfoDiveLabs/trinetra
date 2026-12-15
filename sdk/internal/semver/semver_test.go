package semver

import (
	"encoding/json"
	"os"
	"testing"
)

func TestTable(t *testing.T) {
	raw, err := os.ReadFile("testdata/versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var tab struct{ Valid, Invalid, Ascending []string }
	if err := json.Unmarshal(raw, &tab); err != nil {
		t.Fatal(err)
	}
	for _, s := range tab.Valid {
		if _, err := Parse(s); err != nil {
			t.Errorf("Parse(%q): %v", s, err)
		}
	}
	for _, s := range tab.Invalid {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) succeeded, want error", s)
		}
	}
	for i := 1; i < len(tab.Ascending); i++ {
		a, err := Parse(tab.Ascending[i-1])
		if err != nil {
			t.Fatal(err)
		}
		b, err := Parse(tab.Ascending[i])
		if err != nil {
			t.Fatal(err)
		}
		if got := Compare(a, b); got != -1 {
			t.Errorf("Compare(%s, %s) = %d, want -1", a, b, got)
		}
		if got := Compare(b, a); got != 1 {
			t.Errorf("Compare(%s, %s) = %d, want 1", b, a, got)
		}
	}
}
