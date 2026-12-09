package lint

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const (
	permsOpen  = "<!-- trinetra:permissions -->"
	permsClose = "<!-- /trinetra:permissions -->"
)

// PermissionsBlock renders the generated README block for m's declared permissions.
func PermissionsBlock(m manifest.Manifest) string {
	var b strings.Builder
	b.WriteString(permsOpen + "\n")
	lines := map[string]plugin.ConsentLine{}
	for _, l := range plugin.ConsentLines(m, m.Permissions) {
		lines[l.Name] = l
	}
	for _, p := range m.Permissions {
		l := lines[string(p)]
		reason := strings.Join(strings.Fields(m.PermissionReasons[manifest.Permission(l.Name)]), " ")
		fmt.Fprintf(&b, "- `%s` (%s): %s\n", l.Name, l.Tier, reason)
		for _, d := range l.Details {
			fmt.Fprintf(&b, "  - `%s`\n", d)
		}
	}
	b.WriteString(permsClose)
	return b.String()
}

func blockSpan(readme string) (start, end int, ok bool) {
	start = strings.Index(readme, permsOpen)
	if start < 0 {
		return 0, 0, false
	}
	e := strings.Index(readme[start:], permsClose)
	if e < 0 {
		return 0, 0, false
	}
	return start, start + e + len(permsClose), true
}

func readmeFindings(dir string, m manifest.Manifest) ([]Finding, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if errors.Is(err, os.ErrNotExist) {
		return []Finding{{Rule: "readme-perms", Msg: "README.md is missing"}}, nil
	}
	if err != nil {
		return nil, err
	}
	s, e, ok := blockSpan(string(raw))
	if !ok {
		return []Finding{{Rule: "readme-perms", Msg: "README.md has no generated permissions block; run `trinetra plugin lint --fix`"}}, nil
	}
	if string(raw)[s:e] != PermissionsBlock(m) {
		return []Finding{{Rule: "readme-perms", Msg: "README.md permissions block does not match plugin.json; run `trinetra plugin lint --fix`"}}, nil
	}
	return nil, nil
}

// Fix writes the generated permissions block into dir/README.md, replacing an existing one or appending a Permissions section.
func Fix(dir string) error {
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return err
	}
	m, err := manifest.DecodeSource(raw)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "README.md")
	cur, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text, block := string(cur), PermissionsBlock(m)
	if s, e, ok := blockSpan(text); ok {
		text = text[:s] + block + text[e:]
	} else {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if text != "" {
			text += "\n"
		}
		text += "## Permissions\n\n" + block + "\n"
	}
	return os.WriteFile(path, []byte(text), 0o644)
}
