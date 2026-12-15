package capability

import (
	"fmt"
	"strings"
	"testing"
)

func okEntry(key string) Entry {
	c, _ := ParseContract([]byte(treeMinor0))
	return Entry{Capability: key, DefaultProvider: "a", Providers: []string{"a"}, Minors: []Minor{{Minor: 0, SHA256: c.Hash(), Contract: c}}}
}

func TestCheckEntriesLimits(t *testing.T) {
	if err := CheckEntries([]Entry{okEntry("checks@1")}); err != nil {
		t.Fatal(err)
	}
	many := make([]Entry, MaxCapEntries+1)
	for i := range many {
		many[i] = okEntry(fmt.Sprintf("c%d@1", i))
	}
	provs := okEntry("checks@1")
	provs.Providers = nil
	for i := 0; i <= MaxCapProviders; i++ {
		provs.Providers = append(provs.Providers, fmt.Sprintf("p%d", i))
	}
	minors := okEntry("checks@1")
	for i := 1; i <= MaxCapMinors; i++ {
		minors.Minors = append(minors.Minors, minors.Minors[0])
	}
	badSum := okEntry("checks@1")
	badSum.Minors[0].SHA256 = strings.Repeat("0", 64)
	big := bigEntries(t)
	for name, tc := range map[string]struct {
		ents []Entry
		want string
	}{
		"entries":   {many, "more than 256 capabilities"},
		"providers": {[]Entry{provs}, "between 1 and 64 providers"},
		"minors":    {[]Entry{minors}, "between 1 and 64 contract minors"},
		"hash":      {[]Entry{badSum}, "does not match the contract's hash"},
		"bytes":     {big, "larger than"},
	} {
		if err := CheckEntries(tc.ents); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func bigEntries(t *testing.T) []Entry {
	t.Helper()
	var out []Entry
	for e := 0; e < 6; e++ {
		key := fmt.Sprintf("big%c@1", 'a'+e)
		ent := Entry{Capability: key, DefaultProvider: "a", Providers: []string{"a"}}
		for m := 0; m < MaxCapMinors; m++ {
			var ss []string
			for i := 0; i < 60; i++ {
				ss = append(ss, fmt.Sprintf(`{"pattern":"s%d.<name>.x","description":%q}`, i, strings.Repeat("d", 190)))
			}
			raw := fmt.Sprintf(`{"capability":%q,"minor":%d,"title":"Big","series":[%s]}`, key, m, strings.Join(ss, ","))
			c, err := ParseContract([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			ent.Minors = append(ent.Minors, Minor{Minor: m, SHA256: c.Hash(), Contract: c})
		}
		out = append(out, ent)
	}
	return out
}
