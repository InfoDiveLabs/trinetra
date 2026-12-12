package protocol

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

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

// Ref is a parsed host reference: ID is the nav.page slot id or core page name, Param the query key of a page reference and Value its query value.
type Ref struct {
	Kind  RefKind
	ID    string
	Param string
	Value string
}

// MaxPageParamValue bounds the value of a page reference parameter, in bytes.
const MaxPageParamValue = 128

var pageParamKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// ValidPageParam reports whether key and val may travel as the one parameter of a page reference.
func ValidPageParam(key, val string) bool {
	return pageParamKey.MatchString(key) && len(val) >= 1 && len(val) <= MaxPageParamValue && utf8.ValidString(val) &&
		!HasBidiOrC1(val) && !strings.ContainsFunc(val, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// HasBidiOrC1 reports whether s holds a C1 control or a bidi control that can reorder displayed text.
func HasBidiOrC1(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r >= 0x80 && r <= 0x9f || r == 0x061c || r == 0x200e || r == 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	})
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
	if page, ok := strings.CutPrefix(rest, "page/"); ok {
		return parsePageRef(page)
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

func parsePageRef(page string) (Ref, error) {
	if strings.Contains(page, "#") {
		return Ref{}, errors.New("a page reference takes no fragment")
	}
	id, query, hasQuery := strings.Cut(page, "?")
	if !manifest.SlotIDPattern.MatchString(id) {
		return Ref{}, errors.New("a page reference must name a slot id")
	}
	if !hasQuery {
		return Ref{Kind: RefPage, ID: id}, nil
	}
	v, err := url.ParseQuery(query)
	if err != nil || len(v) != 1 || strings.Contains(query, "&") {
		return Ref{}, errors.New("a page reference takes exactly one parameter")
	}
	for k, vals := range v {
		if len(vals) != 1 || !ValidPageParam(k, vals[0]) {
			return Ref{}, errors.New("a page reference parameter needs a key of a-z, 0-9 and _ and a printable value of 1 to 128 bytes")
		}
		return Ref{Kind: RefPage, ID: id, Param: k, Value: vals[0]}, nil
	}
	return Ref{}, errors.New("a page reference takes exactly one parameter")
}

// CheckSlotParams is the rule for SlotContext.Params the host follows: a nav.page gets at most one valid page parameter, an alert.section gets exactly "alert" with a valid value, and every other slot gets none.
func CheckSlotParams(slot manifest.Slot, params map[string]string) error {
	switch slot {
	case manifest.SlotNavPage:
		for k, v := range params {
			if len(params) != 1 || !ValidPageParam(k, v) {
				return errors.New("the host sends a nav.page one param with a key of a-z, 0-9 and _ and a printable value of 1 to 128 bytes")
			}
		}
	case manifest.SlotAlertSection:
		v, ok := params["alert"]
		if len(params) != 1 || !ok || !ValidPageParam("alert", v) {
			return errors.New("the host sends an alert.section exactly one param, alert, with a printable value of 1 to 128 bytes")
		}
	default:
		if len(params) > 0 {
			return fmt.Errorf("the host sends slot %s no params", slot)
		}
	}
	return nil
}
