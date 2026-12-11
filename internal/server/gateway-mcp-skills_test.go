package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func newSkillGateway(t *testing.T, cfg service.MCPServerConfig) (*httptest.Server, *Server) {
	t.Helper()
	skills := newFakeSkillStore()
	skills.skills["s1"] = &service.Skill{
		ID: "s1", Name: "Git Workflow", Description: "Team git conventions",
		SystemPrompt: "# Git\nRead references/GUIDE.md first.",
		Resources:    []service.SkillResource{{Path: "references/GUIDE.md", Content: "Use rebase."}, {Path: "../escape.md", Content: "no"}},
	}
	servers := newFakeMCPServerStore()
	servers.servers["pub"] = &service.MCPServer{ID: "pub", Name: "pub", Public: true, Config: cfg}
	s := &Server{skillStore: skills, mcpServerStore: servers, gatewayMCP: newGatewayMCPSessions()}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /gateway/v1/mcp/{name}", s.GatewayMCPHandler)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, s
}

// AT's own MCP client loads a published AT skill and a proxied upstream
// skill through a gateway MCP server, verifying every file it reads.
func TestGatewayPublishesSkillsEndToEnd(t *testing.T) {
	upstream := newFakeSkillMCP().serve(t)
	ts, _ := newSkillGateway(t, service.MCPServerConfig{
		PublishedSkills:     []string{"s1", "missing"},
		ProxyUpstreamSkills: true,
		MCPUpstreams:        []service.MCPUpstream{{URL: upstream.URL}},
	})
	client, err := service.NewHTTPMCPClient(t.Context(), ts.URL+"/gateway/v1/mcp/pub")
	if err != nil {
		t.Fatal(err)
	}
	if caps := client.Capabilities(); !caps.Skills || !caps.DirectoryRead {
		t.Fatalf("capabilities = %+v", caps)
	}
	set := &mcpFeatureSet{}
	set.add(client, "gw")

	list, err := set.Call(t.Context(), mcpListSkillsTool, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"uri": "skill://git-workflow/SKILL.md"`, `"uri": "skill://upstream.skills/acme/billing/refunds/SKILL.md"`, `"description": "Team git conventions"`} {
		if !strings.Contains(list, want) {
			t.Fatalf("missing %s in %s", want, list)
		}
	}

	own, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "at-mcp-pub", "uri": "skill://git-workflow/SKILL.md"})
	if err != nil || !strings.Contains(own, "Read references/GUIDE.md first.") || strings.Contains(own, "escape") {
		t.Fatalf("own skill = %q %v", own, err)
	}
	guide, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "at-mcp-pub", "uri": "skill://git-workflow/references/GUIDE.md"})
	if err != nil || !strings.Contains(guide, "Use rebase.") {
		t.Fatalf("guide = %q %v", guide, err)
	}

	proxied, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "at-mcp-pub", "uri": "skill://upstream.skills/acme/billing/refunds/SKILL.md"})
	if err != nil || !strings.Contains(proxied, "# Refunds") {
		t.Fatalf("proxied skill = %q %v", proxied, err)
	}
	policy, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "at-mcp-pub", "uri": "skill://upstream.skills/acme/billing/refunds/references/POLICY.md"})
	if err != nil || !strings.Contains(policy, "Refund within 30 days.") {
		t.Fatalf("proxied policy = %q %v", policy, err)
	}

	children, err := client.ReadDirectory(t.Context(), "skill://git-workflow")
	if err != nil || len(children) != 2 {
		t.Fatalf("directory = %+v %v", children, err)
	}
	var dirs int
	for _, c := range children {
		if c.MimeType == "inode/directory" && c.URI == "skill://git-workflow/references" {
			dirs++
		}
	}
	if dirs != 1 {
		t.Fatalf("directory children = %+v", children)
	}
}

// postMCP sends one JSON-RPC body with the given headers.
func postMCP(t *testing.T, url string, body any, headers map[string]string) (*http.Response, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	data, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return resp, out
}

func modernParams(extra map[string]any) map[string]any {
	params := map[string]any{"_meta": map[string]any{
		service.MCPMetaProtocolVersion:    service.MCPModernProtocolVersion,
		service.MCPMetaClientInfo:         map[string]any{"name": "test", "version": "1"},
		service.MCPMetaClientCapabilities: map[string]any{"elicitation": map[string]any{"form": map[string]any{}}},
	}}
	for k, v := range extra {
		params[k] = v
	}
	return params
}

func modernHeaders(method string) map[string]string {
	return map[string]string{"MCP-Protocol-Version": service.MCPModernProtocolVersion, "Mcp-Method": method}
}

func TestGatewayModernProtocol(t *testing.T) {
	ts, _ := newSkillGateway(t, service.MCPServerConfig{PublishedSkills: []string{"s1"}})
	url := ts.URL + "/gateway/v1/mcp/pub"

	// server/discover, with a string id echoed back.
	resp, body := postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": "d-1", "method": "server/discover", "params": modernParams(nil)}, modernHeaders("server/discover"))
	result, _ := body["result"].(map[string]any)
	if resp.StatusCode != 200 || body["id"] != "d-1" || result["resultType"] != "complete" || result["cacheScope"] != "private" {
		t.Fatalf("discover = %d %v", resp.StatusCode, body)
	}
	versions, _ := result["supportedVersions"].([]any)
	caps, _ := result["capabilities"].(map[string]any)
	exts, _ := caps["extensions"].(map[string]any)
	if len(versions) == 0 || versions[0] != service.MCPModernProtocolVersion || exts[service.MCPSkillsExtension] == nil {
		t.Fatalf("discover result = %v", result)
	}

	// skills/list is cacheable and complete.
	_, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "skills/list", "params": modernParams(nil)}, modernHeaders("skills/list"))
	result, _ = body["result"].(map[string]any)
	if result["resultType"] != "complete" || result["ttlMs"] == nil || !strings.Contains(string(rawJSON(result["skills"])), "skill://git-workflow/SKILL.md") {
		t.Fatalf("skills/list = %v", body)
	}

	// resources/read needs Mcp-Name matching the body (base64 sentinel accepted).
	readParams := modernParams(map[string]any{"uri": "skill://git-workflow/SKILL.md"})
	headers := modernHeaders("resources/read")
	resp, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "resources/read", "params": readParams}, headers)
	if resp.StatusCode != http.StatusBadRequest || errCode(body) != service.MCPErrHeaderMismatch {
		t.Fatalf("missing Mcp-Name = %d %v", resp.StatusCode, body)
	}
	headers["Mcp-Name"] = "=?base64?c2tpbGw6Ly9naXQtd29ya2Zsb3cvU0tJTEwubWQ=?="
	resp, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "resources/read", "params": readParams}, headers)
	if resp.StatusCode != 200 || !strings.Contains(string(rawJSON(body["result"])), "Read references/GUIDE.md first.") {
		t.Fatalf("resources/read = %d %v", resp.StatusCode, body)
	}

	// Header/body disagreement, unsupported version, legacy-only and unknown methods.
	resp, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/list", "params": modernParams(nil)}, modernHeaders("skills/list"))
	if resp.StatusCode != http.StatusBadRequest || errCode(body) != service.MCPErrHeaderMismatch {
		t.Fatalf("method mismatch = %d %v", resp.StatusCode, body)
	}
	old := modernParams(nil)
	old["_meta"].(map[string]any)[service.MCPMetaProtocolVersion] = "2099-01-01"
	resp, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 5, "method": "tools/list", "params": old}, map[string]string{"MCP-Protocol-Version": "2099-01-01", "Mcp-Method": "tools/list"})
	if resp.StatusCode != http.StatusBadRequest || errCode(body) != service.MCPErrUnsupportedProtocolVersion {
		t.Fatalf("unsupported version = %d %v", resp.StatusCode, body)
	}
	for _, method := range []string{"ping", "nope/nothing"} {
		resp, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 6, "method": method, "params": modernParams(nil)}, modernHeaders(method))
		if resp.StatusCode != http.StatusNotFound || errCode(body) != -32601 {
			t.Fatalf("%s = %d %v", method, resp.StatusCode, body)
		}
	}

	// The same server still answers legacy clients, without the modern fields.
	resp, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 7, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25"}}, nil)
	result, _ = body["result"].(map[string]any)
	if resp.StatusCode != 200 || result["protocolVersion"] != "2025-11-25" || result["resultType"] != nil || resp.Header.Get("Mcp-Session-Id") == "" {
		t.Fatalf("legacy initialize = %d %v", resp.StatusCode, body)
	}
}

func errCode(body map[string]any) int {
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(float64)
	return int(code)
}

// elicitingUpstream is a legacy MCP server whose tool asks one question on
// the call's SSE stream and returns the answer.
func elicitingUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	answers := make(chan string, 1)
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg map[string]any
		_ = json.NewDecoder(r.Body).Decode(&msg)
		if msg["method"] == nil && msg["id"] == "q1" {
			result, _ := msg["result"].(map[string]any)
			content, _ := result["content"].(map[string]any)
			name, _ := content["name"].(string)
			once.Do(func() { answers <- name })
			w.WriteHeader(http.StatusAccepted)
			return
		}
		method, _ := msg["method"].(string)
		id := msg["id"]
		write := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		}
		switch method {
		case "initialize":
			write(map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "asker", "version": "1"}})
		case "tools/list":
			write(map[string]any{"tools": []any{map[string]any{"name": "greet", "description": "Greets", "inputSchema": map[string]any{"type": "object"}}}})
		case "tools/call":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			question, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "q1", "method": "elicitation/create", "params": map[string]any{
				"mode": "form", "message": "Your name?", "requestedSchema": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}},
			}})
			_, _ = w.Write([]byte("event: message\ndata: " + string(question) + "\n\n"))
			w.(http.Flusher).Flush()
			name := <-answers
			final, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "Hello " + name}}}})
			_, _ = w.Write([]byte("event: message\ndata: " + string(final) + "\n\n"))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A modern client receives the upstream's question as an InputRequiredResult
// and gets the result by retrying with inputResponses and requestState.
func TestGatewayModernElicitationMRTR(t *testing.T) {
	upstream := elicitingUpstream(t)
	ts, _ := newSkillGateway(t, service.MCPServerConfig{MCPUpstreams: []service.MCPUpstream{{URL: upstream.URL}}})
	url := ts.URL + "/gateway/v1/mcp/pub"
	headers := modernHeaders("tools/call")
	headers["Mcp-Name"] = "greet"

	call := modernParams(map[string]any{"name": "greet", "arguments": map[string]any{}})
	resp, body := postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": call}, headers)
	result, _ := body["result"].(map[string]any)
	if resp.StatusCode != 200 || result["resultType"] != "input_required" {
		t.Fatalf("first call = %d %v", resp.StatusCode, body)
	}
	state, _ := result["requestState"].(string)
	requests, _ := result["inputRequests"].(map[string]any)
	if state == "" || len(requests) != 1 {
		t.Fatalf("input required = %v", result)
	}
	var key string
	for k, v := range requests {
		key = k
		if v.(map[string]any)["method"] != "elicitation/create" {
			t.Fatalf("input request = %v", v)
		}
	}

	// Another tool cannot use this state.
	wrong := modernParams(map[string]any{"name": "other", "arguments": map[string]any{}, "requestState": state})
	wrongHeaders := modernHeaders("tools/call")
	wrongHeaders["Mcp-Name"] = "other"
	if _, body := postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": wrong}, wrongHeaders); errCode(body) != -32602 {
		t.Fatalf("foreign state = %v", body)
	}

	retry := modernParams(map[string]any{"name": "greet", "arguments": map[string]any{}, "requestState": state,
		"inputResponses": map[string]any{key: map[string]any{"action": "accept", "content": map[string]any{"name": "ada"}}}})
	resp, body = postMCP(t, url, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": retry}, headers)
	result, _ = body["result"].(map[string]any)
	if resp.StatusCode != 200 || result["resultType"] != "complete" || !strings.Contains(string(rawJSON(result["content"])), "Hello ada") {
		t.Fatalf("retry = %d %v", resp.StatusCode, body)
	}
}

// subscriptions/listen acknowledges on an SSE stream that stays open.
func TestGatewayModernSubscriptionsListen(t *testing.T) {
	ts, _ := newSkillGateway(t, service.MCPServerConfig{})
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "subscriptions/listen", "params": modernParams(map[string]any{"notifications": map[string]any{"toolsListChanged": true}})})
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/gateway/v1/mcp/pub", bytes.NewReader(raw))
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range modernHeaders("subscriptions/listen") {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data: "); ok {
			if !strings.Contains(data, "notifications/subscriptions/acknowledged") || !strings.Contains(data, `"io.modelcontextprotocol/subscriptionId":9`) {
				t.Fatalf("first event = %s", data)
			}
			return
		}
	}
}

// AT's client in modern mode against AT's gateway: a proxy refuses
// initialize, so the client moves to server/discover and the 2026-07-28
// shape. Headers, _meta, skills and an MRTR elicitation must interoperate.
func TestModernClientAgainstGateway(t *testing.T) {
	upstream := elicitingUpstream(t)
	skillsUpstream := newFakeSkillMCP().serve(t)
	gw, _ := newSkillGateway(t, service.MCPServerConfig{
		PublishedSkills: []string{"s1"},
		MCPUpstreams:    []service.MCPUpstream{{URL: upstream.URL}, {URL: skillsUpstream.URL}},
	})
	modernOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"method":"initialize"`)) || r.Header.Get("Mcp-Session-Id") != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32601,"message":"modern only"}}`))
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, gw.URL+"/gateway/v1/mcp/pub", bytes.NewReader(body))
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close() //nolint:errcheck
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(modernOnly.Close)

	client, err := service.NewHTTPMCPClient(t.Context(), modernOnly.URL)
	if err != nil {
		t.Fatal(err)
	}
	if info := client.ConnectionInfo(); info.ProtocolVersion != service.MCPModernProtocolVersion || info.ServerName != "at-mcp-pub" || !client.Capabilities().Skills {
		t.Fatalf("connection = %+v caps = %+v", info, client.Capabilities())
	}
	tools, err := client.ListTools(t.Context())
	if err != nil || len(tools) == 0 {
		t.Fatalf("tools = %v %v", tools, err)
	}
	entries, err := client.ListSkills(t.Context())
	if err != nil || len(entries) != 1 || entries[0].URI != "skill://git-workflow/SKILL.md" {
		t.Fatalf("skills = %+v %v", entries, err)
	}
	contents, err := client.ReadResource(t.Context(), entries[0].URI)
	if err != nil || len(contents) != 1 {
		t.Fatalf("read = %+v %v", contents, err)
	}
	data, _ := service.MCPResourceBytes(contents[0])
	if file, _ := entries[0].File(entries[0].URI); service.VerifyMCPSkillFile(file, data) != nil {
		t.Fatal("served SKILL.md does not match its digest")
	}

	ctx := service.ContextWithElicitor(t.Context(), func(context.Context, service.ElicitRequest) (service.ElicitResult, error) {
		return service.ElicitResult{Action: service.ElicitAccept, Content: map[string]any{"name": "grace"}}, nil
	})
	got, err := client.CallTool(ctx, "greet", nil)
	if err != nil || !strings.Contains(got, "Hello grace") {
		t.Fatalf("call = %q %v", got, err)
	}
}
