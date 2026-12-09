package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

type client struct {
	t     *testing.T
	url   string
	token string
}

func (c *client) post(body string, hdr map[string]string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, c.url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (c *client) rpc(id int, method, params string) rpcReply {
	c.t.Helper()
	body := `{"jsonrpc":"2.0","id":` + itoa(id) + `,"method":"` + method + `","params":` + params + `}`
	code, b := c.post(body, nil)
	if code != 200 {
		c.t.Fatalf("%s: status %d body %s", method, code, b)
	}
	var r rpcReply
	if err := json.Unmarshal(b, &r); err != nil {
		c.t.Fatalf("%s: bad reply %s", method, b)
	}
	return r
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

type stub struct {
	view    protocol.DashboardView
	series  []protocol.SeriesPoint
	hist    []protocol.AlertRecord
	err     error
	gotHist struct {
		from, to int64
		limit    int
	}
	gotReq struct {
		metric   string
		from, to int64
		res      int
	}
}

func (s *stub) Snapshot() (protocol.DashboardView, error)     { return s.view, s.err }
func (s *stub) FleetNodes() ([]protocol.NodeSummary, error)   { return nil, s.err }
func (s *stub) ActiveAlerts() ([]protocol.AlertRecord, error) { return nil, s.err }
func (s *stub) Containers() ([]protocol.ContainerView, error) { return nil, s.err }
func (s *stub) AlertHistory(from, to int64, limit int) ([]protocol.AlertRecord, error) {
	s.gotHist.from, s.gotHist.to, s.gotHist.limit = from, to, limit
	return s.hist, s.err
}
func (s *stub) Series(m string, from, to int64, res int) ([]protocol.SeriesPoint, error) {
	s.gotReq.metric, s.gotReq.from, s.gotReq.to, s.gotReq.res = m, from, to, res
	return s.series, s.err
}

func newTestServer(t *testing.T, s *stub) *client {
	t.Helper()
	srv := newServer(s, func(string, string) {})
	srv.cur = settings{token: "tok"}
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)
	return &client{t: t, url: ts.URL + "/mcp", token: "tok"}
}

func TestAuthFailures(t *testing.T) {
	c := newTestServer(t, &stub{})
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for name, tok := range map[string]string{"missing": "", "wrong": "nope", "prefix": "to", "longer": "tokk"} {
		cc := *c
		cc.token = tok
		code, _ := cc.post(body, nil)
		if code != 401 {
			t.Errorf("%s token: status %d", name, code)
		}
	}
	code, _ := c.post(body, map[string]string{"Authorization": "Basic dG9r"})
	if code != 401 {
		t.Errorf("basic auth: status %d", code)
	}
	req, _ := http.NewRequest(http.MethodPost, c.url, strings.NewReader(body))
	resp, _ := http.DefaultClient.Do(req)
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") == "" {
		t.Errorf("no header: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	resp.Body.Close()
}

func TestAuthBeforeBodyProcessing(t *testing.T) {
	c := newTestServer(t, &stub{})
	cc := *c
	cc.token = "bad"
	code, _ := cc.post(strings.Repeat("x", maxBody+10), nil)
	if code != 401 {
		t.Fatalf("status %d", code)
	}
}

func TestOriginValidation(t *testing.T) {
	c := newTestServer(t, &stub{})
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	for origin, want := range map[string]int{
		"https://evil.example":    403,
		"http://localhost:3000":   200,
		"http://127.0.0.1:6274":   200,
		"http://[::1]:6274":       200,
		"null":                    403,
		"http://localhost.evil.x": 403,
	} {
		if code, _ := c.post(body, map[string]string{"Origin": origin}); code != want {
			t.Errorf("origin %q: status %d want %d", origin, code, want)
		}
	}
	if code, _ := c.post(body, nil); code != 200 {
		t.Errorf("no origin: %d", code)
	}
	// wrong origin and wrong token: origin check comes first
	cc := *c
	cc.token = ""
	if code, _ := cc.post(body, map[string]string{"Origin": "https://evil.example"}); code != 403 {
		t.Errorf("bad origin without token: %d", code)
	}
}

func TestAllowedOriginsSetting(t *testing.T) {
	srv := newServer(&stub{}, func(string, string) {})
	srv.cur = settings{token: "tok", origins: splitList("https://app.example.com/, https://b.example")}
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)
	c := &client{t: t, url: ts.URL + "/mcp", token: "tok"}
	if code, _ := c.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{"Origin": "https://app.example.com"}); code != 200 {
		t.Errorf("allowed origin: %d", code)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	c := newTestServer(t, &stub{})
	for _, m := range []string{http.MethodGet, http.MethodDelete, http.MethodPut} {
		req, _ := http.NewRequest(m, c.url, nil)
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 405 || resp.Header.Get("Allow") != "POST" {
			t.Errorf("%s: %d allow %q", m, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
}

func TestAcceptHeader(t *testing.T) {
	c := newTestServer(t, &stub{})
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	if code, _ := c.post(body, map[string]string{"Accept": "text/event-stream"}); code != 406 {
		t.Errorf("sse only: %d", code)
	}
	for _, a := range []string{"application/json", "*/*", "application/json, text/event-stream", ""} {
		if code, _ := c.post(body, map[string]string{"Accept": a}); code != 200 {
			t.Errorf("accept %q: %d", a, code)
		}
	}
}

func TestBadJSON(t *testing.T) {
	c := newTestServer(t, &stub{})
	for name, body := range map[string]string{
		"garbage":   `{not json`,
		"empty":     ``,
		"truncated": `{"jsonrpc":"2.0","id":1,"method":"tools/li`,
		"trailing":  `{"jsonrpc":"2.0","id":1,"method":"ping"} {}`,
	} {
		code, b := c.post(body, nil)
		var r rpcReply
		_ = json.Unmarshal(b, &r)
		if code != 400 || r.Error == nil || r.Error.Code != -32700 || string(r.ID) != "null" {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	for name, body := range map[string]string{
		"wrong version": `{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		"no method":     `{"jsonrpc":"2.0","id":1}`,
		"array batch":   `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`,
		"object id":     `{"jsonrpc":"2.0","id":{},"method":"ping"}`,
		"scalar":        `42`,
	} {
		code, b := c.post(body, nil)
		var r rpcReply
		_ = json.Unmarshal(b, &r)
		if code != 400 || r.Error == nil || r.Error.Code != -32600 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
}

func TestOversizedBody(t *testing.T) {
	c := newTestServer(t, &stub{})
	pad := strings.Repeat("a", maxBody)
	code, _ := c.post(`{"jsonrpc":"2.0","id":1,"method":"ping","params":{"x":"`+pad+`"}}`, nil)
	if code != 413 {
		t.Fatalf("status %d", code)
	}
	if code, _ := c.post(`{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil); code != 200 {
		t.Fatalf("server unusable after oversized body: %d", code)
	}
}

func TestNotificationsAccepted(t *testing.T) {
	c := newTestServer(t, &stub{})
	for _, body := range []string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`,
		`{"jsonrpc":"2.0","id":9,"result":{}}`,
	} {
		code, b := c.post(body, nil)
		if code != 202 || len(b) != 0 {
			t.Errorf("%s: %d %q", body, code, b)
		}
	}
}

func TestVersionNegotiation(t *testing.T) {
	c := newTestServer(t, &stub{})
	for req, want := range map[string]string{
		"2025-11-25": "2025-11-25",
		"2025-06-18": "2025-06-18",
		"2025-03-26": "2025-03-26",
		"2024-11-05": "2025-11-25",
		"1999-01-01": "2025-11-25",
		"2026-07-28": "2025-11-25",
	} {
		r := c.rpc(1, "initialize", `{"protocolVersion":"`+req+`","capabilities":{},"clientInfo":{"name":"t","version":"1"}}`)
		var res struct {
			ProtocolVersion string          `json:"protocolVersion"`
			Capabilities    map[string]any  `json:"capabilities"`
			ServerInfo      map[string]any  `json:"serverInfo"`
			Raw             json.RawMessage `json:"-"`
		}
		_ = json.Unmarshal(r.Result, &res)
		if res.ProtocolVersion != want || res.Capabilities["tools"] == nil || res.ServerInfo["name"] == nil || res.ServerInfo["version"] == nil {
			t.Errorf("request %s: %s", req, r.Result)
		}
	}
}

func TestNoSessionHeader(t *testing.T) {
	c := newTestServer(t, &stub{})
	req, _ := http.NewRequest(http.MethodPost, c.url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Mcp-Session-Id", "client-made-up")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Mcp-Session-Id") != "" {
		t.Fatalf("status %d session %q", resp.StatusCode, resp.Header.Get("Mcp-Session-Id"))
	}
}

func TestProtocolVersionHeader(t *testing.T) {
	c := newTestServer(t, &stub{})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, v := range []string{"2025-11-25", "2025-06-18", "2025-03-26"} {
		if code, _ := c.post(body, map[string]string{"MCP-Protocol-Version": v}); code != 200 {
			t.Errorf("version %s: %d", v, code)
		}
	}
	if code, _ := c.post(body, nil); code != 200 {
		t.Errorf("absent header: %d", code)
	}
	code, b := c.post(body, map[string]string{"MCP-Protocol-Version": "1999-01-01"})
	var r rpcReply
	_ = json.Unmarshal(b, &r)
	if code != 400 || r.Error == nil || r.Error.Code != -32022 || !strings.Contains(string(r.Error.Data), `"supported"`) {
		t.Errorf("unsupported: %d %s", code, b)
	}
}

func TestToolsListAndUnknownMethod(t *testing.T) {
	c := newTestServer(t, &stub{})
	r := c.rpc(1, "tools/list", `{}`)
	var res struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Type string `json:"type"`
			} `json:"inputSchema"`
			Annotations struct {
				ReadOnly bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
		if tl.Description == "" || tl.InputSchema.Type != "object" || !tl.Annotations.ReadOnly {
			t.Errorf("tool %s incomplete: %+v", tl.Name, tl)
		}
	}
	if strings.Join(names, ",") != "get_status,list_alerts,query_series,list_nodes,list_containers,alert_history" {
		t.Errorf("tools %v", names)
	}
	r = c.rpc(2, "resources/list", `{}`)
	if r.Error == nil || r.Error.Code != -32601 {
		t.Errorf("unknown method: %+v", r)
	}
	r = c.rpc(3, "ping", `{}`)
	if r.Error != nil || string(r.Result) != "{}" {
		t.Errorf("ping: %+v", r)
	}
}

func TestUnknownTool(t *testing.T) {
	c := newTestServer(t, &stub{})
	r := c.rpc(1, "tools/call", `{"name":"rm_rf","arguments":{}}`)
	if r.Error == nil || r.Error.Code != -32602 || !strings.Contains(r.Error.Message, "rm_rf") {
		t.Fatalf("%+v", r)
	}
	r = c.rpc(2, "tools/call", `{"arguments":{}}`)
	if r.Error == nil || r.Error.Code != -32602 {
		t.Fatalf("missing name: %+v", r)
	}
	r = c.rpc(3, "tools/call", `"not an object"`)
	if r.Error == nil || r.Error.Code != -32602 {
		t.Fatalf("bad params: %+v", r)
	}
}

func TestToolErrorsAreResults(t *testing.T) {
	c := newTestServer(t, &stub{err: errors.New("boom")})
	r := c.rpc(1, "tools/call", `{"name":"get_status","arguments":{}}`)
	if r.Error != nil || !strings.Contains(string(r.Result), `"isError":true`) || !strings.Contains(string(r.Result), "boom") {
		t.Fatalf("%+v", r)
	}
	c = newTestServer(t, &stub{})
	for _, args := range []string{`{}`, `{"metric":""}`, `{"metric":"cpu","from":10,"to":5}`, `{"metric":"cpu","res":"weekly"}`, `{"metric":7}`, `{"metric":"cpu","from":"yesterday"}`} {
		r = c.rpc(2, "tools/call", `{"name":"query_series","arguments":`+args+`}`)
		if r.Error != nil || !strings.Contains(string(r.Result), `"isError":true`) {
			t.Errorf("args %s: %+v", args, r)
		}
	}
}

func TestQuerySeriesArguments(t *testing.T) {
	s := &stub{series: []protocol.SeriesPoint{{TS: 1}}}
	c := newTestServer(t, s)
	c.rpc(1, "tools/call", `{"name":"query_series","arguments":{"metric":"cpu","from":"2024-01-01T00:00:00Z","to":1704070800,"res":"1m"}}`)
	if s.gotReq.metric != "cpu" || s.gotReq.from != 1704067200 || s.gotReq.to != 1704070800 || s.gotReq.res != 1 {
		t.Fatalf("%+v", s.gotReq)
	}
	c.rpc(2, "tools/call", `{"name":"query_series","arguments":{"metric":"cpu"}}`)
	if s.gotReq.to-s.gotReq.from != 3600 || s.gotReq.res != 2 {
		t.Fatalf("defaults %+v", s.gotReq)
	}
}

func TestResponseTruncated(t *testing.T) {
	pts := make([]protocol.SeriesPoint, 60000)
	for i := range pts {
		pts[i] = protocol.SeriesPoint{TS: int64(i), Min: 1.123456, Avg: 2.123456, Max: 3.123456}
	}
	c := newTestServer(t, &stub{series: pts})
	code, b := c.post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"query_series","arguments":{"metric":"cpu"}}}`, nil)
	if code != 200 || len(b) > maxResponse {
		t.Fatalf("status %d size %d", code, len(b))
	}
	var r struct {
		Result struct {
			Content []struct{ Text string } `json:"content"`
			IsError bool                    `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(b, &r); err != nil || len(r.Result.Content) != 1 {
		t.Fatalf("decode: %v", err)
	}
	txt := r.Result.Content[0].Text
	if !strings.Contains(txt, "truncated") || !utf8.ValidString(txt) || r.Result.IsError {
		t.Errorf("tail %q", txt[len(txt)-120:])
	}
}

func TestModernRevision(t *testing.T) {
	c := newTestServer(t, &stub{})
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	hdr := func(method, name string) map[string]string {
		h := map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": method}
		if name != "" {
			h["Mcp-Name"] = name
		}
		return h
	}
	code, b := c.post(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+meta+`}}`, hdr("server/discover", ""))
	if code != 200 || !strings.Contains(string(b), `"supportedVersions":["2026-07-28","2025-11-25","2025-06-18","2025-03-26"]`) || !strings.Contains(string(b), `"resultType":"complete"`) {
		t.Fatalf("discover %d %s", code, b)
	}
	code, b = c.post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{`+meta+`,"name":"get_status","arguments":{}}}`, hdr("tools/call", "get_status"))
	if code != 200 || !strings.Contains(string(b), `"resultType":"complete"`) || !strings.Contains(string(b), `"content"`) {
		t.Fatalf("call %d %s", code, b)
	}
	enc := "=?base64?" + base64.StdEncoding.EncodeToString([]byte("get_status")) + "?="
	if code, b = c.post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{`+meta+`,"name":"get_status"}}`, hdr("tools/call", enc)); code != 200 {
		t.Errorf("base64 name %d %s", code, b)
	}
	for name, h := range map[string]map[string]string{
		"method mismatch": hdr("tools/list", "get_status"),
		"name mismatch":   hdr("tools/call", "list_nodes"),
		"name missing":    hdr("tools/call", ""),
		"method missing":  {"MCP-Protocol-Version": "2026-07-28", "Mcp-Name": "get_status"},
	} {
		code, b = c.post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{`+meta+`,"name":"get_status"}}`, h)
		var r rpcReply
		_ = json.Unmarshal(b, &r)
		if code != 400 || r.Error == nil || r.Error.Code != -32020 {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	code, b = c.post(`{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2025-11-25"}}}`, hdr("tools/list", ""))
	if code != 400 || !strings.Contains(string(b), "-32020") {
		t.Errorf("meta version mismatch: %d %s", code, b)
	}
	code, b = c.post(`{"jsonrpc":"2.0","id":5,"method":"initialize","params":{`+meta+`}}`, hdr("initialize", ""))
	if code != 404 || !strings.Contains(string(b), "-32601") {
		t.Errorf("initialize on modern: %d %s", code, b)
	}
	code, b = c.post(`{"jsonrpc":"2.0","id":6,"method":"nope","params":{`+meta+`}}`, hdr("nope", ""))
	if code != 404 || !strings.Contains(string(b), "-32601") {
		t.Errorf("unknown modern method: %d %s", code, b)
	}
}

func TestAlertHistoryArguments(t *testing.T) {
	s := &stub{hist: []protocol.AlertRecord{{Key: "cpu.high", Time: 5}}}
	c := newTestServer(t, s)
	r := c.rpc(1, "tools/call", `{"name":"alert_history","arguments":{"from":"2024-01-01T00:00:00Z","to":1704070800,"limit":7}}`)
	if r.Error != nil || !strings.Contains(string(r.Result), "cpu.high") || strings.Contains(string(r.Result), `"isError":true`) {
		t.Fatalf("%+v", r)
	}
	if s.gotHist.from != 1704067200 || s.gotHist.to != 1704070800 || s.gotHist.limit != 7 {
		t.Fatalf("%+v", s.gotHist)
	}
	c.rpc(2, "tools/call", `{"name":"alert_history"}`)
	if s.gotHist.from != 0 || s.gotHist.to != 0 || s.gotHist.limit != 100 {
		t.Fatalf("defaults %+v", s.gotHist)
	}
}

func TestAlertHistoryBadArguments(t *testing.T) {
	s := &stub{}
	c := newTestServer(t, s)
	for _, args := range []string{`{"limit":0}`, `{"limit":-1}`, `{"limit":1001}`, `{"limit":"x"}`, `{"limit":1.5}`, `{"from":10,"to":5}`, `{"from":"yesterday"}`, `{"to":-3}`, `[1]`} {
		s.gotHist.limit = -1
		r := c.rpc(1, "tools/call", `{"name":"alert_history","arguments":`+args+`}`)
		if r.Error != nil || !strings.Contains(string(r.Result), `"isError":true`) {
			t.Errorf("args %s: %+v", args, r)
		}
		if s.gotHist.limit != -1 {
			t.Errorf("args %s reached the host", args)
		}
	}
}

func TestAlertHistoryResponseCapped(t *testing.T) {
	recs := make([]protocol.AlertRecord, 1000)
	for i := range recs {
		recs[i] = protocol.AlertRecord{Key: "k", Title: strings.Repeat("x", 2000), Time: int64(i)}
	}
	c := newTestServer(t, &stub{hist: recs})
	code, b := c.post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"alert_history","arguments":{"limit":1000}}}`, nil)
	if code != 200 || len(b) > maxResponse || !strings.Contains(string(b), "truncated") {
		t.Fatalf("status %d size %d", code, len(b))
	}
}
