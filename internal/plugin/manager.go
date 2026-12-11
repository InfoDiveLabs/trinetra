package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type InstallRequest struct {
	Ref             string         `json:"ref"` // id[@version] | /abs/path.tar.gz | https://...
	Actor           string         `json:"actor"`
	Via             string         `json:"via"`
	ExpectSHA256    string         `json:"expect_sha256,omitempty"`
	Consent         *ConsentRecord `json:"consent,omitempty"`
	RequireVerified bool           `json:"require_verified,omitempty"`
	// TypedID is the plugin id the admin typed to confirm Consent for an unverified plugin with a high or critical permission.
	TypedID string `json:"typed_id,omitempty"`
}

type InstallResult struct {
	ID             string                `json:"id"`
	Version        string                `json:"version"`
	Trust          Trust                 `json:"trust"`
	Permissions    []manifest.Permission `json:"permissions"`
	NewPermissions []manifest.Permission `json:"new_permissions,omitempty"`
	NewPlacements  []string              `json:"new_placements,omitempty"`
	Enabled        bool                  `json:"enabled"`
	Updated        bool                  `json:"updated"`
	Pending        bool                  `json:"pending,omitempty"` // an update is staged awaiting consent
}

type EnableRequest struct {
	ID               string                `json:"id"`
	Actor            string                `json:"actor"`
	Via              string                `json:"via"`
	Accepted         []manifest.Permission `json:"accepted"`
	AcknowledgedRisk bool                  `json:"acknowledged_risk"`
	Pending          bool                  `json:"pending,omitempty"` // consent applies to the staged update
	// ConsentDigest is plugin.ConsentDigest of the manifest the user was shown; it is required when that manifest has scope details.
	ConsentDigest string `json:"consent_digest,omitempty"`
	// Targets are the admin-picked targets per permission.
	Targets map[manifest.Permission][]string `json:"targets,omitempty"`
	// TypedID is the plugin id the admin typed to confirm an unverified plugin with a high or critical permission.
	TypedID string `json:"typed_id,omitempty"`
}

// SetTargetsRequest replaces the admin-picked targets of granted permissions.
type SetTargetsRequest struct {
	ID      string                           `json:"id"`
	Targets map[manifest.Permission][]string `json:"targets"`
	Actor   string                           `json:"actor"`
	Via     string                           `json:"via"`
}

type UpdateRequest struct {
	ID    string `json:"id"` // "" = all
	Actor string `json:"actor"`
	Via   string `json:"via"`
}

type UpdateResult struct {
	ID              string                `json:"id"`
	From            string                `json:"from"`
	To              string                `json:"to"`
	NeedsConsent    []manifest.Permission `json:"needs_consent,omitempty"`
	NeedsPlacements []string              `json:"needs_placements,omitempty"`
	Pending         bool                  `json:"pending,omitempty"`      // an update is staged awaiting consent
	NeedsEnable     bool                  `json:"needs_enable,omitempty"` // updated, but the plugin was not enabled, so it is not running
	Error           string                `json:"error,omitempty"`
}

type SetConfigRequest struct {
	ID     string            `json:"id"`
	Values map[string]string `json:"values"` // string form; array = newline-joined; empty secret = keep
	Unset  []string          `json:"unset,omitempty"`
	Actor  string            `json:"actor"`
	Via    string            `json:"via"`
}

// BindRequest binds Consumer's requirement for Capability (name@major) to Provider.
type BindRequest struct {
	Consumer   string `json:"consumer"`
	Capability string `json:"capability"`
	Provider   string `json:"provider"`
	Actor      string `json:"actor"`
	Via        string `json:"via"`
}

// PlanStep is one package an install brings: a provider the plugin needs, or the plugin itself.
type PlanStep struct {
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Version     string                `json:"version"`
	Trust       Trust                 `json:"trust"`
	Permissions []manifest.Permission `json:"permissions"`
	Provides    []string              `json:"provides,omitempty"`
	For         string                `json:"for,omitempty"` // the plugin this step was added for
	Installed   bool                  `json:"installed,omitempty"`
	SHA256      string                `json:"sha256"`               // the package the plan was made from; installs pin it
	Details     []string              `json:"details,omitempty"`    // scope details the consent screen shows
	Placements  []string              `json:"placements,omitempty"` // PlacementLabels of the step's manifest
	// ConsentDigest is the digest of the permissions and scope the step asks for.
	ConsentDigest string `json:"consent_digest,omitempty"`
}

