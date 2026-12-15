package trinetra

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type dockerAccess struct {
	method    string // "socket" | "group" | "sudo"
	sudo      bool
	available bool
	swarm     bool // this node is an active Swarm member (#118)
}

const dockerPSFormat = "{{.Names}}\t{{.State}}\t{{.Status}}"

func probeDocker(x Exec, fs FileSource) dockerAccess {
	// Try a plain `docker ps` first (works as root or with group membership).
	if _, err := x.Run("docker", "ps", "-a", "--format", dockerPSFormat); err == nil {
		method := "socket"
		if _, e := fs.Read("/var/run/docker.sock"); e != nil {
			method = "group"
		}
		da := dockerAccess{method: method, available: true}
		da.swarm = probeSwarm(x, false)
		return da
	}
	// Fall back to sudo.
	if _, err := x.Run("sudo", "docker", "ps", "-a", "--format", dockerPSFormat); err == nil {
		da := dockerAccess{method: "sudo", sudo: true, available: true}
		da.swarm = probeSwarm(x, true)
		return da
	}
	return dockerAccess{available: false}
}

// probeSwarm reports whether this node is an ACTIVE Swarm member (#118), via `docker info
// --format {{.Swarm.LocalNodeState}}` == "active".
func probeSwarm(x Exec, sudo bool) bool {
	args := []string{"info", "--format", "{{.Swarm.LocalNodeState}}"}
	var out []byte
	var err error
	if sudo {
		out, err = x.Run("sudo", append([]string{"docker"}, args...)...)
	} else {
		out, err = x.Run("docker", args...)
	}
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "active"
}

func (a dockerAccess) list(x Exec) ([]Container, error) {
	var out []byte
	var err error
	if a.sudo {
		out, err = x.Run("sudo", "docker", "ps", "-a", "--format", dockerPSFormat)
	} else {
		out, err = x.Run("docker", "ps", "-a", "--format", dockerPSFormat)
	}
	if err != nil {
		return nil, err
	}
	return parseDockerPS(string(out)), nil
}

type Container struct {
	Name     string
	State    string
	Restarts int
}

func parseDockerPS(s string) []Container {
	var cs []Container
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 2 {
			continue
		}
		cs = append(cs, Container{Name: f[0], State: f[1]})
	}
	return cs
}

// dockerStatsFormat mirrors dockerPSFormat above: a --format string for `docker stats
// --no-stream` that produces one tab-separated line per container.
const dockerStatsFormat = "{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.NetIO}}"

// ContainerStat is one container's point-in-time resource usage, as parsed
// from `docker stats --no-stream`.
type ContainerStat struct {
	Name    string
	CPUPct  float64
	MemMiB  float64
	NetRxMB float64
	NetTxMB float64
}

// stats runs `docker stats --no-stream` via the access method probeDocker
// recorded (plain or sudo), mirroring list's dispatch above.
func (a dockerAccess) stats(x Exec) ([]ContainerStat, error) {
	var out []byte
	var err error
	if a.sudo {
		out, err = x.Run("sudo", "docker", "stats", "--no-stream", "--format", dockerStatsFormat)
	} else {
		out, err = x.Run("docker", "stats", "--no-stream", "--format", dockerStatsFormat)
	}
	if err != nil {
		return nil, err
	}
	return parseDockerStats(string(out)), nil
}

// validContainerName reports whether name is a plausible docker container name or id:
// docker's own charset ([A-Za-z0-9][A-Za-z0-9_.-]*).
func validContainerName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '_' || c == '.' || c == '-':
			if i == 0 { // docker names never start with a separator
				return false
			}
		default:
			return false
		}
	}
	return true
}

// logs returns the last `lines` log lines of container name via `docker logs --tail N`,
// dispatching plain/sudo like list and stats.
func (a dockerAccess) logs(x Exec, name string, lines int) (string, error) {
	if lines <= 0 {
		lines = 200
	}
	tail := strconv.Itoa(lines)
	var out []byte
	var err error
	if a.sudo {
		out, err = x.Run("sudo", "docker", "logs", "--tail", tail, name)
	} else {
		out, err = x.Run("docker", "logs", "--tail", tail, name)
	}
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// parseDockerStats parses dockerStatsFormat output ("name\tcpu%\tmemUsage\t netIO" per
// line) into ContainerStat values.
func parseDockerStats(s string) []ContainerStat {
	var out []ContainerStat
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 4 {
			continue
		}
		cpuPct, ok := parsePercent(f[1])
		if !ok {
			continue
		}
		memMiB, ok := parseMemUsage(f[2])
		if !ok {
			continue
		}
		rxMB, txMB, ok := parseNetIO(f[3])
		if !ok {
			continue
		}
		out = append(out, ContainerStat{
			Name:    f[0],
			CPUPct:  cpuPct,
			MemMiB:  memMiB,
			NetRxMB: rxMB,
			NetTxMB: txMB,
		})
	}
	return out
}

