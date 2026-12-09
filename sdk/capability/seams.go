package capability

import (
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

// Bound is a consumer's resolved provider for one capability.
type Bound struct {
	Provider        string
	Contract        Contract
	Official        bool
	Explicit        bool
	ProviderGranted []manifest.Permission
}

// Resolver finds the provider bound to a consumer's requirement.
type Resolver interface {
	Resolve(consumer, ref string) (Bound, error)
}

// Catalog is the cached view of the registry's capability catalog.
type Catalog interface {
	Contract(key string, minor int) (c Contract, hash string, ok bool)
	DefaultProvider(key string) (id string, verified, ok bool)
	Providers(key string) []string
}
