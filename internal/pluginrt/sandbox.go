package pluginrt

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"syscall"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Limits are the per-plugin resource ceilings.
type Limits struct {
	MemoryMax string
	CPUQuota  string
	TasksMax  int
}

// SharedNprocCap bounds the tasks of all fallback plugins together; they share one user.
const SharedNprocCap = 512

// DefaultLimits applies to every plugin.
var DefaultLimits = Limits{MemoryMax: manifest.DefaultResources.Memory, CPUQuota: manifest.DefaultResources.CPU, TasksMax: manifest.DefaultResources.Tasks}

const TemplateUnitPath = "/etc/systemd/system/trinetra-plugin@.service"

// DropInPath is the per-plugin drop-in file.
func DropInPath(id string) string {
	return "/etc/systemd/system/trinetra-plugin@" + id + ".service.d/50-trinetra.conf"
}

// hardenedServiceProps are the [Service] properties shared by the template unit and the tier-1 probe, in unit-file order.
var hardenedServiceProps = []string{
	"Type=simple",
	"Restart=no",
	"DynamicUser=yes",
	"SupplementaryGroups=trinetra-plugin",
	"NoNewPrivileges=yes",
	"ProtectSystem=strict",
	"ProtectHome=yes",
	"PrivateTmp=yes",
	"PrivateDevices=yes",
	"ProtectKernelTunables=yes",
	"ProtectKernelModules=yes",
	"ProtectKernelLogs=yes",
	"ProtectControlGroups=yes",
	"ProtectClock=yes",
	"ProtectHostname=yes",
	"ProtectProc=invisible",
	"RestrictSUIDSGID=yes",
	"RestrictNamespaces=yes",
	"RestrictRealtime=yes",
	"LockPersonality=yes",
	"MemoryDenyWriteExecute=yes",
	"SystemCallArchitectures=native",
	"SystemCallFilter=@system-service",
	"SystemCallErrorNumber=EPERM",
	"CapabilityBoundingSet=",
	"AmbientCapabilities=",
	"UMask=0077",
	"StateDirectory=trinetra-plugins/%i",
	"RuntimeDirectory=trinetra-plugin/%i",
	"RuntimeDirectoryMode=0700",
}

// RenderTemplateUnit is the shared hardened template.
func RenderTemplateUnit() string {
	return "[Unit]\nDescription=Trinetra plugin %i\nBindsTo=trinetra.service\nAfter=trinetra.service\n\n[Service]\n" +
		strings.Join(hardenedServiceProps, "\n") + "\n"
}

// ProbeUnitProperties are the template's sandboxing properties for a transient probe unit, without the instance-specific entries.
func ProbeUnitProperties() []string {
	var out []string
	for _, p := range hardenedServiceProps {
		k, _, _ := strings.Cut(p, "=")
		switch k {
		case "Type", "Restart", "StateDirectory", "RuntimeDirectory", "RuntimeDirectoryMode":
			continue
		}
		out = append(out, p)
	}
	return out
}

// DynamicUserName is the per-plugin systemd dynamic user; it never equals the static trinetra-plugin user (systemd would reuse that one) and stays within systemd's 31 character limit.
func DynamicUserName(id string) string {
	const prefix = "trinetra-plugin-"
	if len(prefix)+len(id) <= 31 {
		return prefix + id
	}
	sum := sha256.Sum256([]byte(id))
	return prefix + id[:6] + "-" + hex.EncodeToString(sum[:4])
}

func unitEscape(s string) string { return strings.ReplaceAll(s, "%", "%%") }

// unitPath escapes an absolute path for a unit file; it reports false for a path with whitespace, quotes, backslashes or control characters.
func unitPath(p string) (string, bool) {
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, " \t\"'\\\x7f") {
		return "", false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < 0x20 {
			return "", false
		}
	}
	return unitEscape(p), true
}

// gpuDeviceLines undoes the template's PrivateDevices=yes and allows only NVIDIA and DRM device nodes.
// DevicePolicy=closed keeps /dev/null, /dev/zero, /dev/full, /dev/random and /dev/urandom reachable.
var gpuDeviceLines = func() string {
	var b strings.Builder
	b.WriteString("PrivateDevices=no\nDevicePolicy=closed\n")
	for _, g := range []string{"char-nvidia-frontend", "char-nvidia", "char-nvidia-uvm", "char-nvidia-caps", "char-drm"} {
		fmt.Fprintf(&b, "DeviceAllow=%s rw\n", g)
	}
	b.WriteString("DeviceAllow=/dev/nvidiactl rw\n")
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&b, "DeviceAllow=/dev/nvidia%d rw\n", i)
	}
	b.WriteString("DeviceAllow=/dev/nvidia-uvm rw\nDeviceAllow=/dev/nvidia-uvm-tools rw\n")
	return b.String()
}()

