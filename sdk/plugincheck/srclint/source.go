// Package srclint scans plugin Go source for the permissions and capabilities it uses.
package srclint

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/plugincheck"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// sdkMethods maps pluginsdk.Plugin method names to the host method they call.
var sdkMethods = map[string]string{
	"Publish":       protocol.MethodPublishSeries,
	"Snapshot":      protocol.MethodSnapshot,
	"FleetNodes":    protocol.MethodFleetNodes,
	"AlertHistory":  protocol.MethodAlertHistory,
	"Series":        protocol.MethodSeries,
	"NodeSeries":    protocol.MethodSeries,
	"ActiveAlerts":  protocol.MethodActiveAlerts,
	"Containers":    protocol.MethodContainers,
	"ContainerLogs": protocol.MethodContainerLogs,
	"RaiseAlert":    protocol.MethodRaiseAlert,
	"ResolveAlert":  protocol.MethodResolveAlert,
	"Notify":        protocol.MethodNotify,
	"ReportStatus":  protocol.MethodReportStatus,
	"Logf":          protocol.MethodLog,
	"CapSeries":     protocol.MethodCapSeries,
	"Call":          protocol.MethodCallCapability,
	"Ping":          protocol.MethodPing,
	"JobStatus":     protocol.MethodJobStatus,
	"Probe":         protocol.MethodProbe,

	"ContainerAction": protocol.MethodContainerAction,
	"DockerPrune":     protocol.MethodDockerPrune,
	"ComposeUpdate":   protocol.MethodComposeUpdate,

	"ReportError":   protocol.MethodReportError,
	"JournalErrors": protocol.MethodErrors,
	"JournalError":  protocol.MethodError,

	"LogFiles":          protocol.MethodLogFiles,
	"ReadLogFile":       protocol.MethodReadLogFile,
	"FollowLogFile":     protocol.MethodReadLogFile,
	"FollowLogFileWith": protocol.MethodReadLogFile,
}

// sdkAPI maps pluginsdk identifiers added after host_api 1.0 to the host_api they need.
var sdkAPI = map[string]string{
	"HandleRows": "1.5", "HandleSlotState": "1.5",
	"TypedTable": "1.5", "Col": "1.5", "TextCell": "1.5", "BadgeCell": "1.5", "MeterCell": "1.5", "EmptyCell": "1.5", "LinkCell": "1.5",
	"Code": "1.5", "Compact": "1.5", "Bare": "1.5", "Grouped": "1.5", "RefSettings": "1.5", "RefPage": "1.5", "RefCore": "1.5",
}

var sdkMethodAPI = map[string]bool{"HandleRows": true, "HandleSlotState": true}

var gpuMarkers = []string{"/dev/nvidia", "/dev/dri", "nvidia-smi", "rocm-smi"}

type scan struct {
	fset    *token.FileSet
	id      string
	methods map[string]string
	used    map[manifest.Permission]string
	calls   map[string]string
	sdkUses map[string]string
	local   map[string]bool
	uses    []capUse
	logArgs map[string]bool
	hostLog map[ast.Node]bool
	out     []plugincheck.Finding
}

func (s *scan) use(p manifest.Permission, why string) {
	if _, ok := s.used[p]; !ok {
		s.used[p] = why
	}
}

func isICMPNetwork(v string) bool {
	return strings.HasPrefix(v, "ip4:icmp") || strings.HasPrefix(v, "ip6:icmp") || strings.HasPrefix(v, "ip6:ipv6-icmp") || v == "ip4:1" || v == "ip6:58"
}

func isHostLogCall(name string) bool {
	return name == "LogFiles" || name == "ReadLogFile" || name == "FollowLogFile" || name == "FollowLogFileWith"
}

