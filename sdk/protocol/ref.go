package protocol

import (
	"errors"
	"fmt"
	"net/url"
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

// CoreRefs maps each core page a reference may name to the one query key it takes, or "" for none.
var CoreRefs = map[string]string{
	"monitoring": "", "container": "name", "alerts": "", "alert": "key", "errors": "", "error": "id",
	"host": "", "fleet": "", "history": "", "notifications": "",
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
	key, ok := CoreRefs[name]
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
	if val == "." || val == ".." {
		return Ref{}, fmt.Errorf("core page %s: bad %s", name, key)
	}
	return Ref{Kind: RefCore, ID: name, Value: val}, nil
}
