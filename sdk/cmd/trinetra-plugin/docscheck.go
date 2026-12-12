package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

var docFields = []string{"schema", "id", "name", "version", "publisher", "description", "homepage", "host_api", "min_trinetra",
	"permissions", "binaries", "config_schema", "contributes", "activation", "slots", "actions", "files",
	"min_role", "confirm", "mutating", "scope", "verb", "content_type", "x-order", "x-section", "format", "pattern", "default", "maxItems",
	"order", "section", "icon", "action", "states", "align"}

var widgetKinds = []protocol.WidgetKind{protocol.WidgetTimeseries, protocol.WidgetStat, protocol.WidgetTable, protocol.WidgetKV,
	protocol.WidgetLog, protocol.WidgetForm, protocol.WidgetAction, protocol.WidgetText, protocol.WidgetStatus, protocol.WidgetLink}

func docTerms() []string {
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
	for _, k := range widgetKinds {
		terms = append(terms, string(k))
	}
	for name := range protocol.ProbePerm {
		terms = append(terms, name)
	}
	sort.Strings(terms)
	return terms
}

func cmdDocsCheck(args []string, stdout, stderr io.Writer) int {
	pos, perr := parseFlags(newFlags("docs-check"), args)
	if perr != nil {
		return usageErr(stderr, "docs-check", perr)
	}
	if len(pos) != 1 {
		return usageErr(stderr, "docs-check", errors.New("takes one directory"))
	}
	var docs strings.Builder
	var perms []string
	permFiles := 0
	err := filepath.WalkDir(pos[0], func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		docs.Write(b)
		if d.Name() == "permissions.md" {
			permFiles++
			perms = append(perms, strings.Split(string(b), "\n")...)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintf(stderr, "trinetra-plugin docs-check: %v\n", err)
		return 1
	}
	if docs.Len() == 0 {
		fmt.Fprintf(stderr, "trinetra-plugin docs-check: no *.md files under %s\n", pos[0])
		return 1
	}
	if permFiles != 1 {
		fmt.Fprintf(stderr, "trinetra-plugin docs-check: %s needs exactly one permissions.md, found %d\n", pos[0], permFiles)
		return 1
	}
	text := docs.String()
	bad := false
	miss := func(format string, a ...any) {
		fmt.Fprintf(stderr, "docs-check: "+format+"\n", a...)
		bad = true
	}
	for _, term := range docTerms() {
		if !strings.Contains(text, term) {
			miss("the docs do not mention %q", term)
		}
	}
	for _, f := range docFields {
		if !strings.Contains(text, "`"+f+"`") {
			miss("the docs do not document manifest field `%s`", f)
		}
	}
	for _, p := range manifest.Permissions {
		row := "| `" + string(p) + "` | " + manifest.InfoOf(p).Tier.String() + " |"
		found := false
		for _, l := range perms {
			if strings.HasPrefix(l, row) {
				found = true
				break
			}
		}
		if !found {
			miss("permissions.md has no row for %s with tier %s", p, manifest.InfoOf(p).Tier)
		}
	}
	if bad {
		return 1
	}
	return 0
}