// BindFilterExecStartPre is the privileged ExecStartPre line that attaches the bind filter (the protocol program alone when bind is false); it reports false when unit files cannot carry self.
func BindFilterExecStartPre(self string, bind bool) (string, bool) {
	p, ok := unitPath(self)
	if !ok {
		return "", false
	}
	flag := "--bind-filter"
	if !bind {
		flag = "--sock-filter"
	}
	return "+" + p + " plugin-exec " + flag, true
}

// RenderDropIn sets ExecStart, credentials, env, the per-permission network policy and hides the log roots from every plugin; it returns "" for an invalid id or, with filterSelf set, a filterSelf that unit files cannot carry.
// A non-empty filterSelf replaces SocketBindDeny with an ExecStartPre that attaches the bind filter.
func RenderDropIn(id, execPath, hostSocket, tokenPath string, perms []manifest.Permission, lim Limits, logRoots []string, filterSelf string) string {
	if !manifest.IDPattern.MatchString(id) {
		return ""
	}
	has := map[manifest.Permission]bool{}
	for _, p := range perms {
		has[p] = true
	}
	net := has[manifest.PermNetOutbound] || has[manifest.PermNetListen]
	var b strings.Builder
	b.WriteString("[Service]\n")
	fmt.Fprintf(&b, "User=%s\n", DynamicUserName(id))
	b.WriteString("ExecStart=\n")
	fmt.Fprintf(&b, "ExecStart=%s\n", unitEscape(execPath))
	if filterSelf != "" {
		line, ok := BindFilterExecStartPre(filterSelf, !has[manifest.PermNetListen])
		if !ok {
			return ""
		}
		b.WriteString("ExecStartPre=\nExecStartPre=" + line + "\n")
	}
	fmt.Fprintf(&b, "LoadCredential=token:%s\n", unitEscape(tokenPath))
	fmt.Fprintf(&b, "Environment=%s=%s\n", protocol.EnvPluginID, id)
	fmt.Fprintf(&b, "Environment=%s=%s\n", protocol.EnvHostSocket, unitEscape(hostSocket))
	fmt.Fprintf(&b, "Environment=%s=/run/trinetra-plugin/%s/plugin.sock\n", protocol.EnvPluginSocket, id)
	fmt.Fprintf(&b, "Environment=%s=/run/credentials/%%n/token\n", protocol.EnvTokenFile)
	fmt.Fprintf(&b, "Environment=%s=%%S/trinetra-plugins/%s\n", protocol.EnvDataDir, id)
	fmt.Fprintf(&b, "MemoryMax=%s\n", lim.MemoryMax)
	b.WriteString("MemorySwapMax=0\n")
	fmt.Fprintf(&b, "CPUQuota=%s\n", lim.CPUQuota)
	fmt.Fprintf(&b, "TasksMax=%d\n", lim.TasksMax)
	families := "AF_UNIX"
	if net {
		families += " AF_INET AF_INET6"
	}
	fmt.Fprintf(&b, "RestrictAddressFamilies=%s\n", families)
	if !net {
		b.WriteString("IPAddressDeny=any\n")
	}
	if filterSelf == "" && !has[manifest.PermNetListen] {
		b.WriteString("SocketBindDeny=any\n")
	}
	for _, r := range logRoots {
		if p, ok := unitPath(r); ok {
			fmt.Fprintf(&b, "InaccessiblePaths=-%s\n", p)
		}
	}
	if has[manifest.PermHWGPU] {
		b.WriteString(gpuDeviceLines)
	}
	return b.String()
}

// Rlimit is one resource limit for the non-systemd fallback.
type Rlimit struct {
	Resource int
	Cur, Max uint64
}

func parseSize(s string) (uint64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty size")
	}
	mult := uint64(1)
	switch s[len(s)-1] {
	case 'K':
		mult = 1 << 10
	case 'M':
		mult = 1 << 20
	case 'G':
		mult = 1 << 30
	}
	if mult != 1 {
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("size %q: %w", s, err)
	}
	return n * mult, nil
}

// Rlimits is the non-systemd fallback: RLIMIT_DATA = MemoryMax, NPROC = SharedNprocCap, NOFILE 1024, CORE 0.
// RLIMIT_AS is not used: the Go runtime reserves far more address space than it touches and cannot start under it.
// NPROC counts every process and thread of the shared plugin user, so it is a ceiling for all plugins together, not TasksMax.
func Rlimits(lim Limits) ([]Rlimit, error) {
	mem, err := parseSize(lim.MemoryMax)
	if err != nil {
		return nil, err
	}
	if lim.TasksMax <= 0 {
		return nil, fmt.Errorf("tasks max %d must be positive", lim.TasksMax)
	}
	return []Rlimit{
		{Resource: syscall.RLIMIT_DATA, Cur: mem, Max: mem},
		{Resource: rlimitNproc, Cur: SharedNprocCap, Max: SharedNprocCap},
		{Resource: syscall.RLIMIT_NOFILE, Cur: 1024, Max: 1024},
		{Resource: syscall.RLIMIT_CORE, Cur: 0, Max: 0},
	}, nil
}