// parsePercent parses docker's CPUPerc field, e.g. "11.20%" -> 11.2.
func parsePercent(s string) (float64, bool) {
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s), "%"))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// parseMemUsage parses docker's MemUsage field, e.g. "512MiB / 16GiB", and
// returns the "used" side (before the "/") in MiB.
func parseMemUsage(s string) (float64, bool) {
	used, _, ok := splitSlash(s)
	if !ok {
		return 0, false
	}
	return parseBinarySize(used)
}

// parseNetIO parses docker's NetIO field, e.g. "2.1MB / 0.4MB", returning
// (rx, tx) in MB (decimal, 1000-based, matching docker's own formatting).
func parseNetIO(s string) (rxMB, txMB float64, ok bool) {
	rx, tx, ok := splitSlash(s)
	if !ok {
		return 0, 0, false
	}
	rxMB, ok1 := pluginhost.ParseDecimalSize(rx)
	txMB, ok2 := pluginhost.ParseDecimalSize(tx)
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return rxMB, txMB, true
}

// splitSlash splits a docker "used / total" style field on " / ", trimming
// whitespace from both sides.
func splitSlash(s string) (left, right string, ok bool) {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), true
}

// binarySizeUnits maps docker's binary (1024-based) size suffixes to their value in MiB.
var binarySizeUnits = []struct {
	suffix string
	toMiB  float64
}{
	{"GiB", 1024},
	{"MiB", 1},
	{"KiB", 1.0 / 1024},
	{"B", 1.0 / (1024 * 1024)},
}

// parseBinarySize parses a docker binary-unit size like "512MiB", "1.5GiB",
// "900KiB", or "512B" into MiB.
func parseBinarySize(s string) (float64, bool) {
	for _, u := range binarySizeUnits {
		if strings.HasSuffix(s, u.suffix) {
			n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(s, u.suffix)), 64)
			if err != nil {
				return 0, false
			}
			return n * u.toMiB, true
		}
	}
	return 0, false
}

const dockerDetailFormat = "{{.Id}}\t{{.Name}}\t{{.Config.Image}}\t{{.Image}}\t{{with index .State \"Health\"}}{{.Status}}{{end}}\t{{.RestartCount}}\t{{.State.StartedAt}}\t{{json .Config.Labels}}\t{{.HostnamePath}}\t{{.HostsPath}}\t{{.ResolvConfPath}}\t{{.HostConfig.NetworkMode}}\t{{.HostConfig.PidMode}}"

