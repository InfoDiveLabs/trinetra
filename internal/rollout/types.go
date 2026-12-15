package rollout

// Phase is a rollout's stage.
type Phase string

// Rollout phases. Aborted and Superseded are terminal.
const (
	PhaseWaiting    Phase = "waiting"
	PhaseMaster     Phase = "master"
	PhaseCanary     Phase = "canary"
	PhaseBatches    Phase = "batches"
	PhaseCatchup    Phase = "catchup"
	PhaseAborted    Phase = "aborted"
	PhaseSuperseded Phase = "superseded"
)

// Terminal reports whether the phase is final.
func (p Phase) Terminal() bool { return p == PhaseAborted || p == PhaseSuperseded }

// NodeState is one node's progress within a rollout.
type NodeState string

// Node states.
const (
	NodePending  NodeState = "pending"
	NodeOffered  NodeState = "offered"
	NodeApplying NodeState = "applying"
	NodeSoaking  NodeState = "soaking"
	NodeHealthy  NodeState = "healthy"
	NodeFailed   NodeState = "failed"
	NodeSkipped  NodeState = "skipped"
	NodeDeferred NodeState = "deferred"
)

// SkipReason says why a node is not part of a rollout.
type SkipReason string

// Skip reasons.
const (
	SkipNone        SkipReason = ""
	SkipUnsupported SkipReason = "unsupported"
	SkipRefuses     SkipReason = "refuses"
	SkipChannel     SkipReason = "channel"
	SkipHeld        SkipReason = "held"
	SkipBlocked     SkipReason = "blocked"
	SkipCurrent     SkipReason = "current"
	SkipBad         SkipReason = "bad"
	SkipRevoked     SkipReason = "revoked"
	SkipExcluded    SkipReason = "excluded"
)

// ErrorClass classifies a failed offer on the child.
type ErrorClass string

// Error classes.
const (
	ClassVerify    ErrorClass = "verify"
	ClassSmoke     ErrorClass = "smoke"
	ClassLocal     ErrorClass = "local"
	ClassPolicy    ErrorClass = "policy"
	ClassBusy      ErrorClass = "busy"
	ClassTransport ErrorClass = "transport"
	ClassCancelled ErrorClass = "cancelled"
)

// Offer states a child reports.
const (
	OfferAccepted  = "accepted"
	OfferDeclined  = "declined"
	OfferError     = "error"
	OfferCancelled = "cancelled"
	OfferDone      = "done"
)

// Link states of a node as the master tracks it.
const (
	LinkOnline  = "online"
	LinkLagging = "lagging"
	LinkStale   = "stale"
	LinkDown    = "down"
)

// NodeRecord is the persisted per-node state of an active rollout. Times are unix seconds.
type NodeRecord struct {
	State      NodeState  `json:"state"`
	Reason     string     `json:"reason,omitempty"`
	Skip       SkipReason `json:"skip,omitempty"`
	OfferedAt  int64      `json:"offered_at,omitempty"`
	ApplyingAt int64      `json:"applying_at,omitempty"`
	SoakSince  int64      `json:"soak_since,omitempty"`
	DoneAt     int64      `json:"done_at,omitempty"`
	Attempts   int        `json:"attempts,omitempty"`
	LastClass  ErrorClass `json:"last_class,omitempty"`
	RetryAt    int64      `json:"retry_at,omitempty"`
	// BaseAt is the child's last result time when the offer went out; only a newer result counts.
	BaseAt int64 `json:"base_at,omitempty"`
	// HandledOfferAt is the child's offer report already acted on.
	HandledOfferAt int64 `json:"handled_offer_at,omitempty"`
	// Retried marks a canary node an operator retried; it is offered even while paused for failure.
	Retried bool `json:"retried,omitempty"`
}

