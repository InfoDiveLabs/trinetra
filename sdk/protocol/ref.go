package protocol

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// RefScheme starts a host reference in Link.URL, Cell.Href or StatWidget.Href.
const RefScheme = "trinetra:"

// RefKind names what a host reference points at.
type RefKind string

const (
	RefSettings RefKind = "settings"
	RefPage     RefKind = "page"
	RefCore     RefKind = "core"
)

var coreRefs = map[string]string{
	"monitoring": "", "container": "name", "alerts": "", "alert": "key", "errors": "", "error": "id",
	"host": "", "fleet": "", "history": "", "notifications": "",
}

// CoreRefKey reports whether a reference may name core page name, and the one query key it takes ("" for none).
func CoreRefKey(name string) (key string, ok bool) {
	key, ok = coreRefs[name]
	return key, ok
}

// CoreRefNames lists the core pages a reference may name, sorted.
func CoreRefNames() []string {
	names := make([]string, 0, len(coreRefs))
	for n := range coreRefs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Ref is a parsed host reference: ID is the nav.page slot id or core page name, Value its query value.
type Ref struct {
	Kind  RefKind
	ID    string
	Value string
}

// ParseRef parses a trinetra: reference against the allow-list; a query value may hold a raw space.
func ParseRef(s string) (Ref, error) {
	if len(s) > MaxLinkURL {
		return Ref{}, fmt.Errorf("reference exceeds %d bytes", MaxLinkURL)
	}
	rest, ok := strings.CutPrefix(s, RefScheme)
	if !ok {
		return Ref{}, errors.New("not a trinetra: reference")
	}
	for i := 0; i < len(rest); i++ {
		if c := rest[i]; c < 0x20 || c == 0x7f {
			return Ref{}, errors.New("reference has a control character")
		}
	}
	if rest == "settings" {
		return Ref{Kind: RefSettings}, nil
	}
	if id, ok := strings.CutPrefix(rest, "page/"); ok {
		if !manifest.SlotIDPattern.MatchString(id) {
			return Ref{}, errors.New("a page reference must name a slot id")
		}
		return Ref{Kind: RefPage, ID: id}, nil
	}
	core, ok := strings.CutPrefix(rest, "core/")
	if !ok {
		return Ref{}, errors.New("a trinetra: reference must be settings, page/<id> or core/<page>")
	}
	name, query, hasQuery := strings.Cut(core, "?")
	key, ok := coreRefs[name]
	if !ok {
		return Ref{}, fmt.Errorf("core page %.40q is not linkable", name)
	}
	if key == "" {
		if hasQuery {
			return Ref{}, fmt.Errorf("core page %s takes no parameter", name)
		}
		return Ref{Kind: RefCore, ID: name}, nil
	}
	v, err := url.ParseQuery(query)
	if err != nil || len(v) != 1 || len(v[key]) != 1 || v.Get(key) == "" {
		return Ref{}, fmt.Errorf("core page %s needs exactly one %s", name, key)
	}
	val := v.Get(key)
	if val == "." || val == ".." || name == "error" && strings.Contains(val, "/") {
		return Ref{}, fmt.Errorf("core page %s: bad %s", name, key)
	}
	return Ref{Kind: RefCore, ID: name, Value: val}, nil
}
