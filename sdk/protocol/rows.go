package protocol

import (
	"fmt"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

const (
	MaxHookRows    = 500
	MaxRowKey      = 200
	MaxRowCellText = 120
)

// RowRef is one core-table row a column slot is asked to fill.
type RowRef struct {
	Key    string `json:"key"`
	State  string `json:"state,omitempty"`
	Name   string `json:"name,omitempty"`
	Origin string `json:"origin,omitempty"`
}

// RowsRequest asks a plugin for one column slot's cells over a set of core rows.
type RowsRequest struct {
	Slot   manifest.Slot `json:"slot"`
	SlotID string        `json:"slot_id"`
	Node   string        `json:"node,omitempty"`
	Rows   []RowRef      `json:"rows"`
	Role   manifest.Role `json:"role"`
}

// RowsResult maps row keys to cells; a missing key renders as empty.
type RowsResult struct {
	Cells map[string]Cell `json:"cells"`
}

// ValidRowKey reports whether s is 1 to MaxRowKey bytes of printable ASCII with no leading, trailing or doubled space.
func ValidRowKey(s string) bool {
	if len(s) == 0 || len(s) > MaxRowKey || s[0] == ' ' || s[len(s)-1] == ' ' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e || (s[i] == ' ' && s[i-1] == ' ') {
			return false
		}
	}
	return true
}

// CheckRowsResult reports whether res is a valid answer to req.
func CheckRowsResult(req RowsRequest, res RowsResult) error {
	if len(res.Cells) > MaxHookRows {
		return fmt.Errorf("rows: %d cells, limit %d", len(res.Cells), MaxHookRows)
	}
	asked := make(map[string]bool, len(req.Rows))
	for _, r := range req.Rows {
		asked[r.Key] = true
	}
	for k, c := range res.Cells {
		if !asked[k] {
			return fmt.Errorf("rows: unrequested key %.40q", k)
		}
		if err := c.Valid(true); err != nil {
			return fmt.Errorf("rows: key %q: %w", k, err)
		}
	}
	return nil
}
