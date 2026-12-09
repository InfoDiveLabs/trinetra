package pluginsandbox

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/InfoDiveLabs/trinetra/internal/pluginrt"
)

// SpecEnv is the environment variable that carries the JSON-encoded Spec to the launcher child.
const SpecEnv = "TRINETRA_SANDBOX_SPEC"

// JailTokenPath is where the plugin finds its token inside the jail: a root-owned tmpfs path the plugin cannot replace.
const JailTokenPath = "/run/trinetra-token"

// Spec describes one jailed plugin launch.
type Spec struct {
	ID, BinPath, DataDir, RunDir, HostDir, TokenPath string
	// RootDir is an empty root-owned directory the launcher mounts the jail tmpfs on; LibDir is the plugin library root hidden from the jail.
	RootDir, LibDir          string
	UID, GID, SupGID         int
	Net, Listen, GPU, UserNS bool
	Limits                   pluginrt.Limits
	Env                      []string
	CgroupApplied            bool
	// RequireCgroup makes a cgroup that is present but cannot be configured fail the start; it is set for raised limits.
	RequireCgroup bool
	// RequireBindFilter makes a failure to attach the bind filter fail the start.
	RequireBindFilter bool
}

func decodeSpec() (Spec, error) {
	var s Spec
	raw := os.Getenv(SpecEnv)
	if raw == "" {
		return s, fmt.Errorf("pluginsandbox: %s is not set", SpecEnv)
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return s, fmt.Errorf("pluginsandbox: decode spec: %w", err)
	}
	return s, nil
}
