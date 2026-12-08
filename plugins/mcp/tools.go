package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type toolDef struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
}

var readOnly = map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}

var noArgs = map[string]any{"type": "object", "additionalProperties": false}

func toolDefs() []toolDef {
	return []toolDef{
		{
			Name: "get_status", Title: "Host status",
			Description: "Current snapshot of this host: CPU, memory, swap, load, temperature, disks, network interfaces, processes and container counts.",
			InputSchema: noArgs, Annotations: readOnly,
		},
		{
			Name: "list_alerts", Title: "Active alerts",
			Description: "Alerts that are active on this host right now, with severity, kind, source and when they fired.",
			InputSchema: noArgs, Annotations: readOnly,
		},
		{
			Name: "query_series", Title: "Metric history",
			Description: "History of one stored metric as min, avg and max points. Defaults to the last hour at automatic resolution.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"metric": map[string]any{"type": "string", "description": "Metric name, for example cpu."},
					"from":   map[string]any{"type": []string{"integer", "string"}, "description": "Start as Unix seconds or an RFC 3339 time. Default: one hour before to."},
					"to":     map[string]any{"type": []string{"integer", "string"}, "description": "End as Unix seconds or an RFC 3339 time. Default: now."},
					"res":    map[string]any{"type": "string", "enum": []string{"auto", "raw", "1m"}, "description": "Resolution: raw samples, 1-minute rollups, or auto (default)."},
				},
				"required":             []string{"metric"},
				"additionalProperties": false,
			},
			Annotations: readOnly,
		},
		{
			Name: "list_nodes", Title: "Fleet nodes",
			Description: "Fleet roster with each node's state and headline numbers. On a host that is not a fleet master it lists this host alone.",
			InputSchema: noArgs, Annotations: readOnly,
		},
		{
			Name: "list_containers", Title: "Containers",
			Description: "Docker containers on this host with state, CPU and memory use.",
			InputSchema: noArgs, Annotations: readOnly,
		},
		{
			Name: "alert_history", Title: "Alert history",
			Description: "Past alerts on this host, newest first. Defaults to the most recent 100 across all time.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"from":  map[string]any{"type": []string{"integer", "string"}, "description": "Start as Unix seconds or an RFC 3339 time. Default: no lower bound."},
					"to":    map[string]any{"type": []string{"integer", "string"}, "description": "End as Unix seconds or an RFC 3339 time. Default: now."},
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": maxHistoryLimit, "description": "Most alerts to return. Default 100."},
				},
				"additionalProperties": false,
			},
			Annotations: readOnly,
		},
	}
}

func (s *server) callTool(params json.RawMessage) (map[string]any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "tools/call needs params.name"}
	}
	var out any
	var err error
	switch p.Name {
	case "get_status":
		out, err = s.src.Snapshot()
	case "list_alerts":
		out, err = s.src.ActiveAlerts()
	case "list_nodes":
		out, err = s.src.FleetNodes()
	case "list_containers":
		out, err = s.src.Containers()
	case "query_series":
		out, err = s.querySeries(p.Arguments)
	case "alert_history":
		out, err = s.alertHistory(p.Arguments)
	default:
		return nil, &rpcError{Code: codeInvalidParams, Message: "Unknown tool: " + p.Name}
	}
	if err != nil {
		return toolResult(err.Error(), true), nil
	}
	b, merr := json.Marshal(out)
	if merr != nil {
		return toolResult("could not encode result: "+merr.Error(), true), nil
	}
	if string(b) == "null" {
		b = []byte("[]")
	}
	return toolResult(string(b), false), nil
}

func (s *server) querySeries(raw json.RawMessage) (any, error) {
	var a struct {
		Metric string          `json:"metric"`
		From   json.RawMessage `json:"from"`
		To     json.RawMessage `json:"to"`
		Res    string          `json:"res"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, errors.New("invalid arguments: metric and res must be strings")
		}
	}
	if a.Metric == "" || len(a.Metric) > 128 {
		return nil, errors.New("metric is required (1 to 128 characters)")
	}
	res := 2
	switch a.Res {
	case "", "auto":
	case "raw":
		res = 0
	case "1m":
		res = 1
	default:
		return nil, fmt.Errorf("res must be auto, raw or 1m, got %q", a.Res)
	}
	now := time.Now().Unix()
	to, err := parseTime(a.To, now)
	if err != nil {
		return nil, fmt.Errorf("to: %w", err)
	}
	from, err := parseTime(a.From, to-3600)
	if err != nil {
		return nil, fmt.Errorf("from: %w", err)
	}
	if from > to {
		return nil, errors.New("from must not be after to")
	}
	return s.src.Series(a.Metric, from, to, res)
}

const (
	defaultHistoryLimit = 100
	maxHistoryLimit     = 1000
)

func (s *server) alertHistory(raw json.RawMessage) (any, error) {
	var a struct {
		From  json.RawMessage `json:"from"`
		To    json.RawMessage `json:"to"`
		Limit json.RawMessage `json:"limit"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, errors.New("invalid arguments: expected an object with from, to and limit")
		}
	}
	to, err := parseTime(a.To, 0)
	if err != nil {
		return nil, fmt.Errorf("to: %w", err)
	}
	from, err := parseTime(a.From, 0)
	if err != nil {
		return nil, fmt.Errorf("from: %w", err)
	}
	if to != 0 && from > to {
		return nil, errors.New("from must not be after to")
	}
	limit := defaultHistoryLimit
	if l := strings.TrimSpace(string(a.Limit)); l != "" && l != "null" {
		f, err := strconv.ParseFloat(l, 64)
		if err != nil || f != float64(int(f)) || f < 1 || f > maxHistoryLimit {
			return nil, fmt.Errorf("limit must be an integer from 1 to %d", maxHistoryLimit)
		}
		limit = int(f)
	}
	return s.src.AlertHistory(from, to, limit)
}

func parseTime(raw json.RawMessage, def int64) (int64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return def, nil
	}
	if s[0] == '"' {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, errors.New("not a valid string")
		}
		if t, err := time.Parse(time.RFC3339, str); err == nil {
			return t.Unix(), nil
		}
		s = str
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f != float64(int64(f)) || f < 0 {
		return 0, errors.New("must be Unix seconds or an RFC 3339 time")
	}
	return int64(f), nil
}

func toolResult(text string, isErr bool) map[string]any {
	const note = "\n[truncated: output exceeded the response limit; narrow the query]"
	budget := maxResponse - 8192
	if enc, _ := json.Marshal(text); len(enc) > budget {
		keep := len(text) * budget / len(enc)
		for {
			cut := truncateUTF8(text, keep) + note
			if enc, _ = json.Marshal(cut); len(enc) <= budget {
				text = cut
				break
			}
			keep = keep * 9 / 10
		}
	}
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isErr}
}
