package trinetra

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	maxComposeFiles      = 4
	maxComposeBytes      = 1 << 20
	maxComposeDepth      = 4
	maxComposeRead       = 64
	maxComposeSteps      = 1 << 16
	maxProjectContainers = 256
)

const dockerComposeFormat = `{{.Id}}	{{json .Name}}	{{json .Config.Labels}}	{{.HostnamePath}}	{{.HostsPath}}	{{.ResolvConfPath}}	{{.HostConfig.NetworkMode}}	{{.HostConfig.PidMode}}`

var errDockerAnswer = errors.New("docker inspect gave an unexpected answer")

// composeProject reads, from the daemon's own inspect of every container of the project, its name, working directory, compose files and protected-set facts.
func (a dockerAccess) composeProject(x Exec, name string) (pluginhost.ComposeProject, error) {
	var p pluginhost.ComposeProject
	pre := dockerPrefix(a)
	if pre == nil {
		return p, errors.New("docker is not available")
	}
	if !pluginhost.ComposeProjectRE.MatchString(name) {
		return p, errors.New("invalid Compose project name")
	}
	out, err := x.Run(pre[0], append(slices.Clone(pre[1:]), "ps", "-aq", "--no-trunc", "--filter", "label=com.docker.compose.project="+name)...)
	if err != nil {
		return p, a.dockerError("ps", err)
	}
	ids := strings.Fields(string(out))
	switch {
	case len(ids) == 0:
		return p, fmt.Errorf("%s is not a Compose project this plugin may update", name)
	case len(ids) > maxProjectContainers || slices.ContainsFunc(ids, func(id string) bool { return !isContainerID(id) }):
		return p, errDockerAnswer
	}
	out, err = x.Run(pre[0], append(append(slices.Clone(pre[1:]), "inspect", "--type", "container", "--format", dockerComposeFormat, "--"), ids...)...)
	if err != nil {
		return p, a.dockerError("inspect", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(ids) {
		return p, errDockerAnswer
	}
	var files, wd, envFile string
	for i, l := range lines {
		f := strings.Split(l, "\t")
		var cname string
		var labels map[string]string
		if len(f) != 8 || f[0] != ids[i] || json.Unmarshal([]byte(f[1]), &cname) != nil || json.Unmarshal([]byte(f[2]), &labels) != nil ||
			labels["com.docker.compose.project"] != name {
			return p, errDockerAnswer
		}
		cf, cw, ce := labels["com.docker.compose.project.config_files"], labels["com.docker.compose.project.working_dir"], labels["com.docker.compose.project.environment_file"]
		if i > 0 && (cf != files || cw != wd || ce != envFile) {
			return p, fmt.Errorf("the containers of Compose project %s disagree on its compose files, working directory or env file", name)
		}
		files, wd, envFile = cf, cw, ce
		p.Containers = append(p.Containers, pluginhost.ProjectContainer{Name: strings.TrimPrefix(cname, "/"),
			ContainerFacts: pluginhost.ContainerFacts{ID: f[0], HostnamePath: f[3], HostsPath: f[4], ResolvConfPath: f[5], NetworkMode: f[6], PidMode: f[7]}})
	}
	if files == "" || wd == "" {
		return p, fmt.Errorf("Compose project %s has no compose file labels", name)
	}
	if envFile != "" && envFile != filepath.Join(wd, ".env") {
		return p, &ComposeCheckError{Key: "label com.docker.compose.project.environment_file", Path: envFile, Rule: "is not " + qpath(filepath.Join(wd, ".env")) + ", the only env file an update reads"}
	}
	p.Name, p.WorkingDir, p.Files = name, wd, strings.Split(files, ",")
	return p, nil
}

var composeSteps = map[string][]string{"pull": {"pull"}, "up": {"up", "-d", "--no-build"}}

var composeMissing = []string{"'compose' is not a docker command", "unknown command: docker compose", "unknown shorthand flag: 'p' in -p"}

// composeRun runs the one fixed docker compose command for step on the project's labelled files and writes its output to out; a failed command's output stays on its ComposeRunError.
func (a dockerAccess) composeRun(x Exec, p pluginhost.ComposeProject, step string, out io.Writer) error {
	pre := dockerPrefix(a)
	if pre == nil {
		return errors.New("docker is not available")
	}
	tail, ok := composeSteps[step]
	if !ok || !pluginhost.ComposeProjectRE.MatchString(p.Name) || !cleanAbs(p.WorkingDir) || len(p.Files) == 0 || len(p.Files) > maxComposeFiles {
		return errors.New("refused compose command")
	}
	args := append(slices.Clone(pre[1:]), "compose", "-p", p.Name, "--project-directory", p.WorkingDir)
	for _, f := range p.Files {
		if !cleanAbs(f) {
			return errors.New("refused compose command")
		}
		args = append(args, "-f", f)
	}
	b, err := x.Run(pre[0], append(args, tail...)...)
	if err == nil {
		_, _ = out.Write(b)
		return nil
	}
	e := a.composeError("compose "+step, b, err)
	var ee *exec.ExitError
	if errors.Is(e, protocol.ErrNotAvailable) || strings.HasPrefix(e.Error(), "Trinetra reaches Docker through sudo") || !errors.As(err, &ee) {
		return e
	}
	return &ComposeRunError{Verb: step, Exit: ee.ExitCode(), Output: string(b), err: e}
}

// ComposeRunError is a docker compose step that exited non-zero, with its output, which can name host paths.
type ComposeRunError struct {
	Verb   string
	Exit   int
	Output string
	err    error
}

// ComposeExit marks the error for the broker, which shows the plugin only the step and exit code.
func (e *ComposeRunError) ComposeExit() int { return e.Exit }

func (e *ComposeRunError) Error() string {
	t := strings.TrimSpace(e.Output)
	if t == "" {
		t = e.err.Error()
	}
	if len(t) > 400 {
		i := len(t) - 400
		for i < len(t) && !utf8.RuneStart(t[i]) {
			i++
		}
		t = t[i:]
	}
	return fmt.Sprintf("docker compose %s exited %d: %s", e.Verb, e.Exit, strings.ReplaceAll(t, "\n", " | "))
}

var composeSeen atomic.Bool

// composeAvailable runs docker compose version until it first succeeds, so a missing plugin is refused before a ticket is spent.
func (a dockerAccess) composeAvailable(x Exec) error {
	pre := dockerPrefix(a)
	if pre == nil {
		return errors.New("docker is not available")
	}
	if composeSeen.Load() {
		return nil
	}
	b, err := x.Run(pre[0], append(slices.Clone(pre[1:]), "compose", "version")...)
	if err = a.composeError("compose version", b, err); err == nil {
		composeSeen.Store(true)
	}
	return err
}

func (a dockerAccess) composeError(verb string, out []byte, err error) error {
	switch {
	case err == nil:
		return nil
	case slices.ContainsFunc(composeMissing, func(s string) bool { return strings.Contains(err.Error(), s) || strings.Contains(string(out), s) }):
		return fmt.Errorf("%w: the Docker Compose plugin (docker compose) is not installed", protocol.ErrNotAvailable)
	}
	return a.dockerError(verb, err)
}

func cleanAbs(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

// ComposeCheckError is one refusal of the Compose file check: the file naming the path, the key naming it, the resolved path and the rule it breaks.
type ComposeCheckError struct{ File, Key, Path, Rule string }

// ComposeCheckFailed marks the error for the broker, which shows the plugin only that the check failed.
func (*ComposeCheckError) ComposeCheckFailed() {}

func (e *ComposeCheckError) Error() string {
	var b []string
	if e.File != "" {
		b = append(b, "compose file "+qpath(e.File))
		if e.Key != "" || e.Path != "" {
			b[0] += ":"
		}
	}
	if e.Key != "" {
		k := e.Key
		if strings.IndexFunc(k, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			k = strconv.Quote(k)
		}
		b = append(b, k)
	}
	if e.Path != "" {
		b = append(b, qpath(e.Path))
	}
	return strings.Join(append(b, e.Rule), " ")
}

// composeCheck refuses the project unless every file Compose will read for it, every .env beside those files and every ancestor of those are owned by root or euid and not writable by group or others; the daemon passes euid 0.
func composeCheck(p pluginhost.ComposeProject, euid int) error {
	if len(p.Files) == 0 || len(p.Files) > maxComposeFiles {
		return &ComposeCheckError{Rule: fmt.Sprintf("Compose project %s names %d compose files; at most %d are allowed", p.Name, len(p.Files), maxComposeFiles)}
	}
	w := &composeWalk{euid: euid, read: map[string]bool{}, done: map[string]bool{}, includes: map[string]bool{}}
	if err := w.own("", "working directory", p.WorkingDir, true); err != nil {
		return err
	}
	if err := w.dotEnv("", p.WorkingDir); err != nil {
		return err
	}
	for _, f := range p.Files {
		if err := w.file("", "compose file", f, p.WorkingDir, 0); err != nil {
			return err
		}
	}
	return nil
}

type composeWalk struct {
	euid                 int
	read, done, includes map[string]bool
	stack                []string
	steps, parses        int
}

type yPair struct {
	k string
	v *yNode
}

// file checks compose file f, named by key in from, and walks it with relative paths resolved against base.
func (w *composeWalk) file(from, key, f, base string, depth int) error {
	fail := func(rule string) error { return &ComposeCheckError{File: from, Key: key, Path: f, Rule: rule} }
	switch i := slices.Index(w.stack, f); {
	case depth > 0 && w.includes[f]:
		return &ComposeCheckError{File: f, Key: "include", Rule: nestedInclude}
	case w.done[f+"\x00"+base]:
		return nil
	case depth > maxComposeDepth:
		return fail(fmt.Sprintf("nests include and extends deeper than %d files", maxComposeDepth))
	case i >= 0 && i != len(w.stack)-1:
		return fail("makes an include or extends cycle")
	case !strings.HasSuffix(f, ".yml") && !strings.HasSuffix(f, ".yaml"):
		return fail("does not end in .yml or .yaml")
	}
	w.done[f+"\x00"+base] = true
	if w.parses++; w.parses > maxComposeRead {
		return fail(fmt.Sprintf("would make the check parse more than %d compose files", maxComposeRead))
	}
	if err := w.count(from, key, f); err != nil {
		return err
	}
	if err := w.own(from, key, f, false); err != nil {
		return err
	}
	if err := w.dotEnv(f, filepath.Dir(f)); err != nil {
		return err
	}
	li, err := os.Lstat(f)
	if err != nil {
		return fail("cannot be read")
	}
	fd, err := os.OpenFile(f, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fail("cannot be read")
	}
	fi, err := fd.Stat()
	if err != nil || !os.SameFile(li, fi) {
		fd.Close()
		return fail("changed while it was checked")
	}
	b, err := io.ReadAll(io.LimitReader(fd, maxComposeBytes+1))
	fd.Close()
	if err != nil {
		return fail("cannot be read")
	} else if len(b) > maxComposeBytes {
		return fail("is over 1 MiB")
	}
	docs, k, rule := composeParse(b)
	if rule != "" {
		return &ComposeCheckError{File: f, Key: k, Rule: rule}
	}
	w.stack = append(w.stack, f)
	defer func() { w.stack = w.stack[:len(w.stack)-1] }()
	for _, d := range docs {
		for _, top := range w.pairs(d) {
			if err := w.top(f, top, base, depth); err != nil {
				return err
			}
		}
	}
	if w.steps > maxComposeSteps {
		return &ComposeCheckError{File: f, Rule: "uses more YAML merges than this check follows"}
	}
	return nil
}

const nestedInclude = "is in an included or extended file; only the project's own compose files may include, as Compose versions resolve nested includes differently"

func (w *composeWalk) top(f string, top yPair, base string, depth int) error {
	if top.k == "include" && (top.v.kind != 's' || top.v.s != "") && (top.v.kind != 'l' || len(top.v.items) > 0) {
		if w.includes[f] = true; depth > 0 {
			return &ComposeCheckError{File: f, Key: "include", Rule: nestedInclude}
		}
	}
	if top.k == "include" {
		return w.include(f, top.v, base, depth)
	}
	for _, e := range w.pairs(top.v) {
		k := top.k + "." + e.k
		switch top.k {
		case "services":
			if err := w.service(f, k, e.v, base, depth); err != nil {
				return err
			}
		case "secrets", "configs":
			for _, n := range w.get(e.v, "file") {
				if err := w.ref(f, k+".file", n, base, true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// include follows each entry of a top-level include: its paths and env files resolve against base, and the included files against their project directory.
func (w *composeWalk) include(f string, v *yNode, base string, depth int) error {
	if v.kind == 's' && v.s == "" {
		return nil
	} else if v.kind != 'l' {
		return &ComposeCheckError{File: f, Key: "include", Rule: "is not a list"}
	}
	for i, it := range v.items {
		k := fmt.Sprintf("include[%d]", i)
		paths, envs, pd := []yPair{{k, it}}, []yPair(nil), []*yNode(nil)
		if it.kind == 'm' {
			if slices.Contains(it.keys, "<<") {
				return &ComposeCheckError{File: f, Key: k, Rule: "uses a YAML merge, which this check does not follow in include"}
			}
			paths, pd = nil, w.get(it, "project_directory")
			for _, n := range w.get(it, "path") {
				paths = append(paths, listed(k+".path", n)...)
			}
			for _, n := range w.get(it, "env_file") {
				envs = append(envs, listed(k+".env_file", n)...)
			}
		}
		var keys, files []string
		for _, p := range paths {
			s, err := w.path(f, p.k, p.v, base)
			if err != nil {
				return err
			} else if s != "" {
				keys, files = append(keys, p.k), append(files, s)
			}
		}
		if len(files) == 0 {
			continue
		}
		dir := filepath.Dir(files[0])
		for _, n := range pd {
			s, err := w.path(f, k+".project_directory", n, base)
			if err == nil && s != "" {
				dir, err = s, w.own(f, k+".project_directory", s, true)
			}
			if err != nil {
				return err
			}
		}
		for _, e := range envs {
			if err := w.envRef(f, e.k, e.v, base, true); err != nil {
				return err
			}
		}
		if err := w.dotEnv(f, dir); err != nil {
			return err
		}
		for j, fl := range files {
			if err := w.file(f, keys[j], fl, dir, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// service follows the env files, label files, extends file and pre_start hooks of one service; with up --no-build, Compose reads no build context.
func (w *composeWalk) service(f, key string, n *yNode, base string, depth int) error {
	for _, e := range w.pairs(n) {
		for _, it := range listed(key+"."+e.k, e.v) {
			var err error
			switch e.k {
			case "label_file":
				err = w.ref(f, it.k, it.v, base, true)
			case "pre_start":
				err = w.service(f, it.k, it.v, base, depth)
			case "env_file":
				if it.v.kind != 'm' {
					err = w.envRef(f, it.k, it.v, base, true)
					break
				}
				rs := w.get(it.v, "required")
				opt := len(rs) > 0 && !slices.ContainsFunc(rs, func(r *yNode) bool { return r.kind != 's' || strings.ToLower(r.s) != "false" })
				for _, p := range w.get(it.v, "path") {
					if err = w.envRef(f, it.k+".path", p, base, !opt); err != nil {
						break
					}
				}
			case "extends":
				for _, fn := range w.get(it.v, "file") {
					p, perr := w.path(f, it.k+".file", fn, base)
					if err = perr; err == nil && p != "" {
						err = w.file(f, it.k+".file", p, filepath.Dir(p), depth+1)
					}
					if err != nil {
						break
					}
				}
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func listed(k string, v *yNode) []yPair {
	if v.kind != 'l' {
		return []yPair{{k, v}}
	}
	out := make([]yPair, len(v.items))
	for i, it := range v.items {
		out[i] = yPair{fmt.Sprintf("%s[%d]", k, i), it}
	}
	return out
}

// ref checks the file or directory a path node names; a missing optional file needs a directory nobody else can write to.
func (w *composeWalk) ref(f, key string, n *yNode, base string, required bool) error {
	p, err := w.path(f, key, n, base)
	if err != nil {
		return err
	}
	if err := w.count(f, key, p); err != nil {
		return err
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) && !required {
		return w.own(f, key, filepath.Dir(p), true)
	}
	return w.own(f, key, p, err == nil && fi.IsDir())
}

// envRef is ref for an env file, which Compose skips when it is /dev/null.
func (w *composeWalk) envRef(f, key string, n *yNode, base string, required bool) error {
	if n.kind == 's' && n.s == "/dev/null" {
		return nil
	}
	return w.ref(f, key, n, base, required)
}

// path resolves a path node against base as Compose does, refusing what cannot be resolved statically.
func (w *composeWalk) path(f, key string, n *yNode, base string) (string, error) {
	s := n.s
	rule := ""
	switch {
	case n.kind != 's':
		s, rule = "", "is not a path"
	case s == "":
		rule = "is empty"
	case strings.Contains(s, "$"):
		rule = "uses variable interpolation, which this check cannot resolve"
	case strings.Contains(s, "://") || strings.HasPrefix(s, "github.com/") || strings.ContainsAny(s, "@:"):
		rule = "is remote or not a local path"
	case strings.HasPrefix(s, "~"):
		rule = "names a home directory"
	case strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0:
		rule = "has a control character"
	case filepath.IsAbs(s) && filepath.Clean(s) != s:
		rule = "is not a clean path"
	case !filepath.IsAbs(s):
		s = filepath.Join(base, s)
	}
	if rule != "" {
		return "", &ComposeCheckError{File: f, Key: key, Path: s, Rule: rule}
	}
	return s, nil
}

func (w *composeWalk) dotEnv(from, dir string) error {
	if err := w.own(from, "directory", dir, true); err != nil {
		return err
	}
	env := filepath.Join(dir, ".env")
	if _, err := os.Lstat(env); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := w.count(from, "env file", env); err != nil {
		return err
	}
	return w.own(from, "env file", env, false)
}

func (w *composeWalk) count(from, key, p string) error {
	if !w.read[p] {
		if w.read[p] = true; len(w.read) > maxComposeRead {
			return &ComposeCheckError{File: from, Key: key, Path: p, Rule: fmt.Sprintf("would make the check read more than %d files", maxComposeRead)}
		}
	}
	return nil
}

func (w *composeWalk) own(from, key, p string, dir bool) error {
	if rule := ownedRule(p, dir, w.euid); rule != "" {
		return &ComposeCheckError{File: from, Key: key, Path: p, Rule: rule}
	}
	return nil
}

// pairs gives the entries of mapping n with those merged in by << after them; a key set both ways is followed both ways.
func (w *composeWalk) pairs(n *yNode) []yPair {
	if n.kind != 'm' || w.steps > maxComposeSteps {
		return nil
	}
	var out []yPair
	for i, k := range n.keys {
		w.steps++
		if k != "<<" {
			out = append(out, yPair{k, n.vals[i]})
			continue
		}
		for _, m := range listed("", n.vals[i]) {
			out = append(out, w.pairs(m.v)...)
		}
	}
	return out
}

func (w *composeWalk) get(n *yNode, k string) []*yNode {
	var out []*yNode
	for _, e := range w.pairs(n) {
		if e.k == k {
			out = append(out, e.v)
		}
	}
	return out
}

var (
	composeAliasKeyRE = regexp.MustCompile(`(?:^|[\s{,?\[])\*\S+\s*:`)
	composeExplicitRE = regexp.MustCompile(`(?:^|[\s{,\[])\?(?:\s|$)`)
	composeEscapeRE   = regexp.MustCompile(`\\([xuU]|\n)`)
	composeTagRE      = regexp.MustCompile(`(?:^|[\s{,:\[])!`)
	composeSecOptRE   = regexp.MustCompile(`(?:^|[\s"'{,\[])(seccomp|apparmor|label|credentialspec)(\s*[=:]\s*)([^\s"'\]}]*)`)
	composeSecKeyRE   = regexp.MustCompile(`(?:^|[\s{,\[])["']?security_opt["']?\s*:`)
	composeTopKeys    = []string{"version", "name", "include", "services", "networks", "volumes", "secrets", "configs", "models"}
)

// composeParse applies the lexical refusals for what could hide or rewrite a key, then reads the documents; on refusal it gives the key or line and the rule.
func composeParse(b []byte) ([]*yNode, string, string) {
	s := strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(string(b), "\ufeff"), "\r\n", "\n"), "\r", "\n")
	if rule := composeRefusal(s); rule != "" {
		return nil, "", rule
	}
	docs, err := parseYAML(s)
	if err != nil {
		return nil, fmt.Sprintf("line %d", int(err.(yamlLine))), "uses YAML this check does not read"
	}
	return docs, "", ""
}

func composeRefusal(s string) string {
	if !utf8.ValidString(s) || strings.IndexFunc(s, func(r rune) bool { return r < ' ' && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 && r != 0x85 }) >= 0 {
		return "uses a control character or invalid UTF-8"
	}
	if strings.ContainsAny(s, "\u0085\u2028\u2029\ufeff") {
		return "uses a Unicode line break or byte order mark"
	}
	if composeTagRE.MatchString(s) {
		return "uses a YAML tag"
	}
	if securityOptInterpolated(s) {
		return "uses $ or an alias in security_opt, which interpolation can turn into a file reference"
	}
	for _, m := range composeSecOptRE.FindAllStringSubmatch(s, -1) {
		if v := m[3]; m[1] == "seccomp" && (v != "unconfined" || m[2] != "=" && m[2] != ":") || m[1] != "seccomp" && (strings.ContainsAny(v, "/$~") || strings.HasPrefix(v, ".")) {
			return "uses " + m[1] + " " + qpath(v) + " in security_opt, which can make Docker read a file this check has not seen"
		}
	}
	switch {
	case composeAliasKeyRE.MatchString(s):
		return "uses a YAML alias as a key"
	case composeExplicitRE.MatchString(s):
		return "uses an explicit YAML key"
	case composeEscapeRE.MatchString(s):
		return "uses a YAML escape this check does not read"
	}
	root := true
	for _, l := range strings.Split(s, "\n") {
		switch t := strings.TrimLeft(l, " \t"); {
		case t == "" || t[0] == '#' || l == "...":
			continue
		case l == "---":
			root = true
			continue
		case l[0] == '%':
			return "uses a YAML directive"
		case root && t != l:
			return "has an indented root"
		case t != l || isItem(l):
			continue
		}
		root = false
		if k, _, _ := strings.Cut(l, ":"); !slices.Contains(composeTopKeys, strings.TrimSpace(k)) && !strings.HasPrefix(k, "x-") {
			return "has a top-level key Compose does not know"
		}
	}
	return ""
}

func securityOptInterpolated(s string) bool {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		loc := composeSecKeyRE.FindStringIndex(l)
		if loc == nil {
			continue
		}
		in := len(l) - len(strings.TrimLeft(l, " \t"))
		if strings.ContainsAny(l[loc[1]:], "$*") {
			return true
		}
		for _, n := range lines[i+1:] {
			if t := strings.TrimLeft(n, " \t"); t != "" && t[0] != '#' && (len(n)-len(t) < in || len(n)-len(t) == in && t[0] != '-') {
				break
			} else if strings.ContainsAny(n, "$*") {
				return true
			}
		}
	}
	return false
}

// ownedRule applies the ownership rule to p and every ancestor; only an ancestor that is a sticky directory may be writable by others.
func ownedRule(p string, dir bool, euid int) string {
	if !cleanAbs(p) {
		return "is not an absolute clean path"
	}
	for q := filepath.Dir(p); ; q = filepath.Dir(q) {
		fi, err := os.Lstat(q)
		if err != nil {
			return "is under directory " + qpath(q) + ", which cannot be read"
		}
		if rule := ownRule(fi, true, true, euid); rule != "" {
			return "is under directory " + qpath(q) + ", which " + rule
		}
		if q == "/" {
			break
		}
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return "was not found"
	} else if err != nil {
		return "cannot be read"
	}
	return ownRule(fi, dir, false, euid)
}

func ownRule(fi os.FileInfo, dir, sticky bool, euid int) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return "is a symlink"
	case dir && !fi.IsDir():
		return "is not a directory"
	case !dir && !fi.Mode().IsRegular():
		return "is not a regular file"
	case !ok:
		return "has no owner"
	case st.Uid != 0 && euid == 0:
		return fmt.Sprintf("is owned by uid %d, not root", st.Uid)
	case st.Uid != 0 && int(st.Uid) != euid:
		return fmt.Sprintf("is owned by uid %d, not root or Trinetra (uid %d)", st.Uid, euid)
	case fi.Mode().Perm()&0o022 != 0 && !(sticky && fi.Mode()&os.ModeSticky != 0):
		return "is writable by group or others"
	}
	return ""
}

func qpath(p string) string {
	if len(p) > 256 || strings.IndexFunc(p, func(r rune) bool { return !unicode.IsPrint(r) || r == ' ' }) >= 0 {
		return strconv.Quote(p)
	}
	return p
}

// yNode is a node of the YAML subset parseYAML reads: 's' scalar, 'b' block scalar, 'm' mapping, 'l' sequence; an alias is the anchored node itself.
type yNode struct {
	kind  byte
	s     string
	keys  []string
	vals  []*yNode
	items []*yNode
}

type yamlLine int

func (l yamlLine) Error() string {
	return fmt.Sprintf("line %d uses YAML this check does not read", int(l))
}

type yParser struct {
	lines    []string
	i, depth int
	anchors  map[string]*yNode
}

const maxYAMLDepth = 64

var (
	yamlBlockHeaderRE = regexp.MustCompile(`^[|>][+-]?$`)
	yamlAnchorRE      = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	yamlEscapes       = map[byte]string{'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", '\t': "\t", 'n': "\n", 'v': "\v", 'f': "\f", 'r': "\r", 'e': "\x1b", ' ': " ", '"': "\"", '/': "/", '\\': "\\"}
)

// parseYAML reads the block and single-line flow YAML that Compose files use, one mapping per document, and refuses everything else.
func parseYAML(s string) ([]*yNode, error) {
	p := &yParser{lines: strings.Split(s, "\n"), anchors: map[string]*yNode{}}
	var docs []*yNode
	for {
		in, _ := p.cur()
		if p.i >= len(p.lines) {
			return docs, nil
		}
		if in < 0 {
			if l := strings.TrimRight(p.lines[p.i], " \t"); l != "---" && l != "..." {
				return nil, p.fail()
			}
			p.i, p.anchors = p.i+1, map[string]*yNode{}
			continue
		}
		if in != 0 {
			return nil, p.fail()
		}
		n, err := p.block(0)
		if err != nil {
			return nil, err
		}
		if j, _ := p.cur(); j >= 0 || n.kind != 'm' {
			return nil, p.fail()
		}
		docs = append(docs, n)
	}
}

func (p *yParser) fail() error { return yamlLine(min(p.i, len(p.lines)-1) + 1) }

// cur skips blank and comment lines and gives the indentation and text of the next line, or -1 at the end or a document marker; a line indented by a tab starts with one, which no reader of its text accepts.
func (p *yParser) cur() (int, string) {
	for ; p.i < len(p.lines); p.i++ {
		l := p.lines[p.i]
		t := strings.TrimLeft(l, " ")
		if u := trimWS(t); u == "" || u[0] == '#' {
			continue
		}
		if (strings.HasPrefix(l, "---") || strings.HasPrefix(l, "...")) && (len(l) == 3 || isWS(l[3])) {
			return -1, ""
		}
		return len(l) - len(t), strings.TrimRight(t, " \t")
	}
	return -1, ""
}

func isWS(b byte) bool       { return b == ' ' || b == '\t' }
func isFlowInd(b byte) bool  { return strings.IndexByte(",[]{}", b) >= 0 }
func isItem(c string) bool   { return c == "-" || strings.HasPrefix(c, "- ") }
func trimWS(s string) string { return strings.TrimLeft(s, " \t") }

func blank(rest string) bool {
	t := trimWS(rest)
	return t == "" || t[0] == '#' && t != rest
}

func cutWS(s string) (string, string) {
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i], trimWS(s[i:])
	}
	return s, ""
}

func (p *yParser) block(in int) (*yNode, error) {
	if p.depth++; p.depth > maxYAMLDepth {
		return nil, p.fail()
	}
	defer func() { p.depth-- }()
	_, c := p.cur()
	if isItem(c) {
		return p.seq(in)
	}
	if _, _, _, ok := splitKey(c); ok {
		return p.mapping(in)
	}
	p.i++
	return p.value(c, in-1, false)
}

func (p *yParser) mapping(in int) (*yNode, error) {
	n, seen := &yNode{kind: 'm'}, map[string]bool{}
	for {
		i, c := p.cur()
		if i < in || i == in && isItem(c) {
			return n, nil
		}
		anchor, k, rest, ok := splitKey(c)
		if i > in || !ok || seen[k] {
			return nil, p.fail()
		}
		if seen[k] = true; anchor != "" {
			if !p.define(anchor) {
				return nil, p.fail()
			}
			p.anchors[anchor] = &yNode{kind: 's', s: k}
		}
		p.i++
		v, err := p.value(rest, in, true)
		if err != nil {
			return nil, err
		}
		n.keys, n.vals = append(n.keys, k), append(n.vals, v)
	}
}

func (p *yParser) seq(in int) (*yNode, error) {
	n := &yNode{kind: 'l'}
	for {
		i, c := p.cur()
		if i < in || i == in && !isItem(c) {
			return n, nil
		} else if i > in {
			return nil, p.fail()
		}
		rest := strings.TrimLeft(c[1:], " ")
		var it *yNode
		var err error
		if _, _, _, ok := splitKey(rest); ok || isItem(rest) {
			col := in + len(c) - len(rest)
			p.lines[p.i] = strings.Repeat(" ", col) + rest
			it, err = p.block(col)
		} else {
			p.i++
			it, err = p.value(rest, in, false)
		}
		if err != nil {
			return nil, err
		}
		n.items = append(n.items, it)
	}
}

// value reads the node that starts with v, the rest of a line whose block is indented in, and whatever lines below belong to it.
func (p *yParser) value(v string, in int, inMap bool) (*yNode, error) {
	var anchor string
	if strings.HasPrefix(v, "&") {
		if anchor, v = cutWS(v[1:]); !p.define(anchor) {
			return nil, p.fail()
		}
	}
	var n *yNode
	var err error
	switch {
	case v == "" || v[0] == '#':
		switch i, c := p.cur(); {
		case i > in:
			n, err = p.block(i)
		case i == in && inMap && isItem(c):
			n, err = p.seq(in)
		default:
			n = &yNode{kind: 's'}
		}
		if err == nil && anchor != "" {
			p.anchors[anchor] = n
		}
		return n, err
	case v[0] == '*':
		name, rest := cutName(v[1:])
		if n = p.anchors[name]; n == nil || anchor != "" || !blank(rest) {
			return nil, p.fail()
		}
	case v[0] == '|' || v[0] == '>':
		if h, rest := cutWS(v); !yamlBlockHeaderRE.MatchString(h) || rest != "" && rest[0] != '#' {
			return nil, p.fail()
		}
		n = p.blockScalar(in)
		if anchor != "" {
			p.anchors[anchor] = n
		}
		return n, nil
	default:
		var rest string
		ok := false
		if v[0] == '[' || v[0] == '{' {
			n, rest, ok = p.flowNode(v)
		} else {
			n = &yNode{kind: 's'}
			n.s, rest, ok = scalar(v, false)
		}
		if !ok || !blank(rest) {
			return nil, p.fail()
		}
	}
	if anchor != "" {
		p.anchors[anchor] = n
	}
	return n, nil
}

// define reserves an anchor name until its node is read; a name used twice in a document is refused, as the reader and go-yaml would bind it at different points.
func (p *yParser) define(name string) bool {
	_, dup := p.anchors[name]
	p.anchors[name] = nil
	return yamlAnchorRE.MatchString(name) && !dup
}

func (p *yParser) blockScalar(in int) *yNode {
	var b []string
	m := -1
	for ; p.i < len(p.lines); p.i++ {
		l := p.lines[p.i]
		t := strings.TrimLeft(l, " ")
		if t == "" {
			b = append(b, "")
			continue
		}
		if m < 0 && len(l)-len(t) > in {
			m = len(l) - len(t)
		}
		if m < 0 || len(l)-len(t) < m {
			break
		}
		b = append(b, l[m:])
	}
	for len(b) > 0 && b[len(b)-1] == "" {
		b = b[:len(b)-1]
	}
	return &yNode{kind: 'b', s: strings.Join(b, "\n")}
}

func cutName(v string) (string, string) {
	i := strings.IndexFunc(v, func(r rune) bool { return r < 0x80 && (isWS(byte(r)) || isFlowInd(byte(r))) })
	if i < 0 {
		i = len(v)
	}
	return v[:i], v[i:]
}

// flowNode reads one node on a single line: a flow sequence or mapping, an alias, or a scalar, which in flow ends at a flow indicator.
func (p *yParser) flowNode(v string) (*yNode, string, bool) {
	switch {
	case v == "":
		return nil, "", false
	case v[0] == '*':
		name, rest := cutName(v[1:])
		return p.anchors[name], rest, p.anchors[name] != nil
	case v[0] != '[' && v[0] != '{':
		s, rest, ok := scalar(v, true)
		return &yNode{kind: 's', s: s}, rest, ok
	}
	if p.depth++; p.depth > maxYAMLDepth {
		return nil, "", false
	}
	defer func() { p.depth-- }()
	n, end, seen := &yNode{kind: 'l'}, byte(']'), map[string]bool{}
	if v[0] == '{' {
		n.kind, end = 'm', '}'
	}
	for v = trimWS(v[1:]); ; {
		if v != "" && v[0] == end {
			return n, v[1:], true
		}
		var it *yNode
		var ok bool
		if n.kind == 'l' {
			if it, v, ok = p.flowNode(v); !ok {
				return nil, "", false
			}
			n.items = append(n.items, it)
		} else {
			k, rest, ok := scalar(v, true)
			if rest = trimWS(rest); !ok || seen[k] || !strings.HasPrefix(rest, ":") {
				return nil, "", false
			}
			seen[k], it, v = true, &yNode{kind: 's'}, trimWS(rest[1:])
			if v != "" && v[0] != ',' && v[0] != end {
				if v == rest[1:] {
					return nil, "", false
				}
				if it, v, ok = p.flowNode(v); !ok {
					return nil, "", false
				}
			}
			n.keys, n.vals = append(n.keys, k), append(n.vals, it)
		}
		if v = trimWS(v); v != "" && v[0] == ',' {
			v = trimWS(v[1:])
		} else if v == "" || v[0] != end {
			return nil, "", false
		}
	}
}

// scalar reads one quoted or plain scalar from the front of v and gives the rest of v after it.
func scalar(v string, flow bool) (string, string, bool) {
	if v == "" {
		return "", "", false
	}
	var b strings.Builder
	switch q := v[0]; q {
	case '"', '\'':
		for j := 1; j < len(v); j++ {
			switch c := v[j]; {
			case c == q && q == '\'' && j+1 < len(v) && v[j+1] == '\'':
				b.WriteByte('\'')
				j++
			case c == q:
				return b.String(), v[j+1:], true
			case c == '\\' && q == '"':
				e, ok := "", j+1 < len(v)
				if ok {
					e, ok = yamlEscapes[v[j+1]]
				}
				if !ok {
					return "", "", false
				}
				b.WriteString(e)
				j++
			default:
				b.WriteByte(c)
			}
		}
		return "", "", false
	}
	if strings.IndexByte("-?:,[]{}#&*!|>'\"%@` \t", v[0]) >= 0 && (v[0] != '-' || len(v) == 1 || isWS(v[1]) || flow && isFlowInd(v[1])) {
		return "", "", false
	}
	end := len(v)
	for j := 1; j < len(v) && end == len(v); j++ {
		if c := v[j]; c == '#' && isWS(v[j-1]) || c == ':' && (j+1 == len(v) || isWS(v[j+1]) || flow && isFlowInd(v[j+1])) || flow && isFlowInd(c) {
			end = j
		}
	}
	s := strings.TrimRight(v[:end], " \t")
	return s, v[len(s):], true
}

// splitKey reads an implicit key line: an optional anchor, a scalar key, a colon and the rest.
func splitKey(c string) (string, string, string, bool) {
	var anchor string
	if strings.HasPrefix(c, "&") {
		if anchor, c = cutWS(c[1:]); !yamlAnchorRE.MatchString(anchor) {
			return "", "", "", false
		}
	}
	k, rest, ok := scalar(c, false)
	if rest = trimWS(rest); !ok || rest == "" || rest[0] != ':' || len(rest) > 1 && !isWS(rest[1]) {
		return "", "", "", false
	}
	return anchor, k, trimWS(rest[1:]), true
}