func logPathExprs(n ast.Node) []ast.Expr {
	switch x := n.(type) {
	case *ast.CallExpr:
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && isHostLogCall(sel.Sel.Name) && len(x.Args) > 0 {
			if sel.Sel.Name == "FollowLogFile" || sel.Sel.Name == "FollowLogFileWith" {
				return x.Args[1:min(2, len(x.Args))]
			}
			return x.Args[:1]
		}
	case *ast.CompositeLit:
		if sel, ok := x.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "ReadLogFileRequest" {
			var out []ast.Expr
			for _, e := range x.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Path" {
						out = append(out, kv.Value)
					}
				}
			}
			return out
		}
	}
	return nil
}

// logArgNames records the identifiers handed to the host log methods, so a constant naming a log path is not reported as a direct open.
func (s *scan) logArgNames(f *ast.File) {
	ast.Inspect(f, func(n ast.Node) bool {
		for _, e := range logPathExprs(n) {
			if id, ok := e.(*ast.Ident); ok {
				s.logArgs[id.Name] = true
			}
		}
		return true
	})
}

func isLogPath(v string) bool { return v == "/var/log" || strings.HasPrefix(v, "/var/log/") }

func (s *scan) direct(pos token.Pos, why string) {
	p := s.fset.Position(pos)
	s.out = append(s.out, plugincheck.Finding{Rule: "icmp-direct", Warn: true,
		Msg: fmt.Sprintf("%s:%d %s; open no ICMP or raw sockets, call Plugin.Ping with net.icmp instead", filepath.Base(p.Filename), p.Line, why)})
}

func (s *scan) at(n ast.Node) string {
	pos := s.fset.Position(n.Pos())
	return fmt.Sprintf("%s:%d", filepath.Base(pos.Filename), pos.Line)
}

// Source scans the non-test Go files of dir for the permissions and capability calls they exercise and compares them with m.
func Source(dir string, m manifest.Manifest, contracts map[string]capability.Contract, cat capability.Catalog) ([]plugincheck.Finding, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	s := &scan{fset: token.NewFileSet(), id: m.ID, used: map[manifest.Permission]string{}, calls: map[string]string{}, sdkUses: map[string]string{}, local: map[string]bool{}, logArgs: map[string]bool{}, hostLog: map[ast.Node]bool{}}
	var files []*ast.File
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(s.fset, p, nil, 0)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil {
				s.local[fd.Name.Name] = true
			}
		}
	}
	for _, f := range files {
		s.logArgNames(f)
	}
	for _, f := range files {
		s.file(f)
	}
	if len(m.Contributes.Channels) > 0 {
		s.use(manifest.PermAlertsDeliver, "contributes.channels")
	}
	if m.Resources != nil {
		s.use(manifest.PermResourcesRaise, "resources")
	}
	for _, d := range m.Contributes.Slots {
		if p := manifest.ColumnReadPerm(d.Slot); p != "" {
			s.use(p, "slot "+string(d.Slot)+"/"+d.ID)
		} else if d.Slot == manifest.SlotAlertSection {
			s.use(manifest.PermAlertsRead, "slot "+string(d.Slot)+"/"+d.ID)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.sdkUses)) {
		if min := sdkAPI[name]; !floorAtLeast(m.HostAPI, min) {
			s.out = append(s.out, plugincheck.Finding{Rule: "sdk-api", Msg: fmt.Sprintf("%s: pluginsdk %s needs host_api ^%s; plugin declares %s", s.sdkUses[name], name, min, m.HostAPI)})
		}
	}
	for method, why := range s.calls {
		for _, p := range protocol.MethodPermissions[method] {
			s.use(p, why)
		}
		if err := protocol.MethodAllowedFor(method, m.HostAPI); err != nil {
			s.out = append(s.out, plugincheck.Finding{Rule: "method-api", Msg: fmt.Sprintf("%s: %v", why, err)})
		}
	}
	s.capSource(m, contracts, cat)
	implied := map[manifest.Permission]bool{}
	for _, c := range plugincheck.ResolveRequired(m, contracts, cat) {
		for _, p := range c.RequiresPermissions {
			implied[p] = true
		}
	}
	declared := map[manifest.Permission]bool{}
	for _, p := range m.Permissions {
		declared[p] = true
	}
	for _, p := range slices.Sorted(maps.Keys(s.used)) {
		if !declared[p] {
			s.out = append(s.out, plugincheck.Finding{Rule: "perm-undeclared", Msg: fmt.Sprintf("%s is used (%s) but not declared in permissions", p, s.used[p])})
		}
	}
	for _, p := range m.Permissions {
		if _, ok := s.used[p]; !ok && !implied[p] {
			s.out = append(s.out, plugincheck.Finding{Rule: "perm-unused", Msg: fmt.Sprintf("%s is declared but no code uses it", p), Warn: true})
		}
	}
	sort.SliceStable(s.out, func(i, j int) bool { return s.out[i].Rule < s.out[j].Rule })
	return s.out, nil
}

