package fleet

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// Record kinds.
const (
	KindSamples   = "samples"
	KindDownEvent = "downevent"
	KindAlert     = "alert"
	KindErrors    = "errors"
)

// HTTP endpoints served by the master.
const (
	PathJoin     = "/fleet/v1/join"
	PathRenew    = "/fleet/v1/renew"
	PathIngest   = "/fleet/v1/ingest"
	PathBackfill = "/fleet/v1/backfill"
	PathLive     = "/fleet/v1/live"
	PathStream   = "/fleet/v1/stream"   // GET, master-to-child push
	PathRPC      = "/fleet/v1/rpc/"     // POST /fleet/v1/rpc/{id}
	PathRelease  = "/fleet/v1/release/" // GET {version}/{name}
	PathChannel  = "/fleet/v1/channel/" // GET {name}
)

// Frame types for fleet rollouts, master to child.
const (
	FrameUpdateOffer  = "update_offer"
	FrameUpdateCancel = "update_cancel"
)

// UpdateOfferData is the payload of a FrameUpdateOffer; the child ignores it once Expires
// (unix seconds) has passed.
type UpdateOfferData struct {
	RolloutID string `json:"rollout_id"`
	Version   string `json:"version"`
	Expires   int64  `json:"expires"`
}

// UpdateCancelData is the payload of a FrameUpdateCancel.
type UpdateCancelData struct {
	RolloutID string `json:"rollout_id"`
}

// UpdatePendingReport is a child's in-flight update.
type UpdatePendingReport struct {
	Version string `json:"version"`
	Phase   string `json:"phase,omitempty"`
	Origin  string `json:"origin,omitempty"`
}

// UpdateResultReport is a child's last finished update.
type UpdateResultReport struct {
	Version string `json:"version"`
	From    string `json:"from,omitempty"`
	Outcome string `json:"outcome"`
	Detail  string `json:"detail,omitempty"`
	At      int64  `json:"at"`
	Origin  string `json:"origin,omitempty"`
}

// OfferReport is a child's record of the last rollout offer it handled. State is one of
// accepted|declined|error|cancelled|done; Class one of
// verify|smoke|local|policy|busy|transport|cancelled.
type OfferReport struct {
	RolloutID string `json:"rollout_id"`
	Version   string `json:"version"`
	State     string `json:"state"`
	Class     string `json:"class,omitempty"`
	Error     string `json:"error,omitempty"`
	At        int64  `json:"at"`
}

// UpdateReport is a child's update posture, carried on every LiveUpdate.
type UpdateReport struct {
	Proto    int                  `json:"proto"`
	Arch     string               `json:"arch"`
	Channel  string               `json:"channel"`
	Accept   bool                 `json:"accept"`
	Running  string               `json:"running"`
	Floor    string               `json:"floor,omitempty"`
	Binaries []string             `json:"binaries,omitempty"`
	Pending  *UpdatePendingReport `json:"pending,omitempty"`
	Last     *UpdateResultReport  `json:"last,omitempty"`
	Bad      []string             `json:"bad,omitempty"`
	Offer    *OfferReport         `json:"offer,omitempty"`
}

// HeaderSentAt carries the child's send time (unix seconds) for skew tracking.
const HeaderSentAt = "X-SW-Sent-At"

// Batch limits.
const (
	MaxBatchRecords   = 5000
	MaxBatchBytes     = 1 << 20
	maxDecodedBatch   = 16 << 20
	maxDecodedRecords = 2 * MaxBatchRecords
)

// Frame is one push on the master-to-child stream (PathStream): the response body is
// application/x-ndjson, one JSON-encoded Frame per line, flushed as soon as it is written.
type Frame struct {
	Type string          `json:"type"` // lease|receipt|ack|unack|silences|managed_config|rpc|revoked|ping|update_offer|update_cancel|plugin_offer|plugin_remove|plugin_revoke
	Data json.RawMessage `json:"data,omitempty"`
}

// Record is one durable telemetry item. Seq is 0 for unsequenced backfill.
type Record struct {
	Seq  uint64          `json:"seq,omitempty"`
	Kind string          `json:"kind"`
	TS   int64           `json:"ts"`
	Data json.RawMessage `json:"data"`
}

// SamplesData is the payload of a KindSamples record: either raw values
// (Res "") or 1m rollups (Res "1m", only sent by gap repair).
type SamplesData struct {
	TS      int64                  `json:"ts"`
	Res     string                 `json:"res,omitempty"`
	Metrics map[string]float64     `json:"m,omitempty"`
	Rollups map[string]RollupPoint `json:"r,omitempty"`
}

