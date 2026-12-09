package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

func readDocs(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "docs", "plugins", "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no plugin docs found: %v", err)
	}
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(data)
	}
	return b.String()
}

func TestDocsCoverEveryPermissionSlotAndWidget(t *testing.T) {
	docs := readDocs(t)
	var terms []string
	for _, p := range manifest.Permissions {
		terms = append(terms, string(p), manifest.Describe(p))
	}
	for p := range manifest.RefusedPermissions {
		terms = append(terms, string(p))
	}
	for _, s := range manifest.V1Slots {
		terms = append(terms, string(s))
	}
	for _, k := range []protocol.WidgetKind{protocol.WidgetTimeseries, protocol.WidgetStat, protocol.WidgetTable, protocol.WidgetKV, protocol.WidgetLog, protocol.WidgetForm, protocol.WidgetAction, protocol.WidgetText, protocol.WidgetStatus} {
		terms = append(terms, string(k))
	}
	for _, term := range terms {
		if !strings.Contains(docs, term) {
			t.Errorf("docs/plugins does not mention %q", term)
		}
	}
}

func TestDocsCoverEveryManifestField(t *testing.T) {
	docs := readDocs(t)
	fields := []string{"schema", "id", "name", "version", "publisher", "description", "homepage", "host_api", "min_trinetra",
		"permissions", "binaries", "config_schema", "contributes", "activation", "slots", "actions", "files",
		"min_role", "confirm", "mutating", "scope", "verb", "content_type", "x-order", "x-section", "format", "pattern", "default", "maxItems"}
	for _, f := range fields {
		if !strings.Contains(docs, "`"+f+"`") {
			t.Errorf("docs/plugins does not document manifest field `%s`", f)
		}
	}
}

func TestPermissionsDocListsEveryGrantable(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "plugins", "permissions.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	for _, p := range manifest.Permissions {
		tier := manifest.InfoOf(p).Tier.String()
		found := false
		for _, l := range lines {
			if strings.HasPrefix(l, "| `"+string(p)+"` | "+tier+" |") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("permissions.md has no row for %s with tier %s", p, tier)
		}
	}
}