func (s *scan) file(f *ast.File) {
	imports := map[string]string{}
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if im.Name != nil {
			name = im.Name.Name
		}
		imports[name] = p
		switch p {
		case "net/smtp":
			s.use(manifest.PermNetOutbound, "imports "+p)
		case "golang.org/x/net/icmp":
			s.direct(im.Pos(), "imports "+p)
		}
	}
	pkgOf := func(e ast.Expr) string {
		if id, ok := e.(*ast.Ident); ok {
			return imports[id.Name]
		}
		return ""
	}
	ast.Inspect(f, func(n ast.Node) bool {
		for _, e := range logPathExprs(n) {
			s.hostLog[e] = true
		}
		switch x := n.(type) {
		case *ast.ValueSpec:
			for i, nm := range x.Names {
				if s.logArgs[nm.Name] && i < len(x.Values) {
					s.hostLog[x.Values[i]] = true
				}
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				v, _ := strconv.Unquote(x.Value)
				if isLogPath(v) && !s.hostLog[x] {
					p := s.fset.Position(x.Pos())
					s.out = append(s.out, plugincheck.Finding{Rule: "logfiles-direct", Warn: true,
						Msg: fmt.Sprintf("%s:%d names %s; the jail hides the host's log directories, so read host logs through Plugin.ReadLogFile with logs.files instead", filepath.Base(p.Filename), p.Line, v)})
				}
				if isICMPNetwork(v) {
					s.direct(x.Pos(), "uses the network "+strconv.Quote(v))
				}
				for _, g := range gpuMarkers {
					if strings.Contains(v, g) {
						s.use(manifest.PermHWGPU, s.at(x)+" mentions "+g)
					}
				}
			}
		case *ast.CompositeLit:
			if sel, ok := x.Type.(*ast.SelectorExpr); ok {
				pkg, name := pkgOf(sel.X), sel.Sel.Name
				if (pkg == "net/http" && (name == "Client" || name == "Transport")) || (pkg == "net" && name == "Dialer") {
					s.use(manifest.PermNetOutbound, s.at(x)+" builds "+pkg+"."+name)
				}
			}
		case *ast.SelectorExpr:
			if pk := pkgOf(x.X); pk == "syscall" || pk == "golang.org/x/sys/unix" {
				switch x.Sel.Name {
				case "IPPROTO_ICMP", "IPPROTO_ICMPV6", "SOCK_RAW":
					s.direct(x.Pos(), "uses "+x.Sel.Name)
				}
			}
			s.selector(x, pkgOf)
		case *ast.CallExpr:
			s.call(x, pkgOf)
		}
		return true
	})
}

func floorAtLeast(declared, min string) bool {
	wantMaj, wantMin, err := manifest.ParseHostAPI(min)
	if err != nil {
		return false
	}
	maj, mn, err := manifest.HostAPIFloor(declared)
	return err == nil && (maj > wantMaj || (maj == wantMaj && mn >= wantMin))
}

