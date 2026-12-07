package rollout

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Rollout modes.
const (
	ModeOff    = "off"
	ModeManual = "manual"
	ModeAuto   = "auto"
)

// Duration is a time.Duration that marshals as a Go duration string.
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// MarshalJSON encodes the duration as a string such as "10m0s".
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// UnmarshalJSON decodes a duration string.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Settings are the fleet-wide rollout knobs, persisted with the rollout state.
type Settings struct {
	Mode          string   `json:"mode"`
	Window        Window   `json:"window"`
	CanaryTag     string   `json:"canary_tag"`
	CanaryCount   int      `json:"canary_count"`
	BatchSize     string   `json:"batch_size"`
	Soak          Duration `json:"soak"`
	CanarySoak    Duration `json:"canary_soak"`
	NodeTimeout   Duration `json:"node_timeout"`
	MaxFailures   int      `json:"max_failures"`
	IncludeMaster bool     `json:"include_master"`
}

// Limits are the lower bounds Validate enforces; a zero field takes its production value.
// Test builds lower them.
type Limits struct {
	MinSoak        time.Duration
	MinNodeTimeout time.Duration
}

const (
	defaultMinSoak        = time.Minute
	defaultMinNodeTimeout = 5 * time.Minute
)

// DefaultSettings returns the settings a fresh master starts with.
func DefaultSettings() Settings {
	return Settings{
		Mode:          ModeManual,
		CanaryTag:     "canary",
		CanaryCount:   1,
		BatchSize:     "25%",
		Soak:          Duration(10 * time.Minute),
		CanarySoak:    Duration(30 * time.Minute),
		NodeTimeout:   Duration(20 * time.Minute),
		IncludeMaster: true,
	}
}

var tagRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,31}$`)

// ValidTag reports whether s is an acceptable tag name.
func ValidTag(s string) bool { return tagRe.MatchString(s) }

// ParseBatchSize parses "N" (a node count) or "P%" (a percentage of the remaining nodes).
func ParseBatchSize(s string) (n int, percent bool, err error) {
	num, pct := strings.CutSuffix(s, "%")
	n, err = strconv.Atoi(num)
	if err != nil || n < 1 || (pct && n > 100) {
		return 0, false, fmt.Errorf("batch_size %q must be a count >= 1 or a percentage 1%%-100%%", s)
	}
	return n, pct, nil
}

// Validate checks every setting against its bounds.
func (s Settings) Validate(l Limits) error {
	if l.MinSoak <= 0 {
		l.MinSoak = defaultMinSoak
	}
	if l.MinNodeTimeout <= 0 {
		l.MinNodeTimeout = defaultMinNodeTimeout
	}
	switch s.Mode {
	case ModeOff, ModeManual, ModeAuto:
	default:
		return fmt.Errorf("mode %q must be off, manual or auto", s.Mode)
	}
	if err := s.Window.Validate(); err != nil {
		return fmt.Errorf("window: %w", err)
	}
	if !tagRe.MatchString(s.CanaryTag) {
		return fmt.Errorf("canary_tag %q is not a valid tag", s.CanaryTag)
	}
	if s.CanaryCount < 0 || s.CanaryCount > 10 {
		return fmt.Errorf("canary_count must be 0 to 10")
	}
	if _, _, err := ParseBatchSize(s.BatchSize); err != nil {
		return err
	}
	if s.Soak.D() < l.MinSoak {
		return fmt.Errorf("soak must be at least %s", l.MinSoak)
	}
	if s.CanarySoak.D() < s.Soak.D() {
		return fmt.Errorf("canary_soak must be at least soak")
	}
	if s.NodeTimeout.D() < l.MinNodeTimeout {
		return fmt.Errorf("node_timeout must be at least %s", l.MinNodeTimeout)
	}
	if s.MaxFailures < 0 || s.MaxFailures > 100 {
		return fmt.Errorf("max_failures must be 0 to 100")
	}
	return nil
}