// SelfRecord is the master's own stage of a rollout.
type SelfRecord struct {
	State     NodeState  `json:"state"`
	Reason    string     `json:"reason,omitempty"`
	Skip      SkipReason `json:"skip,omitempty"`
	StartedAt int64      `json:"started_at,omitempty"`
	SoakSince int64      `json:"soak_since,omitempty"`
	DoneAt    int64      `json:"done_at,omitempty"`
	BaseAt    int64      `json:"base_at,omitempty"`
	Retried   bool       `json:"retried,omitempty"`
}

// SelfStage is the planner's decision about the master's own stage.
type SelfStage struct {
	Run    bool
	Reason SkipReason
}

// Rollout is the persisted state of one rollout.
type Rollout struct {
	ID          string                 `json:"id"`
	Version     string                 `json:"version"`
	Channel     string                 `json:"channel"`
	Auto        bool                   `json:"auto,omitempty"`
	CreatedBy   string                 `json:"created_by"`
	CreatedAt   int64                  `json:"created_at"`
	StartedAt   int64                  `json:"started_at,omitempty"`
	Phase       Phase                  `json:"phase"`
	Paused      bool                   `json:"paused,omitempty"`
	PauseReason string                 `json:"pause_reason,omitempty"`
	PausedBy    string                 `json:"paused_by,omitempty"`
	PausedAt    int64                  `json:"paused_at,omitempty"`
	Failures    int                    `json:"failures,omitempty"`
	Canary      []string               `json:"canary,omitempty"`
	Batches     [][]string             `json:"batches,omitempty"`
	Nodes       map[string]*NodeRecord `json:"nodes,omitempty"`
	Self        *SelfRecord            `json:"self,omitempty"`
}

// ReleaseInfo describes the release being rolled out.
type ReleaseInfo struct {
	Version        string
	Channel        string
	MinUpgradeFrom string
}

// ReleaseChoice is a release the auto trigger decided to roll out.
type ReleaseChoice struct {
	Version string
	Channel string
}

// Hold is why a node or tag is excluded from rollouts.
type Hold struct {
	Reason string `json:"reason,omitempty"`
	By     string `json:"by,omitempty"`
	At     int64  `json:"at,omitempty"`
}

// Holds maps a node id or "tag:<name>" to its hold.
type Holds map[string]Hold

// PendingReport is a child's in-flight update.
type PendingReport struct {
	Version string
	Phase   string
	Origin  string
}

// ResultReport is a child's last finished update.
type ResultReport struct {
	Version string
	From    string
	Outcome string
	Detail  string
	At      int64
	Origin  string
}

// OfferReport is a child's record of the last offer it received.
type OfferReport struct {
	RolloutID string
	Version   string
	State     string
	Class     ErrorClass
	Error     string
	At        int64
}

// NodeReport is a child's update posture as the planner sees it.
type NodeReport struct {
	Arch     string
	Channel  string
	Accept   bool
	Running  string
	Floor    string
	Binaries []string
	Pending  *PendingReport
	Last     *ResultReport
	Bad      []string
	Offer    *OfferReport
}

// NodeInput is everything the planner and machine know about one node.
type NodeInput struct {
	ID      string
	Name    string
	Tags    []string
	Link    string
	Report  *NodeReport
	Revoked bool
	Self    bool
}

// Inputs is a snapshot of the fleet handed to Step.
type Inputs struct {
	Nodes   []NodeInput
	Holds   Holds
	Pin     string
	Cached  bool
	Release ReleaseInfo
}

// ActionKind names a side effect the machine asks its caller to perform.
type ActionKind string

// Action kinds.
const (
	ActOffer       ActionKind = "offer"
	ActCancel      ActionKind = "cancel"
	ActApplySelf   ActionKind = "apply_self"
	ActEnsureCache ActionKind = "ensure_cached"
	ActAlert       ActionKind = "alert"
	ActRecover     ActionKind = "recover"
	ActAudit       ActionKind = "audit"
	ActNotify      ActionKind = "notify"
)

// Action is one requested side effect.
type Action struct {
	Kind      ActionKind
	NodeID    string
	RolloutID string
	Version   string
	Event     string
	Detail    string
}
