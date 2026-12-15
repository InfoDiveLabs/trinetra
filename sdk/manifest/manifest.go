package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/internal/semver"
)

const (
	ManifestSchema   = 1
	MaxManifestBytes = 256 << 10
)

var (
	IDPattern       = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	KeyPattern      = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	SlotIDPattern   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	MetricPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,95}$`)
	FileNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// Activation says when a plugin process should run.
type Activation string

const (
	ActivationAlways  Activation = "always"
	ActivationOnSlot  Activation = "on-slot"
	ActivationOnEvent Activation = "on-event"
)

// Role mirrors the web UI roles.
type Role string

const (
	RoleViewer    Role = "viewer"
	RoleResponder Role = "responder"
	RoleAdmin     Role = "admin"
)

// RoleRank orders roles: viewer 1, responder 2, admin 3, anything else 0.
func RoleRank(r Role) int {
	switch r {
	case RoleViewer:
		return 1
	case RoleResponder:
		return 2
	case RoleAdmin:
		return 3
	}
	return 0
}

// Manifest is plugin.json.
type Manifest struct {
	Schema      int          `json:"schema"`
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Version     string       `json:"version"`
	Publisher   string       `json:"publisher"`
	Description string       `json:"description"`
	License     string       `json:"license,omitempty"`
	Homepage    string       `json:"homepage,omitempty"`
	HostAPI     string       `json:"host_api"`
	MinTrinetra string       `json:"min_trinetra,omitempty"`
	Permissions []Permission `json:"permissions"`
	// PermissionReasons is consent text shown per permission and rendered into the README.
	PermissionReasons map[Permission]string `json:"permission_reasons,omitempty"`
	Binaries          []Binary              `json:"binaries"`
	ConfigSchema      *ConfigSchema         `json:"config_schema,omitempty"`
	Contributes       Contributes           `json:"contributes"`
	Activation        Activation            `json:"activation,omitempty"`
	// Provides lists capabilities as name@major; Contracts pins each one's contract hash and is filled by the registry tool.
	Provides  []string          `json:"provides,omitempty"`
	Requires  []Requirement     `json:"requires,omitempty"`
	Contracts map[string]string `json:"contracts,omitempty"`
	// LogFiles are the host log patterns logs.files covers; Resources is the request resources.raise covers.
	LogFiles  []string   `json:"log_files,omitempty"`
	Resources *Resources `json:"resources,omitempty"`
	// PermScopes is what the manifest asks within each permission.
	PermScopes map[Permission]PermScope `json:"scope,omitempty"`
}

// Binary is one per-platform executable in the package.
type Binary struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Contributes lists the UI and files a plugin adds.
type Contributes struct {
	Slots   []SlotDecl   `json:"slots,omitempty"`
	Actions []ActionDecl `json:"actions,omitempty"`
	Files   []FileDecl   `json:"files,omitempty"`
	// Channels lists alert channel kinds the plugin delivers to; they need alerts.deliver.
	Channels []ChannelDecl `json:"channels,omitempty"`
}

// ChannelDecl declares one alert channel kind the plugin can deliver to.
type ChannelDecl struct {
	Kind   string         `json:"kind"`
	Title  string         `json:"title"`
	Fields []ChannelField `json:"fields,omitempty"`
}

// ChannelField is one setting a channel kind asks for; Secret values are masked in the UI.
type ChannelField struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Secret      bool   `json:"secret,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
}

const (
	maxChannelsPerPlugin = 8
	maxFieldsPerChannel  = 8
)

// SlotDecl declares one slot the plugin fills.
type SlotDecl struct {
	Slot    Slot     `json:"slot"`
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	MinRole Role     `json:"min_role,omitempty"`
	Order   int      `json:"order,omitempty"`
	Section string   `json:"section,omitempty"`
	Icon    string   `json:"icon,omitempty"`
	Action  string   `json:"action,omitempty"`
	States  []string `json:"states,omitempty"`
	Align   string   `json:"align,omitempty"`
}

// ActionID is the action a row-action slot runs: Action, else the slot id.
func (d SlotDecl) ActionID() string {
	if d.Action != "" {
		return d.Action
	}
	return d.ID
}

// SortOrder is Order, with 0 meaning 500.
func (d SlotDecl) SortOrder() int {
	if d.Order == 0 {
		return 500
	}
	return d.Order
}

