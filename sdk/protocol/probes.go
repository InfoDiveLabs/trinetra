package protocol

import "github.com/InfoDiveLabs/trinetra/sdk/manifest"

// ProbePerm maps a probe name to the permission that unlocks it.
var ProbePerm = map[string]manifest.Permission{
	"docker.df": manifest.PermDockerRead,
}
