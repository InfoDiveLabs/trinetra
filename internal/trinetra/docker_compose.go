package trinetra

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"unicode"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	maxComposeFiles      = 4
	maxComposeBytes      = 1 << 20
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
		return p, fmt.Errorf("Compose project %s was started with label com.docker.compose.project.environment_file %s; an update reads only %s", name, qpath(envFile), qpath(filepath.Join(wd, ".env")))
	}
	p.Name, p.WorkingDir, p.Files = name, wd, strings.Split(files, ",")
	return p, nil
}

var composeSteps = map[string][]string{"pull": {"pull"}, "up": {"up", "-d", "--no-build"}}

var composeMissing = []string{"'compose' is not a docker command", "unknown command: docker compose", "unknown shorthand flag: 'p' in -p"}

// composeRun runs the one fixed docker compose command for step on the project's labelled files and writes its output to out.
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
	_, _ = out.Write(b)
	return a.composeError("compose "+step, b, err)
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

// composeCheck refuses the project unless its working directory, its compose files, any .env beside them and every ancestor of those are owned by root or euid and not writable by group or others, and no compose file names another file for Compose to read.
func composeCheck(p pluginhost.ComposeProject, euid int) error {
	if len(p.Files) == 0 || len(p.Files) > maxComposeFiles {
		return fmt.Errorf("Compose project %s names %d compose files; at most %d are allowed", p.Name, len(p.Files), maxComposeFiles)
	}
	if err := checkOwned("working directory", p.WorkingDir, true, euid); err != nil {
		return err
	}
	for _, d := range append([]string{p.WorkingDir}, p.Files...) {
		if d != p.WorkingDir {
			if err := checkComposeFile(d, euid); err != nil {
				return err
			}
			d = filepath.Dir(d)
		}
		env := filepath.Join(d, ".env")
		if _, err := os.Lstat(env); errors.Is(err, os.ErrNotExist) {
			if err := checkOwned("directory", d, true, euid); err != nil {
				return err
			}
		} else if err := checkOwned("env file", env, false, euid); err != nil {
			return err
		}
	}
	return nil
}

func checkComposeFile(path string, euid int) error {
	if !strings.HasSuffix(path, ".yml") && !strings.HasSuffix(path, ".yaml") {
		return fmt.Errorf("compose file %s does not end in .yml or .yaml", qpath(path))
	}
	if err := checkOwned("compose file", path, false, euid); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("compose file %s cannot be read", qpath(path))
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxComposeBytes+1))
	if err != nil || len(b) > maxComposeBytes {
		return fmt.Errorf("compose file %s cannot be read or is over 1 MiB", qpath(path))
	}
	if rule := composeRefusal(b); rule != "" {
		return fmt.Errorf("compose file %s %s", qpath(path), rule)
	}
	return nil
}

var (
	composeRefKeyRE   = regexp.MustCompile(`(?:^|[\s{,?\[\x{85}\x{2028}\x{2029}])["']?(include|extends|env_file|label_file|build|file)["']?\s*:`)
	composeAliasKeyRE = regexp.MustCompile(`(?:^|[\s{,?\[\x{85}\x{2028}\x{2029}])\*\S+\s*:`)
	composeExplicitRE = regexp.MustCompile(`(?:^|[\s{,\[\x{85}\x{2028}\x{2029}])\?(?:\s|$)`)
	composeEscapeRE   = regexp.MustCompile(`\\([xuU]|\r?\n)`)
	composeTagRE      = regexp.MustCompile(`(?:^|[\s{,:\[\x{85}\x{2028}\x{2029}])!`)
	composeSecOptRE   = regexp.MustCompile(`(?:^|[\s"'{,\[])(seccomp|apparmor|label|credentialspec)(\s*[=:]\s*)([^\s"'\]}]*)`)
	composeSecKeyRE   = regexp.MustCompile(`(?:^|[\s{,\[])["']?security_opt["']?\s*:`)
	composeTopKeys    = []string{"version", "name", "services", "networks", "volumes", "secrets", "configs", "models"}
)

// composeRefusal names what in a compose file could make Compose read a file the check has not seen, or hide such a key from this scan; it errs towards refusing.
func composeRefusal(b []byte) string {
	s := strings.ReplaceAll(strings.ReplaceAll(strings.TrimPrefix(string(b), "\ufeff"), "\r\n", "\n"), "\r", "\n")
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
	switch m := composeRefKeyRE.FindStringSubmatch(s); {
	case m != nil:
		return "uses " + m[1] + ", which makes Compose read files this check does not follow"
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
		case root && t != l:
			return "has an indented root"
		case t != l:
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
		in, block := len(l)-len(strings.TrimLeft(l, " \t")), l[loc[1]:]
		for _, n := range lines[i+1:] {
			if t := strings.TrimLeft(n, " \t"); t != "" && t[0] != '#' && (len(n)-len(t) < in || len(n)-len(t) == in && t[0] != '-') {
				break
			}
			block += "\n" + n
		}
		if strings.ContainsAny(block, "$*") {
			return true
		}
	}
	return false
}

// checkOwned applies the ownership rule to p and every ancestor; only an ancestor that is a sticky directory may be writable by others.
func checkOwned(label, p string, dir bool, euid int) error {
	if !cleanAbs(p) {
		return fmt.Errorf("%s %s is not an absolute clean path", label, qpath(p))
	}
	for q := filepath.Dir(p); ; q = filepath.Dir(q) {
		fi, err := os.Lstat(q)
		if err != nil {
			return fmt.Errorf("%s %s: directory %s cannot be read", label, qpath(p), qpath(q))
		}
		if rule := ownRule(fi, true, true, euid); rule != "" {
			return fmt.Errorf("%s %s: directory %s %s", label, qpath(p), qpath(q), rule)
		}
		if q == "/" {
			break
		}
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s %s was not found", label, qpath(p))
	} else if err != nil {
		return fmt.Errorf("%s %s cannot be read", label, qpath(p))
	}
	if rule := ownRule(fi, dir, false, euid); rule != "" {
		return fmt.Errorf("%s %s %s", label, qpath(p), rule)
	}
	return nil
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