func (s *scan) selector(x *ast.SelectorExpr, pkgOf func(ast.Expr) string) {
	name := x.Sel.Name
	if _, ok := sdkAPI[name]; ok {
		pkg := pkgOf(x.X)
		sdkFunc := !sdkMethodAPI[name] && (pkg == "pluginsdk" || strings.HasSuffix(pkg, "/pluginsdk"))
		if _, seen := s.sdkUses[name]; !seen && (sdkFunc || (sdkMethodAPI[name] && pkg == "" && !s.local[name])) {
			s.sdkUses[name] = s.at(x)
		}
	}
	if pkgOf(x.X) == "net/http" && name == "DefaultClient" {
		s.use(manifest.PermNetOutbound, s.at(x)+" uses http.DefaultClient")
		return
	}
	if pkgOf(x.X) != "" || s.local[name] || name == "Call" {
		return
	}
	if method, ok := sdkMethods[name]; ok {
		if _, seen := s.calls[method]; !seen {
			s.calls[method] = s.at(x) + " references " + name
		}
	}
}

func (s *scan) call(c *ast.CallExpr, pkgOf func(ast.Expr) string) {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	name, pkg := sel.Sel.Name, pkgOf(sel.X)
	switch {
	case pkg == "net" && strings.HasPrefix(name, "Listen"), pkg == "net/http" && strings.HasPrefix(name, "ListenAndServe"):
		s.use(manifest.PermNetListen, s.at(c)+" calls "+pkg+"."+name)
		return
	case strings.HasPrefix(name, "Dial"), pkg == "net" && strings.HasPrefix(name, "Lookup"), pkg == "" && strings.HasPrefix(name, "Lookup"),
		pkg == "net/http" && (name == "Get" || name == "Post" || name == "PostForm" || name == "Head" || strings.HasPrefix(name, "NewRequest")):
		s.use(manifest.PermNetOutbound, s.at(c)+" calls "+name)
		return
	case pkg != "":
		return
	}
	if name == "Serve" && len(c.Args) == 3 && !s.local[name] {
		s.capCall(name, c)
		return
	}
	if name == "HandleDeliver" && !s.local[name] {
		s.use(manifest.PermAlertsDeliver, s.at(c)+" calls HandleDeliver")
		return
	}
	method, ok := sdkMethods[name]
	if !ok || s.local[name] || (name == "Call" && len(c.Args) != 5) {
		return
	}
	if name == "Probe" && len(c.Args) == 2 {
		s.probe(c)
	}
	if name == "Call" || (name == "CapSeries" && len(c.Args) > 0) {
		s.capCall(name, c)
	}
	if _, seen := s.calls[method]; !seen {
		s.calls[method] = s.at(c) + " calls " + name
	}
	s.keys(name, c)
}

func (s *scan) probe(c *ast.CallExpr) {
	bl, ok := c.Args[0].(*ast.BasicLit)
	if !ok || bl.Kind != token.STRING {
		s.out = append(s.out, plugincheck.Finding{Rule: "probe-dynamic", Warn: true,
			Msg: s.at(c) + " calls Probe with a name the linter cannot read; pass a string literal so the permission it needs can be checked"})
		return
	}
	v, _ := strconv.Unquote(bl.Value)
	p, ok := protocol.ProbePerm[v]
	if !ok {
		s.out = append(s.out, plugincheck.Finding{Rule: "probe-unknown", Warn: true, Msg: fmt.Sprintf("%s probes %q, which this host does not list", s.at(c), v)})
		return
	}
	s.use(p, s.at(c)+" probes "+v)
}

func (s *scan) keys(name string, c *ast.CallExpr) {
	prefix := s.id + "."
	bad := func(lit ast.Expr) {
		bl, ok := lit.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			return
		}
		if v, _ := strconv.Unquote(bl.Value); strings.HasPrefix(v, prefix) {
			s.out = append(s.out, plugincheck.Finding{Rule: "series-prefix", Msg: fmt.Sprintf("%s: %q must not start with %q; the host adds the namespace", s.at(bl), v, prefix)})
		}
	}
	switch name {
	case "RaiseAlert", "ResolveAlert":
		if len(c.Args) > 0 {
			bad(c.Args[0])
		}
	case "Publish":
		for _, a := range c.Args {
			ast.Inspect(a, func(n ast.Node) bool {
				if kv, ok := n.(*ast.KeyValueExpr); ok {
					bad(kv.Key)
				}
				return true
			})
		}
	}
}
