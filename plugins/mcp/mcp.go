package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

const (
	revModern  = "2026-07-28"
	latestInit = "2025-11-25"

	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
	codeBusy           = -32001
	codeHeaderMismatch = -32020
	codeUnsupportedVer = -32022
)

var (
	legacyVersions    = []string{"2025-11-25", "2025-06-18", "2025-03-26"}
	supportedVersions = append([]string{revModern}, legacyVersions...)
)

type source interface {
	Snapshot() (pluginsdk.DashboardView, error)
	FleetNodes() ([]pluginsdk.NodeSummary, error)
	ActiveAlerts() ([]pluginsdk.AlertRecord, error)
	AlertHistory(from, to int64, limit int) ([]pluginsdk.AlertRecord, error)
	Containers() ([]pluginsdk.ContainerView, error)
	Series(metric string, from, to int64, res int) ([]pluginsdk.SeriesPoint, error)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   json.RawMessage `json:"error"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return e.Message }

func supported(v string) bool {
	for _, s := range supportedVersions {
		if s == v {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func writeError(w http.ResponseWriter, status int, id json.RawMessage, e *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	b, _ := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   *rpcError       `json:"error"`
	}{"2.0", id, e})
	writeJSON(w, status, b)
}

func validID(id json.RawMessage) bool {
	if len(id) == 0 {
		return false
	}
	switch c := id[0]; {
	case c == '"', c == '-', c >= '0' && c <= '9':
		return true
	}
	return false
}

func (s *server) serveMCP(w http.ResponseWriter, r *http.Request) {
	cfg := s.settings()
	if !originAllowed(r.Header.Get("Origin"), cfg.origins) {
		writeError(w, http.StatusForbidden, nil, &rpcError{Code: codeInvalidRequest, Message: "origin not allowed"})
		return
	}
	if !tokenMatches(cfg.token, r.Header.Get("Authorization")) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="trinetra"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !acceptsJSON(r.Header.Get("Accept")) {
		http.Error(w, "this endpoint only answers application/json", http.StatusNotAcceptable)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, nil, &rpcError{Code: codeInvalidRequest, Message: "request body exceeds 1 MiB"})
			return
		}
		writeError(w, http.StatusBadRequest, nil, &rpcError{Code: codeParse, Message: "could not read request body"})
		return
	}
	req, perr := parseRequest(raw)
	if perr != nil {
		writeError(w, http.StatusBadRequest, nil, perr)
		return
	}
	if req.Method == "" || len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	ver := r.Header.Get("MCP-Protocol-Version")
	if ver != "" && !supported(ver) {
		writeError(w, http.StatusBadRequest, req.ID, &rpcError{Code: codeUnsupportedVer, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": supportedVersions, "requested": ver}})
		return
	}
	modern := ver == revModern
	if modern {
		if e := validateModern(r, req); e != nil {
			writeError(w, http.StatusBadRequest, req.ID, e)
			return
		}
	}

	if req.Method == "tools/call" {
		select {
		case s.slots <- struct{}{}:
			defer func() { <-s.slots }()
		default:
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusServiceUnavailable, req.ID, &rpcError{Code: codeBusy, Message: "too many tool calls in flight"})
			return
		}
	}
	result, rerr := s.dispatch(req, modern)
	if rerr != nil {
		status := http.StatusOK
		if rerr.Code == codeMethodNotFound && modern {
			status = http.StatusNotFound
		}
		writeError(w, status, req.ID, rerr)
		return
	}
	body := encodeResult(req.ID, result)
	if len(body) > maxResponse {
		writeError(w, http.StatusInternalServerError, req.ID, &rpcError{Code: codeInternal, Message: "response too large"})
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func parseRequest(raw []byte) (rpcRequest, *rpcError) {
	var req rpcRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	var top json.RawMessage
	if err := dec.Decode(&top); err != nil {
		return req, &rpcError{Code: codeParse, Message: "parse error"}
	}
	if _, err := dec.Token(); err != io.EOF {
		return req, &rpcError{Code: codeParse, Message: "parse error: trailing data"}
	}
	if len(top) == 0 || top[0] != '{' {
		return req, &rpcError{Code: codeInvalidRequest, Message: "request must be a single JSON-RPC object (batches are not supported)"}
	}
	if err := json.Unmarshal(top, &req); err != nil || req.JSONRPC != "2.0" {
		return req, &rpcError{Code: codeInvalidRequest, Message: "invalid request"}
	}
	if len(req.ID) > 0 && !validID(req.ID) {
		return req, &rpcError{Code: codeInvalidRequest, Message: "id must be a string or a number"}
	}
	if req.Method == "" {
		if len(req.ID) > 0 && (len(req.Result) > 0 || len(req.Error) > 0) {
			return req, nil
		}
		return req, &rpcError{Code: codeInvalidRequest, Message: "method is required"}
	}
	return req, nil
}

func validateModern(r *http.Request, req rpcRequest) *rpcError {
	mismatch := func(msg string) *rpcError {
		return &rpcError{Code: codeHeaderMismatch, Message: "Header mismatch: " + msg}
	}
	if got := r.Header.Get("Mcp-Method"); got != req.Method {
		return mismatch("Mcp-Method does not match the request method")
	}
	var p struct {
		Name string `json:"name"`
		Meta struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
	}
	_ = json.Unmarshal(req.Params, &p)
	if p.Meta.Version != revModern {
		return mismatch("_meta protocol version does not match MCP-Protocol-Version")
	}
	if req.Method == "tools/call" {
		name, ok := decodeHeaderValue(r.Header.Get("Mcp-Name"))
		if !ok || name != p.Name {
			return mismatch("Mcp-Name does not match the tool name")
		}
	}
	return nil
}

func decodeHeaderValue(v string) (string, bool) {
	if inner, ok := strings.CutPrefix(v, "=?base64?"); ok {
		inner, ok = strings.CutSuffix(inner, "?=")
		if !ok {
			return "", false
		}
		b, err := base64.StdEncoding.DecodeString(inner)
		return string(b), err == nil
	}
	return v, true
}

func (s *server) dispatch(req rpcRequest, modern bool) (map[string]any, *rpcError) {
	var res map[string]any
	var err *rpcError
	switch req.Method {
	case "initialize":
		if modern {
			return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: initialize"}
		}
		res = initializeResult(req.Params)
	case "server/discover":
		res = map[string]any{
			"supportedVersions": supportedVersions,
			"capabilities":      capabilities(),
			"instructions":      instructions,
			"_meta":             map[string]any{"io.modelcontextprotocol/serverInfo": serverInfo()},
		}
	case "ping":
		res = map[string]any{}
	case "tools/list":
		res = map[string]any{"tools": toolDefs()}
	case "tools/call":
		res, err = s.callTool(req.Params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found: " + req.Method}
	}
	if err != nil {
		return nil, err
	}
	if modern {
		res["resultType"] = "complete"
	}
	return res, nil
}

func encodeResult(id json.RawMessage, result map[string]any) []byte {
	b, _ := json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  map[string]any  `json:"result"`
	}{"2.0", id, result})
	return b
}

const instructions = "Read-only access to this host's monitoring data: status, active alerts, metric history, fleet nodes and containers. Nothing here changes state."

func capabilities() map[string]any { return map[string]any{"tools": map[string]any{}} }

func manifestVersion() string {
	var m struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(manifestJSON, &m)
	return m.Version
}

func serverInfo() map[string]any {
	return map[string]any{"name": "trinetra", "title": "Trinetra", "version": manifestVersion()}
}

func initializeResult(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	ver := latestInit
	for _, v := range legacyVersions {
		if v == p.ProtocolVersion {
			ver = v
		}
	}
	return map[string]any{
		"protocolVersion": ver,
		"capabilities":    capabilities(),
		"serverInfo":      serverInfo(),
		"instructions":    instructions,
	}
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