// RollupPoint is one 1m bucket.
type RollupPoint struct {
	Min float64 `json:"min"`
	Avg float64 `json:"avg"`
	Max float64 `json:"max"`
}

// ErrBusy is returned by a Sink that cannot take a backfill now; the master answers 429.
var ErrBusy = errors.New("fleet: busy, retry later")

// ErrorsData is the payload of a KindErrors record: a child's journal records for the master.
type ErrorsData struct {
	Records []json.RawMessage `json:"records"`
	Dropped int               `json:"dropped,omitempty"`
}

// DownEventData is the JSON shape of trinetra.DownEvent.
type DownEventData struct {
	Type        string `json:"type"`
	Start       int64  `json:"start"`
	End         int64  `json:"end"`
	DurationSec int64  `json:"duration_sec"`
}

// OutboxStats describes a child's spool, reported on every live update.
type OutboxStats struct {
	Bytes           int64  `json:"bytes"`
	Unacked         uint64 `json:"unacked"`
	NextSeq         uint64 `json:"next_seq"`
	AckedSeq        uint64 `json:"acked_seq"`
	OldestUnackedTS int64  `json:"oldest_unacked_ts,omitempty"`
	Gaps            int    `json:"gaps,omitempty"`
}

// LiveUpdate is the latest-wins "now" view a child posts every fast tick.
type LiveUpdate struct {
	SentAt     int64           `json:"sent_at"`
	Version    string          `json:"version"`
	Snapshot   json.RawMessage `json:"snapshot"`
	AlertState json.RawMessage `json:"alert_state,omitempty"`
	HostInfo   json.RawMessage `json:"hostinfo,omitempty"`
	Outbox     OutboxStats     `json:"outbox"`
	// Managed reports this child's managed-config state: nil until the child has
	// received a "managed_config" frame, so an old master leaves it nil forever.
	Managed *ManagedReport `json:"managed,omitempty"`
	// Plugins reports plugin push progress on this child.
	Plugins []PluginReport `json:"plugins,omitempty"`
	// Update is this child's update posture: nil from builds that predate fleet rollouts.
	Update *UpdateReport `json:"update,omitempty"`
}

// ManagedReport is a child's managed-config state, carried on every LiveUpdate once it has
// received a "managed_config" frame.
type ManagedReport struct {
	Version int64             `json:"version"`
	Applied bool              `json:"applied"`
	Error   string            `json:"error,omitempty"`
	Values  map[string]string `json:"values,omitempty"`
}

// IngestResponse acknowledges everything up to AckedSeq as durable.
type IngestResponse struct {
	AckedSeq   uint64 `json:"acked_seq"`
	ServerTime int64  `json:"server_time"`
}

// JoinRequest is posted (without a client cert) to PathJoin.
type JoinRequest struct {
	Token      string          `json:"token"`
	CSR        string          `json:"csr"`
	Name       string          `json:"name"`
	Version    string          `json:"version"`
	HostInfo   json.RawMessage `json:"hostinfo,omitempty"`
	PrevNodeID string          `json:"prev_node_id,omitempty"`
	PrevSig    string          `json:"prev_sig,omitempty"`
}

// JoinResponse carries the new identity.
type JoinResponse struct {
	NodeID string `json:"node_id"`
	Name   string `json:"name"`
	Cert   string `json:"cert"`
	CA     string `json:"ca"`
}

// RenewRequest/RenewResponse rotate a child's key and cert over mTLS.
type RenewRequest struct {
	CSR string `json:"csr"`
}
type RenewResponse struct {
	Cert string `json:"cert"`
}

// EncodeBatch gzips recs as newline-delimited JSON.
func EncodeBatch(recs []Record) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	enc := json.NewEncoder(zw)
	for i := range recs {
		if err := enc.Encode(&recs[i]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// DecodeBatch reverses EncodeBatch with hard limits against oversized or hostile input.
func DecodeBatch(r io.Reader) ([]Record, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("fleet: batch not gzip: %w", err)
	}
	defer zr.Close()
	lr := &io.LimitedReader{R: zr, N: maxDecodedBatch + 1}
	sc := bufio.NewScanner(lr)
	sc.Buffer(make([]byte, 64<<10), maxDecodedBatch)
	var out []Record
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		if len(out) >= maxDecodedRecords {
			return nil, errors.New("fleet: batch has too many records")
		}
		var rec Record
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			return nil, fmt.Errorf("fleet: bad record: %w", err)
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("fleet: read batch: %w", err)
	}
	if lr.N <= 0 {
		return nil, errors.New("fleet: batch too large")
	}
	return out, nil
}
