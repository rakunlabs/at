package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// modernOnlyMCP speaks only protocol 2026-07-28: initialize is unknown,
// every request must carry _meta and the standard headers, and tools/call
// asks one question through MRTR before answering.
func modernOnlyMCP(t *testing.T) (*httptest.Server, *[]http.Header) {
	t.Helper()
	var mu sync.Mutex
	var seen []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		reply := func(status int, body map[string]any) {
			body["jsonrpc"], body["id"] = "2.0", req.ID
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		meta, _ := req.Params["_meta"].(map[string]any)
		if meta[MCPMetaProtocolVersion] != MCPModernProtocolVersion {
			reply(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": -32601, "message": "initialize is not supported; use " + MCPModernProtocolVersion}})
			return
		}
		if r.Header.Get("Mcp-Method") != req.Method || r.Header.Get("MCP-Protocol-Version") != MCPModernProtocolVersion || r.Header.Get("Mcp-Session-Id") != "" {
			reply(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": MCPErrHeaderMismatch, "message": "bad headers"}})
			return
		}
		switch req.Method {
		case "server/discover":
			reply(200, map[string]any{"result": map[string]any{
				"resultType": "complete", "supportedVersions": []string{MCPModernProtocolVersion},
				"capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "extensions": map[string]any{MCPSkillsExtension: map[string]any{}}},
				"instructions": "Be brief.",
				"_meta":        map[string]any{MCPMetaServerInfo: map[string]any{"name": "modern", "version": "2"}},
			}})
		case "tools/list":
			reply(200, map[string]any{"result": map[string]any{"resultType": "complete", "tools": []any{
				map[string]any{"name": "sql", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{
					"region": map[string]any{"type": "string", "x-mcp-header": "Region"},
				}}},
				map[string]any{"name": "broken", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{
					"n": map[string]any{"type": "number", "x-mcp-header": "N"},
				}}},
			}}})
		case "tools/call":
			if name, _ := DecodeMCPHeaderValue(r.Header.Get("Mcp-Name")); name != req.Params["name"] {
				reply(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": MCPErrHeaderMismatch, "message": "Mcp-Name"}})
				return
			}
			args, _ := req.Params["arguments"].(map[string]any)
			if r.Header.Get("Mcp-Param-Region") != args["region"] {
				reply(http.StatusBadRequest, map[string]any{"error": map[string]any{"code": MCPErrHeaderMismatch, "message": "Mcp-Param-Region"}})
				return
			}
			if req.Params["requestState"] != "s1" {
				reply(200, map[string]any{"result": map[string]any{"resultType": "input_required", "requestState": "s1", "inputRequests": map[string]any{
					"who": map[string]any{"method": "elicitation/create", "params": map[string]any{"mode": "form", "message": "Name?",
						"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}}},
				}}})
				return
			}
			responses, _ := req.Params["inputResponses"].(map[string]any)
			who, _ := responses["who"].(map[string]any)
			content, _ := who["content"].(map[string]any)
			reply(200, map[string]any{"result": map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": "hi " + content["name"].(string)}}}})
		default:
			reply(http.StatusNotFound, map[string]any{"error": map[string]any{"code": -32601, "message": "method not found"}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestHTTPMCPClientModernServer(t *testing.T) {
	srv, _ := modernOnlyMCP(t)
	client, err := NewHTTPMCPClient(t.Context(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	info := client.ConnectionInfo()
	if info.ProtocolVersion != MCPModernProtocolVersion || info.ServerName != "modern" || client.Instructions() != "Be brief." || !client.Capabilities().Skills {
		t.Fatalf("connection = %+v caps %+v", info, client.Capabilities())
	}
	tools, err := client.ListTools(t.Context())
	if err != nil || len(tools) != 1 || tools[0].Name != "sql" {
		t.Fatalf("tools = %+v %v (an invalid x-mcp-header must drop the tool)", tools, err)
	}
	ctx := ContextWithElicitor(t.Context(), func(_ context.Context, req ElicitRequest) (ElicitResult, error) {
		if req.Message != "Name?" || req.Server != "modern" {
			t.Errorf("question = %+v", req)
		}
		return ElicitResult{Action: ElicitAccept, Content: map[string]any{"name": "ada"}}, nil
	})
	got, err := client.CallTool(ctx, "sql", map[string]any{"region": "eu-west1"})
	if err != nil || got != "hi ada" {
		t.Fatalf("call = %q %v", got, err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("close = %v", err)
	}
}

func TestMCPHeaderEncodingAndAnnotations(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"us-west1", "us-west1"},
		{"Hello, 世界", "=?base64?SGVsbG8sIOS4lueVjA==?="},
		{" padded ", "=?base64?IHBhZGRlZCA=?="},
		{"=?base64?literal?=", "=?base64?PT9iYXNlNjQ/bGl0ZXJhbD89?="},
	} {
		if got := mcpHeaderValue(tt.in); got != tt.want {
			t.Errorf("mcpHeaderValue(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if back, err := DecodeMCPHeaderValue(mcpHeaderValue(tt.in)); err != nil || back != tt.in {
			t.Errorf("decode(%q) = %q %v", tt.in, back, err)
		}
	}
	nested := map[string]any{"type": "object", "properties": map[string]any{
		"opts": map[string]any{"type": "object", "properties": map[string]any{"tenant": map[string]any{"type": "integer", "x-mcp-header": "Tenant"}}},
	}}
	params, err := MCPToolHeaderParams(nested)
	if err != nil || len(params) != 1 || strings.Join(params[0].Path, ".") != "opts.tenant" {
		t.Fatalf("params = %+v %v", params, err)
	}
	if v, ok := MCPHeaderParamValue(map[string]any{"opts": map[string]any{"tenant": float64(42)}}, params[0].Path); !ok || v != "42" {
		t.Fatalf("value = %q %v", v, ok)
	}
	for name, schema := range map[string]map[string]any{
		"under items": {"type": "object", "properties": map[string]any{"list": map[string]any{"type": "array", "items": map[string]any{"type": "string", "x-mcp-header": "X"}}}},
		"duplicate":   {"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string", "x-mcp-header": "X"}, "b": map[string]any{"type": "string", "x-mcp-header": "x"}}},
		"bad token":   {"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string", "x-mcp-header": "a b"}}},
	} {
		if _, err := MCPToolHeaderParams(schema); err == nil {
			t.Errorf("%s: want invalid", name)
		}
	}
}

func TestStdioMCPClientModernServer(t *testing.T) {
	path := t.TempDir() + "/modern.sh"
	// initialize is rejected; discover and tools/list answer in the modern shape.
	script := `#!/bin/sh
while read line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
  case "$line" in
    *'"method":"initialize"'*) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"use server/discover"}}\n' "$id" ;;
    *'"method":"server/discover"'*'2026-07-28'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"_meta":{"io.modelcontextprotocol/serverInfo":{"name":"stdio-modern","version":"1"}}}}\n' "$id" ;;
    *'"method":"tools/list"'*'2026-07-28'*) printf '{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","tools":[{"name":"t","inputSchema":{"type":"object"}}]}}\n' "$id" ;;
    *) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32600,"message":"missing _meta"}}\n' "$id" ;;
  esac
done
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	client, err := NewStdioMCPClient(t.Context(), "/bin/sh", []string{path}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close() //nolint:errcheck
	if client.ServerName() != "stdio-modern" {
		t.Fatalf("server name = %q", client.ServerName())
	}
	tools, err := client.ListTools(t.Context())
	if err != nil || len(tools) != 1 {
		t.Fatalf("tools = %+v %v", tools, err)
	}
}