// ActionDecl declares one invocable action; role and permission are enforced from here, never from a widget.
type ActionDecl struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Confirm    string     `json:"confirm,omitempty"`
	MinRole    Role       `json:"min_role"`
	Permission Permission `json:"permission,omitempty"`
	Mutating   bool       `json:"mutating"`
	Verb       string     `json:"verb,omitempty"`
}

// FileDecl declares a downloadable file shipped at files/<Name> in the package.
type FileDecl struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	ContentType string `json:"content_type"`
}

// Decode strictly decodes plugin.json (unknown fields and trailing bytes rejected) and validates it.
func Decode(b []byte) (Manifest, error) {
	m, err := decodeStrict(b)
	if err != nil {
		return Manifest{}, err
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// DecodeSource is Decode for a plugin.json in source form: binaries must be empty, they are filled after the build.
func DecodeSource(b []byte) (Manifest, error) {
	m, err := decodeStrict(b)
	if err != nil {
		return Manifest{}, err
	}
	if len(m.Binaries) != 0 {
		return Manifest{}, errors.New("manifest: binaries must be empty in a source plugin.json")
	}
	if len(m.Contracts) != 0 {
		return Manifest{}, errors.New("manifest: contracts must be empty in a source plugin.json")
	}
	probe := m
	probe.Binaries = []Binary{{OS: "linux", Arch: "amd64", SHA256: strings.Repeat("0", 64), Size: 1}}
	if len(m.Provides) > 0 {
		probe.Contracts = map[string]string{}
		for _, p := range m.Provides {
			probe.Contracts[p] = strings.Repeat("0", 64)
		}
	}
	if err := probe.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func decodeStrict(b []byte) (Manifest, error) {
	var m Manifest
	if len(b) > MaxManifestBytes {
		return m, fmt.Errorf("manifest: larger than %d bytes", MaxManifestBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("manifest: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("manifest: trailing bytes after the JSON document")
	}
	return m, nil
}

func runesIn(s string, lo, hi int) bool {
	n := utf8.RuneCountInString(s)
	return n >= lo && n <= hi
}

// Validate checks every field rule.
func (m Manifest) Validate() error {
	if m.Schema != ManifestSchema {
		return fmt.Errorf("manifest: schema must be %d", ManifestSchema)
	}
	if !IDPattern.MatchString(m.ID) {
		return fmt.Errorf("manifest: id %q is invalid", m.ID)
	}
	if !runesIn(m.Name, 1, 64) {
		return errors.New("manifest: name must be 1-64 characters")
	}
	if _, err := semver.Parse(m.Version); err != nil {
		return fmt.Errorf("manifest: version: %w", err)
	}
	if !runesIn(m.Publisher, 1, 64) {
		return errors.New("manifest: publisher must be 1-64 characters")
	}
	if !runesIn(m.Description, 0, 280) {
		return errors.New("manifest: description must be at most 280 characters")
	}
	if m.Homepage != "" && !strings.HasPrefix(m.Homepage, "https://") {
		return errors.New("manifest: homepage must be an https:// URL")
	}
	if _, _, err := ParseHostAPI(m.HostAPI); err != nil {
		return fmt.Errorf("manifest: %w", err)
	}
	if m.MinTrinetra != "" {
		if _, err := semver.Parse(m.MinTrinetra); err != nil {
			return fmt.Errorf("manifest: min_trinetra: %w", err)
		}
	}
	seenPerm := map[Permission]bool{}
	for _, p := range m.Permissions {
		if reason, ok := RefusedPermissions[p]; ok {
			return fmt.Errorf("manifest: permissions: permission %q: %s", p, reason)
		}
		if !p.Known() {
			return fmt.Errorf("manifest: permissions: unknown permission %q", p)
		}
		if seenPerm[p] {
			return fmt.Errorf("manifest: permissions: duplicate %q", p)
		}
		seenPerm[p] = true
	}
	if err := m.validateBinaries(); err != nil {
		return err
	}
	switch m.Activation {
	case "", ActivationAlways, ActivationOnSlot, ActivationOnEvent:
	default:
		return fmt.Errorf("manifest: activation %q is invalid", m.Activation)
	}
	if m.ConfigSchema != nil {
		if err := m.ConfigSchema.Validate(); err != nil {
			return fmt.Errorf("manifest: config_schema: %w", err)
		}
	}
	if err := m.validateChannels(); err != nil {
		return err
	}
	if err := m.validateCaps(); err != nil {
		return err
	}
	if err := m.validateScope(); err != nil {
		return err
	}
	return m.validateContributes()
}

func (m Manifest) validateChannels() error {
	chs := m.Contributes.Channels
	if len(chs) == 0 {
		return nil
	}
	if !containsPerm(m.Permissions, PermAlertsDeliver) {
		return fmt.Errorf("manifest: channels need the %s permission", PermAlertsDeliver)
	}
	if len(chs) > maxChannelsPerPlugin {
		return fmt.Errorf("manifest: at most %d channels may be declared", maxChannelsPerPlugin)
	}
	kinds := map[string]bool{}
	for _, c := range chs {
		if !IDPattern.MatchString(c.Kind) {
			return fmt.Errorf("manifest: channel kind %q is invalid", c.Kind)
		}
		if kinds[c.Kind] {
			return fmt.Errorf("manifest: channel %q is declared twice", c.Kind)
		}
		kinds[c.Kind] = true
		if !runesIn(c.Title, 1, 64) {
			return fmt.Errorf("manifest: channel %q title must be 1-64 characters", c.Kind)
		}
		if len(c.Fields) > maxFieldsPerChannel {
			return fmt.Errorf("manifest: channel %q may have at most %d fields", c.Kind, maxFieldsPerChannel)
		}
		keys := map[string]bool{}
		for _, f := range c.Fields {
			if !KeyPattern.MatchString(f.Key) {
				return fmt.Errorf("manifest: channel %q field key %q is invalid", c.Kind, f.Key)
			}
			if keys[f.Key] {
				return fmt.Errorf("manifest: channel %q field %q is declared twice", c.Kind, f.Key)
			}
			keys[f.Key] = true
			if !runesIn(f.Title, 1, 64) {
				return fmt.Errorf("manifest: channel %q field %q title must be 1-64 characters", c.Kind, f.Key)
			}
			if !runesIn(f.Description, 0, 200) {
				return fmt.Errorf("manifest: channel %q field %q description must be at most 200 characters", c.Kind, f.Key)
			}
		}
	}
	return nil
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (m Manifest) validateBinaries() error {
	if len(m.Binaries) == 0 {
		return errors.New("manifest: binaries: at least one binary is required")
	}
	seen := map[string]bool{}
	for _, b := range m.Binaries {
		if b.OS != "linux" && b.OS != "darwin" {
			return fmt.Errorf("manifest: binaries: os %q is not supported", b.OS)
		}
		if b.Arch != "amd64" && b.Arch != "arm64" && b.Arch != "arm" {
			return fmt.Errorf("manifest: binaries: arch %q is not supported", b.Arch)
		}
		if !sha256Hex.MatchString(b.SHA256) {
			return fmt.Errorf("manifest: binaries: sha256 for %s/%s must be 64 lowercase hex characters", b.OS, b.Arch)
		}
		if b.Size <= 0 {
			return fmt.Errorf("manifest: binaries: size for %s/%s must be positive", b.OS, b.Arch)
		}
		k := b.OS + "/" + b.Arch
		if seen[k] {
			return fmt.Errorf("manifest: binaries: duplicate %s", k)
		}
		seen[k] = true
	}
	return nil
}

func validRole(r Role) bool { return RoleRank(r) > 0 }

func (m Manifest) validateContributes() error {
	actions := map[string]bool{}
	for _, a := range m.Contributes.Actions {
		if !SlotIDPattern.MatchString(a.ID) {
			return fmt.Errorf("manifest: action id %q is invalid", a.ID)
		}
		if actions[a.ID] {
			return fmt.Errorf("manifest: action %q is declared twice", a.ID)
		}
		actions[a.ID] = true
		if !runesIn(a.Label, 1, 40) {
			return fmt.Errorf("manifest: action %q label must be 1-40 characters", a.ID)
		}
		if !runesIn(a.Confirm, 0, 160) {
			return fmt.Errorf("manifest: action %q confirm text must be at most 160 characters", a.ID)
		}
		if !validRole(a.MinRole) {
			return fmt.Errorf("manifest: action %q min_role is invalid", a.ID)
		}
		if a.Permission != "" && !a.Permission.Known() {
			return fmt.Errorf("manifest: action %q permission %q is unknown", a.ID, a.Permission)
		}
		if err := m.validateActionVerb(a); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, s := range m.Contributes.Slots {
		known := false
		for _, v := range V1Slots {
			known = known || v == s.Slot
		}
		if !known {
			return fmt.Errorf("manifest: slot %q is unknown", s.Slot)
		}
		if !SlotIDPattern.MatchString(s.ID) {
			return fmt.Errorf("manifest: slot id %q is invalid", s.ID)
		}
		k := string(s.Slot) + "/" + s.ID
		if seen[k] {
			return fmt.Errorf("manifest: slot %s is declared twice", k)
		}
		seen[k] = true
		if !runesIn(s.Title, 1, 64) {
			return fmt.Errorf("manifest: slot %s title must be 1-64 characters", k)
		}
		if s.MinRole != "" && !validRole(s.MinRole) {
			return fmt.Errorf("manifest: slot %s min_role is invalid", k)
		}
		if s.Slot.HostRendered() && !m.hasSection(s.Slot) {
			return fmt.Errorf("manifest: slot %s needs config_schema properties in that section", k)
		}
		if err := m.validateSlotFields(s, k); err != nil {
			return err
		}
		if s.Slot.NeedsHostAPI15(s.Section) && !floorAtLeast(m.HostAPI, 1, 5) {
			return fmt.Errorf("manifest: slot %s needs host_api ^1.5; plugin declares %s", k, m.HostAPI)
		}
	}
	if floorAtLeast(m.HostAPI, 1, 5) {
		if err := m.validateSlotLimits(); err != nil {
			return err
		}
	}
	files := map[string]bool{}
	for _, f := range m.Contributes.Files {
		if !FileNamePattern.MatchString(f.Name) {
			return fmt.Errorf("manifest: file name %q is invalid", f.Name)
		}
		if files[f.Name] {
			return fmt.Errorf("manifest: file %q is declared twice", f.Name)
		}
		files[f.Name] = true
		if f.ContentType != "application/json" && f.ContentType != "text/plain" {
			return fmt.Errorf("manifest: file %q content_type %q is not allowed", f.Name, f.ContentType)
		}
	}
	return nil
}

func (m Manifest) hasSection(s Slot) bool {
	if m.ConfigSchema == nil {
		return false
	}
	for _, p := range m.ConfigSchema.Properties {
		if p.SectionOf() == s {
			return true
		}
	}
	return false
}

// BinaryFor returns the binary entry for goos/goarch.
func (m Manifest) BinaryFor(goos, goarch string) (Binary, bool) {
	for _, b := range m.Binaries {
		if b.OS == goos && b.Arch == goarch {
			return b, true
		}
	}
	return Binary{}, false
}

// SlotDecl returns the declaration for slot/id.
func (m Manifest) SlotDecl(slot Slot, id string) (SlotDecl, bool) {
	for _, s := range m.Contributes.Slots {
		if s.Slot == slot && s.ID == id {
			return s, true
		}
	}
	return SlotDecl{}, false
}

// ActionDecl returns the declaration for action id.
func (m Manifest) ActionDecl(id string) (ActionDecl, bool) {
	for _, a := range m.Contributes.Actions {
		if a.ID == id {
			return a, true
		}
	}
	return ActionDecl{}, false
}

// BinaryName is "trinetra-plugin-<id>".
func BinaryName(id string) string { return "trinetra-plugin-" + id }

// BinaryPath is "bin/<os>-<arch>/trinetra-plugin-<id>".
func BinaryPath(goos, goarch, id string) string {
	return "bin/" + goos + "-" + goarch + "/" + BinaryName(id)
}

// IdentityJSON is the manifest encoded without its binaries and contract hashes; a plugin binary prints it for `manifest`, and the registry compares it with the submitted plugin.json.
func (m Manifest) IdentityJSON() ([]byte, error) {
	m.Binaries = nil
	m.Contracts = nil
	return json.Marshal(m)
}

func (m Manifest) validateActionVerb(a ActionDecl) error {
	in := InfoOf(a.Permission)
	if !in.Ticketed() {
		if a.Verb != "" {
			return fmt.Errorf("manifest: action %q: verb needs a ticketed permission", a.ID)
		}
		return nil
	}
	switch {
	case a.MinRole != RoleAdmin:
		return fmt.Errorf("manifest: action %q needs min_role admin for %s", a.ID, a.Permission)
	case !a.Mutating:
		return fmt.Errorf("manifest: action %q needs mutating true for %s", a.ID, a.Permission)
	case len(in.Verbs) == 0 && a.Verb != "":
		return fmt.Errorf("manifest: action %q: %s has no verbs", a.ID, a.Permission)
	case len(in.Verbs) > 0 && !m.PermScopes[a.Permission].AllowsVerb(a.Verb):
		return fmt.Errorf("manifest: action %q needs a verb in the %s scope", a.ID, a.Permission)
	}
	return nil
}

var statePattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

const (
	maxSlotStates          = 8
	maxRowActionsPerObject = 8
	maxColumnsPerObject    = 2
	maxAlertSections       = 2
	maxDashboardStats      = 2
)

func (m Manifest) validateSlotFields(s SlotDecl, k string) error {
	if s.Order < 0 || s.Order > 999 {
		return fmt.Errorf("manifest: slot %s order must be 0-999", k)
	}
	nav, row, col := s.Slot == SlotNavPage, s.Slot.RowAction(), s.Slot.RowColumn()
	for _, f := range []struct {
		name, only string
		set, ok    bool
	}{
		{"section", "nav.page", s.Section != "", nav},
		{"icon", "nav.page", s.Icon != "", nav},
		{"action", "*.action", s.Action != "", row},
		{"states", "*.action", len(s.States) > 0, row},
		{"align", "*.column", s.Align != "", col},
	} {
		if f.set && !f.ok {
			return fmt.Errorf("manifest: slot %s: %s applies only to %s slots", k, f.name, f.only)
		}
	}
	switch s.Section {
	case "", "monitor", "settings", "plugins":
	default:
		return fmt.Errorf("manifest: slot %s section %q must be monitor, settings or plugins", k, s.Section)
	}
	if s.Icon != "" && !SlotIDPattern.MatchString(s.Icon) {
		return fmt.Errorf("manifest: slot %s icon %q must be a lowercase letter then up to 31 of a-z, 0-9 and -", k, s.Icon)
	}
	if len(s.States) > maxSlotStates {
		return fmt.Errorf("manifest: slot %s may list at most %d states", k, maxSlotStates)
	}
	for i, st := range s.States {
		if !statePattern.MatchString(st) {
			return fmt.Errorf("manifest: slot %s state %q must be 1-32 characters of a-z, 0-9 and -", k, st)
		}
		if slices.Contains(s.States[:i], st) {
			return fmt.Errorf("manifest: slot %s state %q is listed twice", k, st)
		}
	}
	switch s.Align {
	case "", "start", "end", "center":
	default:
		return fmt.Errorf("manifest: slot %s align %q must be start, end or center", k, s.Align)
	}
	if row {
		return m.validateRowAction(s, k)
	}
	return nil
}

func (m Manifest) validateRowAction(s SlotDecl, k string) error {
	a, ok := m.ActionDecl(s.ActionID())
	if !ok {
		return fmt.Errorf("manifest: slot %s names no declared action", k)
	}
	in := InfoOf(a.Permission)
	if a.Permission == "" || !in.Ticketed() {
		return nil
	}
	if s.Slot != SlotContainerAction {
		return fmt.Errorf("manifest: slot %s: ticketed action %q may be attached only to container.action", k, a.ID)
	}
	if floorAtLeast(m.HostAPI, 1, 5) && in.Targets != "containers" {
		return fmt.Errorf("manifest: slot %s: ticketed action %q must act on containers, not %s", k, a.ID, targetsOrNone(in.Targets))
	}
	return nil
}

func targetsOrNone(t string) string {
	if t == "" {
		return "no target"
	}
	return t
}

func (m Manifest) validateSlotLimits() error {
	actions, columns := map[string]int{}, map[string]int{}
	sections, stats := 0, 0
	for _, s := range m.Contributes.Slots {
		switch {
		case s.Slot.RowAction():
			actions[s.Slot.Object()]++
		case s.Slot.RowColumn():
			columns[s.Slot.Object()]++
		case s.Slot == SlotAlertSection:
			sections++
		case s.Slot == SlotDashboardStat:
			stats++
		}
	}
	for obj, n := range actions {
		if n > maxRowActionsPerObject {
			return fmt.Errorf("manifest: at most %d row-action slots per object; %s has %d", maxRowActionsPerObject, obj, n)
		}
	}
	for obj, n := range columns {
		if n > maxColumnsPerObject {
			return fmt.Errorf("manifest: at most %d column slots per object; %s has %d", maxColumnsPerObject, obj, n)
		}
	}
	if sections > maxAlertSections {
		return fmt.Errorf("manifest: at most %d alert.section slots", maxAlertSections)
	}
	if stats > maxDashboardStats {
		return fmt.Errorf("manifest: at most %d dashboard.stat slots", maxDashboardStats)
	}
	return nil
}
