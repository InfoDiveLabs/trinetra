package plugin

import (
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// RowHooksRequest asks which plugin actions and columns apply to rows of one core table.
type RowHooksRequest struct {
	Node   string            `json:"node,omitempty"`
	Object string            `json:"object"` // container | service | process | node | alert | error
	Rows   []protocol.RowRef `json:"rows"`
	Role   manifest.Role     `json:"role"`
	// Part limits the answer to PartActions or PartColumns; "" asks for both.
	Part string `json:"part,omitempty"`
	// PluginID, with PartColumns, limits the answer to that plugin's columns.
	PluginID string `json:"plugin_id,omitempty"`
}

// Parts of a RowHooksResult a request can ask for alone.
const (
	PartActions = "actions"
	PartColumns = "columns"
)

// RowAction is one button a plugin adds to a row.
type RowAction struct {
	PluginID   string `json:"plugin_id"`
	PluginName string `json:"plugin_name"`
	SlotID     string `json:"slot_id"`
	ActionID   string `json:"action_id"`
	Label      string `json:"label"`
	Mutating   bool   `json:"mutating,omitempty"`
	Ticketed   bool   `json:"ticketed,omitempty"`
}

// RowColumn is one plugin column and its cells by row key.
type RowColumn struct {
	PluginID   string                   `json:"plugin_id"`
	PluginName string                   `json:"plugin_name"`
	SlotID     string                   `json:"slot_id"`
	Title      string                   `json:"title"`
	Align      string                   `json:"align,omitempty"`
	Cells      map[string]protocol.Cell `json:"cells,omitempty"`
	Failing    bool                     `json:"failing,omitempty"`
}

// RowHooksResult is what plugins add to the rows: Actions by row key, then Columns.
type RowHooksResult struct {
	Actions map[string][]RowAction `json:"actions,omitempty"`
	Columns []RowColumn            `json:"columns,omitempty"`
}

// StatTile is one plugin tile in the dashboard's stat row.
type StatTile struct {
	PluginID   string              `json:"plugin_id"`
	PluginName string              `json:"plugin_name"`
	SlotID     string              `json:"slot_id"`
	Title      string              `json:"title"`
	Stat       protocol.StatWidget `json:"stat"`
}

// StatTilesRequest asks for the dashboard stat tiles a node's plugins offer to a role.
type StatTilesRequest struct {
	Node string        `json:"node,omitempty"`
	Role manifest.Role `json:"role"`
}
