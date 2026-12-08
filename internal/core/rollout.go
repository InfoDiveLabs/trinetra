package core

import (
	"context"
	"errors"
)

// ErrRolloutUnsupported is returned when the daemon's fleet API has no staged-rollout support.
var ErrRolloutUnsupported = errors.New("this daemon does not support fleet rollouts")

// RolloutWindow is the recurring period in which new rollout offers may start. The zero
// value is always open.
type RolloutWindow struct {
	Weekdays []int  `json:"weekdays,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	TZ       string `json:"tz,omitempty"`
}

// RolloutSettings are the fleet-wide rollout knobs. Durations are whole seconds.
type RolloutSettings struct {
	Mode           string        `json:"mode"`
	Window         RolloutWindow `json:"window"`
	CanaryTag      string        `json:"canary_tag"`
	CanaryCount    int           `json:"canary_count"`
	BatchSize      string        `json:"batch_size"`
	SoakSec        int64         `json:"soak_sec"`
	CanarySoakSec  int64         `json:"canary_soak_sec"`
	NodeTimeoutSec int64         `json:"node_timeout_sec"`
	MaxFailures    int           `json:"max_failures"`
	IncludeMaster  bool          `json:"include_master"`
}

// RolloutSpec asks for a rollout. An empty Version means the newest released version;
// Channel may be empty when a channel pointer names the version.
type RolloutSpec struct {
	Version string `json:"version,omitempty"`
	Channel string `json:"channel,omitempty"`
}

// RolloutHoldView is one hold on a node id or "tag:<name>".
type RolloutHoldView struct {
	Target string `json:"target"`
	Reason string `json:"reason,omitempty"`
	By     string `json:"by,omitempty"`
	At     int64  `json:"at,omitempty"`
}

// RolloutChannelView is the master's last look at a release channel.
type RolloutChannelView struct {
	Channel   string `json:"channel"`
	Version   string `json:"version,omitempty"`
	Issued    int64  `json:"issued,omitempty"`
	CheckedAt int64  `json:"checked_at,omitempty"`
	Error     string `json:"error,omitempty"`
	Cached    bool   `json:"cached,omitempty"`
}

// RolloutNodeView is one node's update posture and its part in the active rollout.
type RolloutNodeView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Tags      []string `json:"tags,omitempty"`
	Self      bool     `json:"self,omitempty"`
	Link      string   `json:"link,omitempty"`
	Arch      string   `json:"arch,omitempty"`
	Channel   string   `json:"channel,omitempty"`
	Accept    bool     `json:"accept"`
	Running   string   `json:"running,omitempty"`
	Reported  bool     `json:"reported"`
	Held      bool     `json:"held,omitempty"`
	Group     string   `json:"group,omitempty"`
	State     string   `json:"state,omitempty"`
	Skip      string   `json:"skip,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Attempts  int      `json:"attempts,omitempty"`
	OfferedAt int64    `json:"offered_at,omitempty"`
	DoneAt    int64    `json:"done_at,omitempty"`
}

// RolloutView is the active rollout.
type RolloutView struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	Channel     string `json:"channel"`
	Auto        bool   `json:"auto,omitempty"`
	CreatedBy   string `json:"created_by,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	StartedAt   int64  `json:"started_at,omitempty"`
	Phase       string `json:"phase"`
	Paused      bool   `json:"paused,omitempty"`
	PauseReason string `json:"pause_reason,omitempty"`
	PausedBy    string `json:"paused_by,omitempty"`
	PausedAt    int64  `json:"paused_at,omitempty"`
	Failures    int    `json:"failures,omitempty"`
	Healthy     int    `json:"healthy"`
	Total       int    `json:"total"`
	Cached      bool   `json:"cached"`
	// ResumeBlocked is why Resume would be refused; empty when it is allowed.
	ResumeBlocked string `json:"resume_blocked,omitempty"`
}

// RolloutHistoryView is a finished rollout.
type RolloutHistoryView struct {
	ID         string `json:"id"`
	Version    string `json:"version"`
	Channel    string `json:"channel"`
	Outcome    string `json:"outcome"`
	CreatedBy  string `json:"created_by,omitempty"`
	CreatedAt  int64  `json:"created_at"`
	FinishedAt int64  `json:"finished_at"`
	Healthy    int    `json:"healthy"`
	Failed     int    `json:"failed"`
	Skipped    int    `json:"skipped"`
}

// FleetUpdatesView is everything the Updates page and `fleet rollout status` show.
type FleetUpdatesView struct {
	Settings    RolloutSettings      `json:"settings"`
	Pin         string               `json:"pin,omitempty"`
	Holds       []RolloutHoldView    `json:"holds,omitempty"`
	Channels    []RolloutChannelView `json:"channels,omitempty"`
	Available   string               `json:"available,omitempty"`
	AvailableCh string               `json:"available_channel,omitempty"`
	WindowOpen  bool                 `json:"window_open"`
	NextOpen    int64                `json:"next_open,omitempty"`
	Active      *RolloutView         `json:"active,omitempty"`
	History     []RolloutHistoryView `json:"history,omitempty"`
	Nodes       []RolloutNodeView    `json:"nodes,omitempty"`
	Error       string               `json:"error,omitempty"`
}

// RolloutAPI is the optional staged-rollout surface of a FleetAPI. Consumers type-assert
// for it; every method returns ErrNotMaster on a node that is not the fleet master.
type RolloutAPI interface {
	Rollouts() (FleetUpdatesView, error)
	CheckReleases(ctx context.Context, actor string) (FleetUpdatesView, error)
	StartRollout(spec RolloutSpec, actor string) (RolloutView, error)
	PauseRollout(reason, actor string) error
	ResumeRollout(actor string) error
	AbortRollout(actor string) error
	RetryRolloutNode(nodeID, actor string) error
	SetRolloutSettings(s RolloutSettings, actor string) error
	// PinRelease caps rollouts at version; "" removes the pin.
	PinRelease(version, actor string) error
	// HoldNode holds or releases a node id or "tag:<name>" from rollouts.
	HoldNode(target, reason, actor string, hold bool) error
	ImportRelease(bundleDir, actor string) (string, error)
}
