package web

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type resolvedRef struct {
	Href     string
	External bool
	Host     string
}

type coreRefPath struct {
	path      func(v string) string
	nodeScope bool
}

func fixedPath(p string) func(string) string { return func(string) string { return p } }

// coreRefPaths builds each page protocol.CoreRefKey accepts; the query key comes from protocol.CoreRefKey.
var coreRefPaths = map[string]coreRefPath{
	"monitoring":    {fixedPath("/monitoring"), true},
	"container":     {func(v string) string { return "/monitoring?" + url.Values{"container": {v}}.Encode() }, true},
	"alerts":        {fixedPath("/alerts"), true},
	"alert":         {func(v string) string { return "/alerts?" + url.Values{"alert": {v}}.Encode() }, true},
	"errors":        {fixedPath("/errors"), true},
	"error":         {func(v string) string { return "/errors/" + url.PathEscape(v) }, true},
	"host":          {fixedPath("/host"), true},
	"history":       {fixedPath("/history"), true},
	"fleet":         {fixedPath("/fleet"), false},
	"notifications": {fixedPath("/channels"), false},
}

// resolveRef checks a link target and returns the href to render: an https URL as is, or a trinetra: reference built into a same-origin path.
func resolveRef(ref string, st plugin.Status, nodePrefix string) (resolvedRef, error) {
	if !strings.HasPrefix(ref, protocol.RefScheme) {
		host, err := linkURLHost(ref)
		if err != nil {
			return resolvedRef{}, linkRefusal{err}
		}
		return resolvedRef{Href: ref, External: true, Host: host}, nil
	}
	r, err := protocol.ParseRef(ref)
	if err != nil {
		return resolvedRef{}, linkRefusal{err}
	}
	switch r.Kind {
	case protocol.RefSettings:
		return resolvedRef{Href: "/integrations/" + url.PathEscape(st.ID)}, nil
	case protocol.RefPage:
		if _, ok := st.Manifest.SlotDecl(manifest.SlotNavPage, r.ID); !ok {
			return resolvedRef{}, linkRefusal{fmt.Errorf("page %s is not a declared nav.page", r.ID)}
		}
		return resolvedRef{Href: nodePrefix + "/p/" + url.PathEscape(st.ID) + "/" + r.ID}, nil
	}
	c, ok := coreRefPaths[r.ID]
	if !ok {
		return resolvedRef{}, linkRefusal{fmt.Errorf("core page %s is not linkable", r.ID)}
	}
	href := c.path(r.Value)
	if c.nodeScope {
		href = nodePrefix + href
	}
	return resolvedRef{Href: href}, nil
}
