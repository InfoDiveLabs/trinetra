package plugin

import (
	"encoding/json"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type Trust string

const (
	TrustVerified   Trust = "verified"
	TrustUnverified Trust = "unverified"
	TrustFirstParty Trust = "first-party"
	TrustDev        Trust = "dev"
)

type State string

const (
	StateInstalled    State = "installed"
	StateEnabled      State = "enabled"
	StateFailed       State = "failed"
	StateRevoked      State = "revoked"
	StateIncompatible State = "incompatible"
)

const (
	RecordFileName = "record.json"
	ConfigFileName = "config.json"
	TokenFileName  = "token"
	AuditFileName  = "audit.jsonl"
	AuditKeep      = 3
)

// AuditMaxBytes is the size past which the audit log is rotated.
var AuditMaxBytes int64 = 8 << 20

type ConsentRecord struct {
	Time        int64                 `json:"time"`
	Actor       string                `json:"actor"`
	Via         string                `json:"via"` // cli | web | fleet:<masterNodeID>
	Version     string                `json:"version"`
	Permissions []manifest.Permission `json:"permissions"`
	Unverified  bool                  `json:"unverified,omitempty"`
	Nodes       []string              `json:"nodes,omitempty"`
	Scope       manifest.Scope        `json:"scope,omitzero"`
	// Digest carries the consent digest from a fleet master with the offer; it is not stored.
	Digest string `json:"digest,omitempty"`
}

type PendingUpdate struct {
	Version        string                `json:"version"`
	Manifest       manifest.Manifest     `json:"manifest"`
	PackageSHA256  string                `json:"package_sha256"`
	Trust          Trust                 `json:"trust"`
	NewPermissions []manifest.Permission `json:"new_permissions"`
	NewPlacements  []string              `json:"new_placements,omitempty"`
	// NewRequires and NewProvides are capabilities the update adds; RemovedProvides it drops, with the bound consumers in Affected.
	NewRequires     []string `json:"new_requires,omitempty"`
	NewProvides     []string `json:"new_provides,omitempty"`
	RemovedProvides []string `json:"removed_provides,omitempty"`
	Affected        []string `json:"affected,omitempty"`
	// Rebind lists consumers whose explicit binding the update ends: the contract or the provider's reads change.
	Rebind []string `json:"rebind,omitempty"`
}

type Installed struct {
	ID           string                `json:"id"`
	Version      string                `json:"version"`
	Trust        Trust                 `json:"trust"`
	Manifest     manifest.Manifest     `json:"manifest"`
	State        State                 `json:"state"`
	Reason       string                `json:"reason,omitempty"`
	Granted      []manifest.Permission `json:"granted,omitempty"`
	GrantedScope manifest.Scope        `json:"granted_scope,omitzero"`
	// GrantedPlacements are the core-screen placements consented to, in manifest.Placements form.
	GrantedPlacements []string        `json:"granted_placements,omitempty"`
	Consents          []ConsentRecord `json:"consents,omitempty"`
	Source            string          `json:"source"` // registry | file:<path> | url:<url> | fleet:<masterNodeID> | dev:<dir>
	PackageSHA256     string          `json:"package_sha256"`
	InstalledAt       int64           `json:"installed_at"`
	UpdatedAt         int64           `json:"updated_at"`
	Pending           *PendingUpdate  `json:"pending,omitempty"`
	SandboxUID        int             `json:"sandbox_uid,omitempty"`
}

type Health struct {
	Status         protocol.StatusReport `json:"status"`
	ReportedAt     int64                 `json:"reported_at,omitempty"`
	Connected      bool                  `json:"connected"`
	SeriesCount    int                   `json:"series_count"`
	SeriesRejected int64                 `json:"series_rejected"`
	LogsDropped    int64                 `json:"logs_dropped"`
	EventsDropped  int64                 `json:"events_dropped"`
	ServeErrors    int64                 `json:"serve_errors"`
	ServeRejected  int64                 `json:"serve_rejected"`
	RecentLogs     []protocol.LogEntry   `json:"recent_logs,omitempty"`
}

// Requirement states in RequirementStatus.State.
const (
	ReqBound            = "bound"
	ReqUnbound          = "unbound"
	ReqChoose           = "choose"
	ReqProviderDisabled = "provider-disabled"
	ReqTooOld           = "too-old"
)

// RequirementStatus is the binding state of one capability a plugin requires.
type RequirementStatus struct {
	Capability string `json:"capability"`
	Title      string `json:"title,omitempty"`
	Optional   bool   `json:"optional,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
	State      string `json:"state"`
}

// ProvideStatus describes one capability a plugin provides and who consumes it.
type ProvideStatus struct {
	Capability string   `json:"capability"`
	Title      string   `json:"title,omitempty"`
	Minor      int      `json:"minor"`
	Official   bool     `json:"official"`
	Compared   bool     `json:"compared,omitempty"` // a capability catalog was there to compare the contract with
	Consumers  []string `json:"consumers,omitempty"`
}

type Status struct {
	Installed
	Requires        []RequirementStatus `json:"requires,omitempty"`
	Provides        []ProvideStatus     `json:"provides,omitempty"`
	ConsentNotes    []string            `json:"consent_notes,omitempty"`
	Running         bool                `json:"running"`
	Restarts        int                 `json:"restarts"`
	Health          Health              `json:"health"`
	Isolation       string              `json:"isolation,omitempty"`
	Unisolated      bool                `json:"unisolated,omitempty"`
	UpdateAvailable string              `json:"update_available,omitempty"`
	RevokedReason   string              `json:"revoked_reason,omitempty"`
}

type AuditEntry struct {
	TS      int64  `json:"ts"`
	Actor   string `json:"actor"`
	Via     string `json:"via"`
	Action  string `json:"action"` // plugin.install|enable|consent|disable|remove|update|config|revoked|failed|push|bind|rebind|unbind
	Plugin  string `json:"plugin"`
	Version string `json:"version,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type RedactedConfig struct {
	Schema     *manifest.ConfigSchema     `json:"schema,omitempty"`
	Values     map[string]json.RawMessage `json:"values"`
	SecretsSet []string                   `json:"secrets_set,omitempty"`
	Revision   int64                      `json:"revision"`
}
