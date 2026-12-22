package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
)

func TestAgentMCPToolsClients(t *testing.T) {
	ctx := context.Background()
	s := &Server{}

	t.Run("client tools are advertised and dispatched", func(t *testing.T) {
		first := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "search"}}, callErr: errors.New("down")}
		second := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "search"}, {Name: "fetch"}}, callResult: "ok"}
		m := s.newAgentMCPTools("test", nil)
		m.addClient(ctx, first, "first")
		m.addClient(ctx, second, "second")

		if got := len(m.Tools()); got != 3 {
			t.Fatalf("Tools() = %d, want 3", got)
		}
		if !m.Owns("fetch") || m.Owns("missing") || m.Owns("search") {
			t.Fatal("ownership does not follow advertised tools")
		}
		if _, ok := m.SetName("fetch"); ok {
			t.Fatal("client tools must not report an MCP set")
		}
		// A name two servers serve is qualified per server, with no fallback.
		if _, err := m.Call(ctx, "first__search", nil, 0); err == nil {
			t.Fatal("first__search must reach only the failing first server")
		}
		got, err := m.Call(ctx, "second__search", nil, 0)
		if err != nil || got != "ok" {
			t.Fatalf("Call() = %q, %v; want the second server's answer", got, err)
		}
		if first.calls[0] != "search" || second.calls[0] != "search" {
			t.Fatalf("servers got %v / %v, want their own tool name", first.calls, second.calls)
		}
		if _, err := m.Call(ctx, "missing", nil, 0); err == nil {
			t.Fatal("expected error for an unowned tool")
		}

		m.Close()
		if first.closed != 1 || second.closed != 1 {
			t.Fatalf("Close() closed %d/%d clients, want 1/1", first.closed, second.closed)
		}
	})

	t.Run("shared names are qualified in either connection order", func(t *testing.T) {
		for _, order := range [][2]string{{"prod", "staging"}, {"staging", "prod"}} {
			clients := map[string]*fakeRuntimeMCPClient{
				"prod":    {tools: []service.Tool{{Name: "dataport_query"}, {Name: "notes"}}, callResult: "prod db"},
				"staging": {tools: []service.Tool{{Name: "dataport_query"}}, callResult: "staging db"},
			}
			m := s.newAgentMCPTools("test", nil)
			for _, name := range order {
				m.addClient(ctx, clients[name], "https://dataport-"+name+".example/mcp")
			}
			names := map[string]bool{}
			for _, tool := range m.Tools() {
				names[tool.Name] = true
			}
			if len(names) != 3 || !names["notes"] || !names["dataport-prod_example__dataport_query"] || !names["dataport-staging_example__dataport_query"] {
				t.Fatalf("order %v: tools = %v", order, names)
			}
			for _, name := range []string{"prod", "staging"} {
				got, err := m.Call(ctx, "dataport-"+name+"_example__dataport_query", nil, 0)
				if err != nil || got != name+" db" {
					t.Fatalf("order %v: %s = %q, %v", order, name, got, err)
				}
			}
			if m.RemoteName("dataport-prod_example__dataport_query") != "dataport_query" || m.RemoteName("notes") != "notes" {
				t.Fatal("remote names")
			}
			m.Close()
		}
	})

	t.Run("refused tools are neither advertised nor owned", func(t *testing.T) {
		client := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "read_file"}, {Name: "search"}}}
		m := s.newAgentMCPTools("test", func(tool service.Tool) bool { return tool.Name != "read_file" })
		m.addClient(ctx, client, "c")
		defer m.Close()

		if len(m.Tools()) != 1 || m.Tools()[0].Name != "search" {
			t.Fatalf("Tools() = %#v, want only search", m.Tools())
		}
		if m.Owns("read_file") {
			t.Fatal("a refused tool must not be dispatched by MCP")
		}
	})

	t.Run("list failure keeps the client for closing", func(t *testing.T) {
		client := &fakeRuntimeMCPClient{listErr: errors.New("boom")}
		m := s.newAgentMCPTools("test", nil)
		m.addClient(ctx, client, "c")
		if len(m.Tools()) != 0 {
			t.Fatal("no tools expected")
		}
		m.Close()
		if client.closed != 1 {
			t.Fatal("client must still be closed")
		}
	})

	t.Run("nil receiver", func(t *testing.T) {
		var m *agentMCPTools
		if m.Owns("x") {
			t.Fatal("nil toolset owns nothing")
		}
		m.Close()
	})
}

type namedMCPSetStore struct {
	service.MCPSetStorer
	sets map[string]*service.MCPSet
}

func (s *namedMCPSetStore) GetMCPSetByName(_ context.Context, name string) (*service.MCPSet, error) {
	return s.sets[name], nil
}

// fakeHTTPMCP is an MCP server answering tools/list with tools and
// tools/call with reply, recording the names it was called with.
func fakeHTTPMCP(t *testing.T, reply string, tools ...string) (string, *[]string) {
	t.Helper()
	var called []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req service.MCPRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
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
				list = append(list, map[string]any{"name": name})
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
	return srv.URL, &called
}

// The Chats page's MCP sets inside code_execute: two sets sharing
// dataport_query are named <set>__dataport_query — as the page names them
// (_ui/tests/mcp-tool-names.test.mjs) — in either selection order, and each
// reaches only its own set's server under the server's own name.
func TestCodeModeSelectionSetsShareToolNames(t *testing.T) {
	ctx := executiontest.Context(t)
	warehouseURL, warehouseCalls := fakeHTTPMCP(t, "warehouse db", "dataport_query", "set_only")
	lakeURL, lakeCalls := fakeHTTPMCP(t, "lake db", "dataport_query")
	s := &Server{mcpSetStore: &namedMCPSetStore{sets: map[string]*service.MCPSet{
		"warehouse": {Name: "warehouse", Config: service.MCPServerConfig{MCPUpstreams: []service.MCPUpstream{{URL: warehouseURL}}}},
		"lake":      {Name: "lake", Config: service.MCPServerConfig{MCPUpstreams: []service.MCPUpstream{{URL: lakeURL}}}},
	}}}
	for _, order := range [][]string{{"warehouse", "lake"}, {"lake", "warehouse"}} {
		m := s.newAgentMCPTools("test", nil)
		m.ConnectSets(ctx, order)
		var names []string
		for _, tool := range m.Tools() {
			names = append(names, tool.Name)
		}
		if strings.Join(names, ",") != "lake__dataport_query,warehouse__dataport_query,set_only" {
			t.Fatalf("order %v: tools = %v", order, names)
		}
		for _, set := range []string{"lake", "warehouse"} {
			got, err := m.Call(ctx, set+"__dataport_query", nil, 0)
			if err != nil || got != set+" db" {
				t.Fatalf("order %v: %s = %q, %v", order, set, got, err)
			}
		}
		if got, err := m.Call(ctx, "set_only", nil, 0); err != nil || got != "warehouse db" {
			t.Fatalf("set_only = %q, %v", got, err)
		}
		m.Close()
	}
	if strings.Join(*lakeCalls, ",") != "dataport_query,dataport_query" || strings.Join(*warehouseCalls, ",") != "dataport_query,set_only,dataport_query,set_only" {
		t.Fatalf("server calls lake=%v warehouse=%v", *lakeCalls, *warehouseCalls)
	}
}
