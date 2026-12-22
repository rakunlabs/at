package nodes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
)

// fakeMCPServer answers initialize, tools/list (the given tools) and
// tools/call (its own reply, plus the tool name it was asked for).
func fakeMCPServer(t *testing.T, reply string, tools ...string) (*httptest.Server, *[]string) {
	t.Helper()
	var called []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req service.MCPRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		write := func(result any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		}
		switch req.Method {
		case "initialize":
			write(map[string]any{"protocolVersion": "2025-03-26", "serverInfo": map[string]any{"name": "fake", "version": "1"}})
		case "tools/list":
			list := []map[string]any{}
			for _, name := range tools {
				list = append(list, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
			}
			write(map[string]any{"tools": list})
		case "tools/call":
			raw, _ := json.Marshal(req.Params)
			var params service.CallToolParams
			_ = json.Unmarshal(raw, &params)
			called = append(called, params.Name)
			write(map[string]any{"content": []map[string]any{{"type": "text", "text": reply}}})
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &called
}

// Two MCP servers (and two MCP sets) exposing dataport_query: each copy is
// qualified by its own server, in either order, and reaches only that
// server under its own tool name; a tool only one server has stays plain.
func TestAgentCall_SharedMCPToolNamesAreQualified(t *testing.T) {
	for _, reversed := range []bool{false, true} {
		t.Run("reversed="+strconv.FormatBool(reversed), func(t *testing.T) {
			ctx := executiontest.Context(t)
			prod, prodCalls := fakeMCPServer(t, "prod db", "dataport_query", "prod_only")
			staging, stagingCalls := fakeMCPServer(t, "staging db", "dataport_query")
			prodPrefix := service.MCPToolPrefix(service.MCPServerLabel(prod.URL))
			stagingPrefix := service.MCPToolPrefix(service.MCPServerLabel(staging.URL))
			urls := []any{prod.URL, staging.URL}
			sets := []any{"warehouse", "lake"}
			if reversed {
				slices.Reverse(urls)
				slices.Reverse(sets)
			}
			want := []string{
				prodPrefix + "__dataport_query", stagingPrefix + "__dataport_query", "prod_only",
				"warehouse__dataport_query", "lake__dataport_query", "set_only",
			}

			var offered []string
			calls := 0
			mp := &mockProvider{chatFunc: func(_ context.Context, _ string, _ []service.Message, tools []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
				calls++
				if calls > 1 {
					return &service.LLMResponse{Content: "done", Finished: true}, nil
				}
				for _, tool := range tools {
					offered = append(offered, tool.Name)
				}
				var tcs []service.ToolCall
				for i, name := range []string{stagingPrefix + "__dataport_query", prodPrefix + "__dataport_query", "prod_only", "lake__dataport_query", "set_only"} {
					tcs = append(tcs, service.ToolCall{ID: strconv.Itoa(i), Name: name})
				}
				return &service.LLMResponse{ToolCalls: tcs}, nil
			}}
			reg := newTestRegistryWithProvider(mp)
			reg.MCPSetToolLister = func(_ context.Context, set string) ([]service.Tool, error) {
				if set == "warehouse" {
					return []service.Tool{{Name: "dataport_query"}, {Name: "set_only"}}, nil
				}
				return []service.Tool{{Name: "dataport_query"}}, nil
			}
			var setCalls []string
			reg.MCPSetToolCaller = func(_ context.Context, set, tool string, _ map[string]any) (string, error) {
				setCalls = append(setCalls, set+"/"+tool)
				return set, nil
			}

			node := makeNode(t, "agent_call", map[string]any{"provider": "test-provider", "max_iterations": float64(3)})
			if _, err := node.Run(ctx, reg, map[string]any{"prompt": "q", "mcp": map[string]any{"urls": urls, "mcp_sets": sets}}); err != nil {
				t.Fatal(err)
			}
			for _, name := range want {
				if !slices.Contains(offered, name) {
					t.Fatalf("offered %v, missing %q", offered, name)
				}
			}
			if slices.Contains(offered, "dataport_query") {
				t.Fatalf("shared plain name offered: %v", offered)
			}
			if !slices.Equal(*stagingCalls, []string{"dataport_query"}) || !slices.Equal(*prodCalls, []string{"dataport_query", "prod_only"}) {
				t.Fatalf("server calls prod=%v staging=%v", *prodCalls, *stagingCalls)
			}
			if !slices.Equal(setCalls, []string{"lake/dataport_query", "warehouse/set_only"}) {
				t.Fatalf("set calls = %v", setCalls)
			}
		})
	}
}