// DepsDigest is a digest over steps (id, version, package sha256 and consent digest), independent of their order.
func DepsDigest(steps []PlanStep) string {
	lines := make([]string, len(steps))
	for i, s := range steps {
		lines[i] = strings.Join([]string{s.ID, s.Version, s.SHA256, s.ConsentDigest}, "\x00")
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// InstallPlan lists what installing a plugin installs, providers first and the requested plugin last.
type InstallPlan struct {
	Steps []PlanStep `json:"steps"`
	Notes []string   `json:"notes,omitempty"`
	// Choices are the unbound requirements a user must pick a provider for after installing.
	Choices []PlanChoice `json:"choices,omitempty"`
}

// PlanChoice is a requirement of Consumer that an installed community Provider could serve; Default is the verified provider to install instead, if any.
type PlanChoice struct {
	Consumer   string `json:"consumer"`
	Capability string `json:"capability"`
	Provider   string `json:"provider"`
	Default    string `json:"default,omitempty"`
}

type PackageInfo struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Trust   Trust  `json:"trust"`
}

type DevRequest struct {
	Dir      string                           `json:"dir"`
	Actor    string                           `json:"actor"`
	Accepted []manifest.Permission            `json:"accepted,omitempty"`
	Targets  map[manifest.Permission][]string `json:"targets,omitempty"`
}

type DevSession struct {
	ID           string `json:"id"`
	Token        string `json:"token"`
	HostSocket   string `json:"host_socket"`
	PluginSocket string `json:"plugin_socket"`
}

type UIRequest struct {
	PluginID string               `json:"plugin_id"`
	Node     string               `json:"node,omitempty"`
	Request  protocol.SlotRequest `json:"request"`
}

// ActionRefusalRequest names an action and the container it would act on.
type ActionRefusalRequest struct {
	PluginID  string            `json:"plugin_id"`
	Node      string            `json:"node,omitempty"`
	Action    string            `json:"action"`
	Container string            `json:"container,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
}

// ActionRefusalResult is why the host would refuse the action as protected; an empty Reason means it would not.
type ActionRefusalResult struct {
	Reason       string `json:"reason,omitempty"`
	NeverStarted bool   `json:"never_started,omitempty"`
}

type SlotOffer struct {
	PluginID   string        `json:"plugin_id"`
	PluginName string        `json:"plugin_name"`
	Slot       manifest.Slot `json:"slot"`
	SlotID     string        `json:"slot_id"`
	Title      string        `json:"title"`
	MinRole    manifest.Role `json:"min_role"`
	Order      int           `json:"order,omitempty"`
	Section    string        `json:"section,omitempty"`
	Icon       string        `json:"icon,omitempty"`
}

type CatalogEntry struct {
	ID              string                `json:"id"`
	Name            string                `json:"name"`
	Publisher       string                `json:"publisher"`
	Description     string                `json:"description"`
	Homepage        string                `json:"homepage,omitempty"`
	Latest          string                `json:"latest"`
	Permissions     []manifest.Permission `json:"permissions"`
	Installed       string                `json:"installed,omitempty"`
	UpdateAvailable bool                  `json:"update_available,omitempty"`
	Revoked         string                `json:"revoked,omitempty"`
}

type Catalog struct {
	Serial  int64          `json:"serial"`
	Fetched int64          `json:"fetched"`
	Expires int64          `json:"expires"`
	Stale   bool           `json:"stale"`
	Error   string         `json:"error,omitempty"`
	Entries []CatalogEntry `json:"entries"`
}

type PackageRef struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

type Revocation struct {
	ID       string   `json:"id"`
	Versions []string `json:"versions,omitempty"` // empty = every version
	Reason   string   `json:"reason"`
}

type PushRequest struct {
	ID               string                           `json:"id"`
	Nodes            []string                         `json:"nodes,omitempty"`
	Tag              string                           `json:"tag,omitempty"`
	Actor            string                           `json:"actor"`
	Via              string                           `json:"via"`
	Remove           bool                             `json:"remove,omitempty"`
	AcknowledgedRisk bool                             `json:"acknowledged_risk,omitempty"`
	Accepted         []manifest.Permission            `json:"accepted,omitempty"`
	Targets          map[manifest.Permission][]string `json:"targets,omitempty"`
	TypedID          string                           `json:"typed_id,omitempty"`
	// Preview returns the providers the push would also install, and sends nothing; DepsDigest is the digest the preview returned, sent back to confirm exactly those providers.
	Preview    bool   `json:"preview,omitempty"`
	DepsDigest string `json:"deps_digest,omitempty"`
}

type NodeState struct {
	Node     string `json:"node"`
	NodeName string `json:"node_name"`
	Version  string `json:"version,omitempty"`
	State    State  `json:"state,omitempty"`
	Phase    string `json:"phase"` // offered | downloading | installed | enabled | failed | removed
	Received int64  `json:"received,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Error    string `json:"error,omitempty"`
}

type PushResult struct {
	Targets []NodeState `json:"targets"`
	// Deps are the providers installed on each node ahead of the plugin.
	Deps       []PlanStep `json:"deps,omitempty"`
	DepsDigest string     `json:"deps_digest,omitempty"`
}

// Lifecycle is install/consent/config management (runtime track).
type Lifecycle interface {
	List() ([]Status, error)
	Get(id string) (Status, error)
	Install(InstallRequest) (InstallResult, error)
	Enable(EnableRequest) error
	SetTargets(SetTargetsRequest) error
	Disable(id, actor, via string) error
	Remove(id, actor, via string) error
	Update(UpdateRequest) ([]UpdateResult, error)
	SetConfig(SetConfigRequest) error
	Config(id string) (RedactedConfig, error)
	File(id, name string) (manifest.FileDecl, []byte, error)
	PackageFile(id string) (PackageInfo, error)
	DevAttach(DevRequest) (DevSession, error)
	DevDetach(id string) error
	Bind(BindRequest) error
	// Plan resolves what installing ref installs, providers before the plugin itself.
	Plan(ref string) (InstallPlan, error)
	// RemoveForce removes id after disabling the consumers that depend on it, and returns their ids.
	RemoveForce(id, actor, via string) (disabled []string, err error)
}

// UI renders slots and runs actions on this node (hostapi track).
type UI interface {
	Slots(slot manifest.Slot) ([]SlotOffer, error)
	RenderSlot(UIRequest) (protocol.RenderResult, error)
	InvokeAction(protocol.UIActionRequest) (protocol.ActionResult, error)
	ActionRefusal(ActionRefusalRequest) (ActionRefusalResult, error)
	RowHooks(RowHooksRequest) (RowHooksResult, error)
	StatTiles(role manifest.Role) ([]StatTile, error)
}

// CatalogSource reads the signed registry index (registry track).
type CatalogSource interface {
	Catalog(refresh bool) (Catalog, error)
}

// FleetOps pushes plugins to children and relays child UI (fleet track).
type FleetOps interface {
	Push(PushRequest) (PushResult, error)
	NodeStates(id string) ([]NodeState, error)
	RelaySlots(node string, slot manifest.Slot) ([]SlotOffer, error)
	RelayRender(UIRequest) (protocol.RenderResult, error)
	RelayAction(protocol.UIActionRequest) (protocol.ActionResult, error)
	RelayRefusal(ActionRefusalRequest) (ActionRefusalResult, error)
	RelayRowHooks(RowHooksRequest) (RowHooksResult, error)
	RelayStatTiles(StatTilesRequest) ([]StatTile, error)
}

// Manager is the Plugins.* management surface.
type Manager interface {
	Lifecycle
	CatalogSource
	Slots(node string, slot manifest.Slot) ([]SlotOffer, error)
	RenderSlot(UIRequest) (protocol.RenderResult, error)
	InvokeAction(protocol.UIActionRequest) (protocol.ActionResult, error)
	ActionRefusal(ActionRefusalRequest) (ActionRefusalResult, error)
	RowHooks(RowHooksRequest) (RowHooksResult, error)
	StatTiles(node string, role manifest.Role) ([]StatTile, error)
	Push(PushRequest) (PushResult, error)
	NodeStates(id string) ([]NodeState, error)
}

// ManagerProvider is implemented by a core.API that serves Plugins.*.
type ManagerProvider interface {
	Plugins() Manager
}

// Registry verifies registry signatures and resolves catalog packages (registry track).
type Registry interface {
	VerifyManifest(manifest []byte, sigs ManifestSigs) error
	Resolve(id, version, goos, goarch string) (PackageRef, error)
	Latest(id string) (version string, ok bool)
	Revocation(id, version string) (reason string, revoked bool)
	OnRevoke(func([]Revocation))
	CatalogSource
}

// Inventory is the runtime's read view of installed plugins.
type Inventory interface {
	Get(id string) (Installed, bool)
	Enabled() []Installed
	ConfigValues(id string) (protocol.ConfigResponse, error)
	Endpoint(id string) (socket, token string, ok bool)
}

// HostRegistry lets the runtime admit plugins to the host API (hostapi track).
type HostRegistry interface {
	Register(id string, granted []manifest.Permission, dev bool) (token string, err error)
	Unregister(id string)
	NotifyConfig(id string, cfg protocol.ConfigResponse)
	ValidateConfig(id string, values map[string]json.RawMessage) (manifest.FieldErrors, error)
	Health(id string) Health
	ResolveAll(id, reason string)
	HostSocket() string
	// ResetHello forgets id's completed hello and open streams; the supervisor calls it before every spawn.
	ResetHello(id string)
	// HelloRefusal returns the last identity or compatibility refusal of id's hello, or nil.
	HelloRefusal(id string) error
}

// ErrScopeRestart marks a target change that was saved but whose plugin restart failed.
var ErrScopeRestart = errors.New("targets saved, but the restart for the new scope failed")

// ScopeRestartError is a saved target change whose plugin could not be restarted.
type ScopeRestartError struct {
	ID  string
	Err error
}

func (e *ScopeRestartError) Error() string {
	return fmt.Sprintf("plugin %s: %v", e.ID, ErrScopeRestart) + ": " + e.Err.Error()
}

func (e *ScopeRestartError) Unwrap() error { return e.Err }

func (e *ScopeRestartError) Is(target error) bool { return target == ErrScopeRestart }
