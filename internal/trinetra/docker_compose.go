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

const dockerComposeFormat = `{{.Id}}	{{json .Name}}	{{json .Config.Labels}}	{{.HostnamePath}}	{{.HostsPath}}	{{.ResolvConfPath}}	{{.HostConfig.NetworkMode}}`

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
		return p, fmt.Errorf("no Compose project named %s", name)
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
	var files, wd string
	for i, l := range lines {
		f := strings.Split(l, "\t")
		var cname string
		var labels map[string]string
		if len(f) != 7 || f[0] != ids[i] || json.Unmarshal([]byte(f[1]), &cname) != nil || json.Unmarshal([]byte(f[2]), &labels) != nil ||
			labels["com.docker.compose.project"] != name {
			return p, errDockerAnswer
		}
		cf, cw := labels["com.docker.compose.project.config_files"], labels["com.docker.compose.project.working_dir"]
		if i > 0 && (cf != files || cw != wd) {
			return p, fmt.Errorf("the containers of Compose project %s disagree on its compose files or working directory", name)
		}
		files, wd = cf, cw
		p.Containers = append(p.Containers, pluginhost.ProjectContainer{Name: strings.TrimPrefix(cname, "/"),
			ContainerFacts: pluginhost.ContainerFacts{ID: f[0], HostnamePath: f[3], HostsPath: f[4], ResolvConfPath: f[5], NetworkMode: f[6]}})
	}
	if files == "" || wd == "" {
		return p, fmt.Errorf("Compose project %s has no compose file labels", name)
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
	if err != nil && slices.ContainsFunc(composeMissing, func(s string) bool { return strings.Contains(err.Error(), s) }) {
		return fmt.Errorf("%w: the Docker Compose plugin (docker compose) is not installed", protocol.ErrNotAvailable)
	}
	if err != nil {
		return a.dockerError("compose "+step, err)
	}
	return nil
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
	composeTopKeys    = []string{"version", "name", "services", "networks", "volumes", "secrets", "configs", "models"}
)

// composeRefusal names what in a compose file could make Compose read a file the check has not seen, or hide such a key from this scan; it errs towards refusing.
func composeRefusal(b []byte) string {
	s := strings.TrimPrefix(string(b), "\ufeff")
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
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimRight(l, "\r"); l == "" || strings.IndexByte(" \t#", l[0]) >= 0 || l == "---" || l == "..." {
			continue
		}
		if k, _, _ := strings.Cut(l, ":"); !slices.Contains(composeTopKeys, strings.TrimSpace(k)) && !strings.HasPrefix(k, "x-") {
			return "has a top-level key Compose does not know"
		}
	}
	return ""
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