// details reports each container's image, health, restarts, start time, labels and protected-set facts through one fixed inspect template.
func (a dockerAccess) details(x Exec) ([]pluginhost.ContainerDetail, error) {
	pre := dockerPrefix(a)
	if pre == nil {
		return nil, errors.New("docker is not available")
	}
	out, err := x.Run(pre[0], append(slices.Clone(pre[1:]), "ps", "-aq", "--no-trunc")...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, l := range strings.Fields(string(out)) {
		if isContainerID(l) {
			ids = append(ids, l)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	args := append(slices.Clone(pre[1:]), "inspect", "--type", "container", "--format", dockerDetailFormat)
	out, err = x.Run(pre[0], append(args, ids...)...)
	ds := parseDockerDetails(string(out))
	if err != nil && len(ds) == 0 {
		return nil, err
	}
	return ds, nil
}

func isContainerID(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

func parseDockerDetails(s string) []pluginhost.ContainerDetail {
	var out []pluginhost.ContainerDetail
	for _, line := range strings.Split(s, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 13 || !isContainerID(f[0]) {
			continue
		}
		restarts, err := strconv.Atoi(f[5])
		if err != nil {
			continue
		}
		var labels map[string]string
		if json.Unmarshal([]byte(f[7]), &labels) != nil {
			continue
		}
		d := pluginhost.ContainerDetail{ID: f[0], Name: strings.TrimPrefix(f[1], "/"), Image: f[2], ImageID: f[3], Health: f[4], Restarts: restarts, Labels: labels,
			Facts: pluginhost.ContainerFacts{ID: f[0], HostnamePath: f[8], HostsPath: f[9], ResolvConfPath: f[10], NetworkMode: f[11], PidMode: f[12]}}
		if t, err := time.Parse(time.RFC3339Nano, f[6]); err == nil && t.Year() > 1 {
			d.StartedAt = t.Unix()
		}
		out = append(out, d)
	}
	return out
}

const dockerResolveFormat = `{{.Id}}	{{.Name}}	{{json (index .Config.Labels "trinetra.control")}}	{{.HostnamePath}}	{{.HostsPath}}	{{.ResolvConfPath}}	{{.HostConfig.NetworkMode}}	{{.HostConfig.PidMode}}`

// resolve reports, from one fixed inspect, the container's id, Docker's own name for it, whether it carries trinetra.control=true, and the facts the protected set needs.
func (a dockerAccess) resolve(x Exec, name string) (pluginhost.ContainerFacts, string, bool, error) {
	var f pluginhost.ContainerFacts
	pre := dockerPrefix(a)
	if pre == nil {
		return f, "", false, errors.New("docker is not available")
	}
	if !validContainerName(name) {
		return f, "", false, errors.New("invalid container name")
	}
	out, err := x.Run(pre[0], append(slices.Clone(pre[1:]), "inspect", "--type", "container", "--format", dockerResolveFormat, "--", name)...)
	if err != nil {
		return f, "", false, a.dockerError("inspect", err)
	}
	line, ok := strings.CutSuffix(string(out), "\n")
	fs := strings.Split(line, "\t")
	if !ok || strings.Contains(line, "\n") || len(fs) != 8 {
		return f, "", false, errors.New("docker inspect gave an unexpected answer")
	}
	var label string
	if err := json.Unmarshal([]byte(fs[2]), &label); err != nil {
		return f, "", false, errors.New("docker inspect gave an unexpected answer")
	}
	f = pluginhost.ContainerFacts{ID: fs[0], HostnamePath: fs[3], HostsPath: fs[4], ResolvConfPath: fs[5], NetworkMode: fs[6], PidMode: fs[7]}
	return f, strings.TrimPrefix(fs[1], "/"), label == "true", nil
}

const dockerVerifyFormat = "{{.Id}}\t{{.Name}}"

// verify inspects id afresh and refuses unless Docker still reports that id under name, so a container named like a removed id is never acted on.
func (a dockerAccess) verify(x Exec, id, name string) error {
	pre := dockerPrefix(a)
	if pre == nil {
		return errors.New("docker is not available")
	}
	if !isContainerID(id) || !validContainerName(name) {
		return errors.New("refused container check")
	}
	out, err := x.Run(pre[0], append(slices.Clone(pre[1:]), "inspect", "--type", "container", "--format", dockerVerifyFormat, "--", id)...)
	if err != nil {
		return a.dockerError("inspect", err)
	}
	if string(out) != id+"\t/"+name+"\n" {
		return fmt.Errorf("container %s is no longer %s; nothing was run", id[:12], name)
	}
	return nil
}

// control runs exactly one fixed docker command for verb on the container id.
func (a dockerAccess) control(x Exec, verb string, timeoutS int, id string) ([]byte, error) {
	pre := dockerPrefix(a)
	if pre == nil {
		return nil, errors.New("docker is not available")
	}
	if !isContainerID(id) {
		return nil, errors.New("not a full container id")
	}
	t := strconv.Itoa(timeoutS)
	var args []string
	switch verb {
	case "start", "pause", "unpause":
		if timeoutS == 0 {
			args = []string{verb, "--", id}
		}
	case "kill":
		if timeoutS == 0 {
			args = []string{"kill", "-s", "KILL", "--", id}
		}
	case "stop", "restart":
		if timeoutS >= 0 && timeoutS <= protocol.MaxStopTimeoutS {
			args = []string{verb, "-t", t, "--", id}
		}
	}
	if args == nil {
		return nil, errors.New("refused container verb or timeout")
	}
	out, err := x.Run(pre[0], append(slices.Clone(pre[1:]), args...)...)
	if err != nil {
		return out, a.dockerError(verb, err)
	}
	return out, nil
}

var pruneArgs = map[string][]string{
	"dangling":    {"image", "prune", "-f"},
	"build-cache": {"builder", "prune", "-f"},
	"unused":      {"image", "prune", "-a", "-f", "--filter", "until=24h"},
}

// prune runs the one fixed docker prune command for what and writes its stdout to out.
func (a dockerAccess) prune(x Exec, what string, out io.Writer) error {
	pre := dockerPrefix(a)
	if pre == nil {
		return errors.New("docker is not available")
	}
	args, ok := pruneArgs[what]
	if !ok {
		return errors.New("refused prune")
	}
	b, err := x.Run(pre[0], append(slices.Clone(pre[1:]), args...)...)
	_, _ = out.Write(b)
	if err != nil {
		return a.dockerError(args[0]+" prune", err)
	}
	return nil
}

var exitStatusRE = regexp.MustCompile(`^exit status \d+: `)

var sudoRefusals = []string{"a password is required", "is not allowed to execute", "may not run sudo", "a terminal is required"}

func (a dockerAccess) dockerError(verb string, err error) error {
	full := err.Error()
	if a.sudo && slices.ContainsFunc(sudoRefusals, func(s string) bool { return strings.Contains(full, s) }) {
		return pluginhost.SudoRefusal(fmt.Sprintf("Trinetra reaches Docker through sudo and the sudoers rule does not allow %q; see trinetra doctor", "docker "+verb))
	}
	msg, _, _ := strings.Cut(full, "\n")
	return errors.New(exitStatusRE.ReplaceAllString(msg, ""))
}
