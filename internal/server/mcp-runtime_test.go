package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
)

type fakeRuntimeMCPClient struct {
	tools      []service.Tool
	listErr    error
	callResult string
	callErr    error
	listCtx    context.Context
	callCtx    context.Context
	calls      []string
	closed     int
}

func (f *fakeRuntimeMCPClient) ListTools(ctx context.Context) ([]service.Tool, error) {
	f.listCtx = ctx
	return f.tools, f.listErr
}

func (f *fakeRuntimeMCPClient) CallTool(ctx context.Context, name string, _ map[string]any) (string, error) {
	f.callCtx = ctx
	f.calls = append(f.calls, name)
	return f.callResult, f.callErr
}

func (f *fakeRuntimeMCPClient) Close() error {
	f.closed++
	return nil
}

func TestMCPRuntimeDeterministicRoutingAndOwnership(t *testing.T) {
	type contextKey string
	ctx := context.WithValue(context.Background(), contextKey("request"), "request-1")
	first := &fakeRuntimeMCPClient{
		tools:      []service.Tool{{Name: "duplicate"}},
		callResult: "first",
	}
	second := &fakeRuntimeMCPClient{
		tools:      []service.Tool{{Name: "duplicate"}, {Name: "second_only"}},
		callResult: "second",
	}

	runtime := newMCPRuntime()
	runtime.addClient(ctx, mcpClientLease{client: first, owned: true}, "first upstream")
	runtime.addClient(ctx, mcpClientLease{client: second, owned: false}, "shared stdio upstream")

	tools := runtime.Tools()
	if len(tools) != 3 || tools[0].Name != "first_upstream__duplicate" || tools[1].Name != "shared_stdio_upstream__duplicate" || tools[2].Name != "second_only" {
		t.Fatalf("tools = %#v, want both copies of the shared name qualified", tools)
	}
	result, err := runtime.CallTool(ctx, "first_upstream__duplicate", nil)
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result != "first" || len(first.calls) != 1 || len(second.calls) != 0 {
		t.Fatalf("duplicate routed to result %q, first calls %v, second calls %v", result, first.calls, second.calls)
	}
	if first.listCtx != ctx || first.callCtx != ctx || second.listCtx != ctx {
		t.Fatal("runtime did not propagate caller context to discovery and dispatch")
	}

	if err := runtime.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if first.closed != 1 {
		t.Fatalf("owned client closed %d times, want 1", first.closed)
	}
	if second.closed != 0 {
		t.Fatalf("borrowed stdio client closed %d times, want 0", second.closed)
	}
}

// The same upstream configured twice is one server: its routes fail over to
// each other under one plain name.
func TestMCPRuntimeDuplicateRouteFallsThroughOnError(t *testing.T) {
	first := &fakeRuntimeMCPClient{
		tools:   []service.Tool{{Name: "duplicate"}},
		callErr: errors.New("first unavailable"),
	}
	second := &fakeRuntimeMCPClient{
		tools:      []service.Tool{{Name: "duplicate"}},
		callResult: "second",
	}
	runtime := newMCPRuntime()
	runtime.addClientSource(`MCP upstream "https://mcp.example"`, func(context.Context) (mcpClientLease, error) {
		return mcpClientLease{client: first, owned: true}, nil
	})
	runtime.addClientSource(`MCP upstream "https://mcp.example"`, func(context.Context) (mcpClientLease, error) {
		return mcpClientLease{client: second, owned: true}, nil
	})
	defer runtime.Close(context.Background()) //nolint:errcheck

	result, err := runtime.CallTool(context.Background(), "duplicate", nil)
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result != "second" || len(first.calls) != 1 || len(second.calls) != 1 {
		t.Fatalf("result = %q, first calls = %v, second calls = %v", result, first.calls, second.calls)
	}
	if tools := runtime.Tools(); len(tools) != 1 || tools[0].Name != "duplicate" {
		t.Fatalf("tools = %#v, want one de-duplicated definition", tools)
	}
}

// A tool that ran and reported failure settles the call: no other route is
// tried, and the server's own text reaches the script unprefixed.
func TestMCPRuntimeToolResultErrorSettlesTheCall(t *testing.T) {
	first := &fakeRuntimeMCPClient{
		tools:   []service.Tool{{Name: "dataport_query"}},
		callErr: &service.ToolResultError{Text: `relation "x" does not exist`},
	}
	second := &fakeRuntimeMCPClient{
		tools:      []service.Tool{{Name: "dataport_query"}},
		callResult: "other database",
	}
	runtime := newMCPRuntime()
	runtime.addClient(context.Background(), mcpClientLease{client: first, owned: true}, "dataport upstream")
	runtime.addClient(context.Background(), mcpClientLease{client: second, owned: true}, "dataport upstream")
	defer runtime.Close(context.Background()) //nolint:errcheck

	result, err := runtime.CallTool(context.Background(), "dataport_query", nil)
	if !service.IsToolResultError(err) || err.Error() != `relation "x" does not exist` || result != "" {
		t.Fatalf("CallTool = %q, %v; want the tool's own error", result, err)
	}
	if len(second.calls) != 0 {
		t.Fatalf("second route called %v after the tool reported failure", second.calls)
	}
}

func TestMCPRuntimePreservesUpstreamErrors(t *testing.T) {
	client := &fakeRuntimeMCPClient{
		tools:   []service.Tool{{Name: "generate"}},
		callErr: errors.New("upstream quota exhausted"),
	}
	runtime := newMCPRuntime()
	runtime.addClient(context.Background(), mcpClientLease{client: client, owned: true}, "video upstream")
	defer runtime.Close(context.Background()) //nolint:errcheck

	_, err := runtime.CallTool(context.Background(), "generate", nil)
	if err == nil || !strings.Contains(err.Error(), "upstream quota exhausted") || !strings.Contains(err.Error(), "video upstream") {
		t.Fatalf("CallTool error = %v, want upstream identity and cause", err)
	}
}

func TestMCPRuntimeUnknownToolIncludesDiscoveryFailure(t *testing.T) {
	client := &fakeRuntimeMCPClient{listErr: errors.New("connection reset")}
	runtime := newMCPRuntime()
	runtime.addClient(context.Background(), mcpClientLease{client: client, owned: true}, "broken upstream")
	defer runtime.Close(context.Background()) //nolint:errcheck

	_, err := runtime.CallTool(context.Background(), "missing", nil)
	var notFound *mcpToolNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("CallTool error = %T %v, want mcpToolNotFoundError", err, err)
	}
	if !strings.Contains(err.Error(), "connection reset") || !strings.Contains(err.Error(), "broken upstream") {
		t.Fatalf("CallTool error = %v, want retained discovery failure", err)
	}
	diagnostics := runtime.Diagnostics()
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0], "connection reset") || !strings.Contains(diagnostics[0], "broken upstream") {
		t.Fatalf("Diagnostics = %v, want retained discovery failure", diagnostics)
	}
}

type runtimeMCPSetStore struct {
	service.MCPSetStorer
	set *service.MCPSet
	ctx context.Context
}

func (s *runtimeMCPSetStore) GetMCPSetByName(ctx context.Context, _ string) (*service.MCPSet, error) {
	s.ctx = ctx
	return s.set, nil
}

type runtimeCredentialMCPSetStore struct {
	service.MCPSetStorer
	service.WorkspaceCredentialStorer
	readSet *service.MCPSet
	useSet  *service.MCPSet
	used    bool
}

func (s *runtimeCredentialMCPSetStore) GetMCPSetByName(context.Context, string) (*service.MCPSet, error) {
	return s.readSet, nil
}

func (s *runtimeCredentialMCPSetStore) ResolveMCPSetForUse(context.Context, string) (*service.MCPSet, error) {
	s.used = true
	return s.useSet, nil
}

type runtimeSkillStore struct {
	service.SkillStorer
	skill *service.Skill
	ctx   context.Context
}

func (s *runtimeSkillStore) GetSkillByName(ctx context.Context, _ string) (*service.Skill, error) {
	s.ctx = ctx
	return s.skill, nil
}

func TestMCPSetRuntimePropagatesContextAndPreservesPrecedence(t *testing.T) {
	type contextKey string
	ctx := context.WithValue(executiontest.Context(t), contextKey("request"), "request-2")
	setStore := &runtimeMCPSetStore{set: &service.MCPSet{
		Name: "media",
		Config: service.MCPServerConfig{
			MCPUpstreams: []service.MCPUpstream{{URL: "https://mcp.example"}},
		},
	}}
	upstream := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "render"}}, callResult: "upstream"}
	s := &Server{mcpSetStore: setStore}
	builder := s.newMCPRuntimeBuilder()
	builder.acquireUpstream = func(got context.Context, _ service.MCPUpstream) (mcpClientLease, error) {
		if got != ctx {
			t.Fatalf("upstream acquisition context differs from caller context")
		}
		return mcpClientLease{client: upstream, owned: true}, nil
	}

	runtime, err := builder.buildSet(ctx, "media")
	if err != nil {
		t.Fatalf("buildSet: %v", err)
	}
	defer runtime.Close(context.Background()) //nolint:errcheck
	if setStore.ctx != ctx {
		t.Fatal("set lookup lost caller context")
	}
	tools := runtime.ListTools(ctx)
	if len(tools) != 1 || runtime.routes["render"][0].source != `MCP upstream "https://mcp.example"` {
		t.Fatalf("render route = %#v, want upstream route", runtime.routes["render"])
	}
	result, err := runtime.CallTool(ctx, "render", nil)
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if result != "upstream" || len(upstream.calls) != 1 {
		t.Fatalf("result = %q, upstream calls = %v; want upstream route", result, upstream.calls)
	}
	runtime.ListTools(ctx)
	if upstream.listCtx != ctx {
		t.Fatal("upstream discovery lost caller context")
	}
}

func TestMCPSetRuntimeUsesUnredactedExecutionConfig(t *testing.T) {
	store := &runtimeCredentialMCPSetStore{
		readSet: &service.MCPSet{Name: "remote"},
		useSet: &service.MCPSet{
			Name: "remote",
			Config: service.MCPServerConfig{
				MCPUpstreams: []service.MCPUpstream{{URL: "https://mcp.example"}},
			},
		},
	}
	s := &Server{mcpSetStore: store}
	upstream := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "remote_tool"}}}
	builder := s.newMCPRuntimeBuilder()
	builder.acquireUpstream = func(context.Context, service.MCPUpstream) (mcpClientLease, error) {
		return mcpClientLease{client: upstream, owned: true}, nil
	}

	runtime, err := builder.buildSet(context.Background(), "remote")
	if err != nil {
		t.Fatalf("buildSet: %v", err)
	}
	defer runtime.Close(context.Background()) //nolint:errcheck
	tools := runtime.ListTools(context.Background())
	if !store.used {
		t.Fatal("runtime used the redacted management reader instead of ResolveMCPSetForUse")
	}
	if len(tools) != 1 || tools[0].Name != "remote_tool" {
		t.Fatalf("tools = %#v, want unredacted upstream tool", tools)
	}
}

func TestGatewayMCPRuntimeHTTPToolWinsDuplicateName(t *testing.T) {
	upstream := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "duplicate"}}}
	s := &Server{}
	builder := s.newMCPRuntimeBuilder()
	builder.acquireUpstream = func(context.Context, service.MCPUpstream) (mcpClientLease, error) {
		return mcpClientLease{client: upstream, owned: true}, nil
	}
	srv := &service.MCPServer{Config: service.MCPServerConfig{
		HTTPTools:    []service.MCPHTTPTool{{Name: "duplicate"}},
		MCPUpstreams: []service.MCPUpstream{{URL: "https://mcp.example"}},
	}}

	runtime := builder.buildGateway(context.Background(), srv)
	defer runtime.Close(context.Background()) //nolint:errcheck
	if len(runtime.Tools()) != 1 || runtime.routes["duplicate"][0].source != "HTTP tool" {
		t.Fatalf("duplicate route = %#v, want gateway HTTP precedence", runtime.routes["duplicate"])
	}
}

func TestGatewayMCPRuntimeIgnoresLegacySkillTools(t *testing.T) {
	skillStore := &runtimeSkillStore{skill: &service.Skill{
		Name:  "local-skill",
		Tools: []service.Tool{{Name: "local", Handler: `return "local result";`}},
	}}
	s := &Server{skillStore: skillStore}
	builder := s.newMCPRuntimeBuilder()
	runtime := builder.buildGateway(context.Background(), &service.MCPServer{Config: service.MCPServerConfig{
		EnabledSkills: []string{"local-skill"}, //nolint:staticcheck // the deprecated field is what this test exercises
	}})
	defer runtime.Close(context.Background()) //nolint:errcheck
	if tools := runtime.ListTools(executiontest.Context(t)); len(tools) != 0 {
		t.Fatalf("legacy skill exposed tools: %+v", tools)
	}
	if _, err := runtime.CallTool(executiontest.Context(t), "local", nil); err == nil {
		t.Fatal("legacy skill tool unexpectedly callable")
	}
}

type blockingCloseMCPClient struct {
	release chan struct{}
}

func (c *blockingCloseMCPClient) ListTools(context.Context) ([]service.Tool, error) { return nil, nil }
func (c *blockingCloseMCPClient) CallTool(context.Context, string, map[string]any) (string, error) {
	return "", nil
}
func (c *blockingCloseMCPClient) Close() error {
	<-c.release
	return nil
}

func TestMCPRuntimeCloseIsBounded(t *testing.T) {
	client := &blockingCloseMCPClient{release: make(chan struct{})}
	runtime := newMCPRuntime()
	runtime.addClient(context.Background(), mcpClientLease{client: client, owned: true}, "blocking client")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := runtime.Close(ctx)
	close(client.release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
		t.Fatalf("Close took %v, want bounded cleanup", elapsed)
	}
}

func TestGatewayMCPCallRetainsUpstreamJSONRPCError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req service.MCPRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode upstream request: %v", err)
			return
		}
		switch req.Method {
		case "initialize":
			mcpResult(w, req.ID, map[string]any{
				"protocolVersion": "2025-03-26",
				"serverInfo":      map[string]string{"name": "fake", "version": "1"},
			})
		case "notifications/initialized", "notifications/cancelled":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			mcpResult(w, req.ID, map[string]any{"tools": []service.Tool{{Name: "generate"}}})
		case "tools/call":
			mcpError(w, req.ID, -32099, "upstream quota exhausted")
		default:
			t.Errorf("unexpected upstream method %q", req.Method)
		}
	}))
	defer upstream.Close()

	s := &Server{}
	req := service.MCPRequest{
		Jsonrpc: "2.0",
		ID:      42,
		Method:  "tools/call",
		Params:  map[string]any{"name": "generate", "arguments": map[string]any{}},
	}
	httpReq := httptest.NewRequest(http.MethodPost, "/gateway/v1/mcp/test", nil)
	recorder := httptest.NewRecorder()
	s.gwGenMCPCallTool(recorder, httpReq, req, &service.MCPServer{Config: service.MCPServerConfig{
		MCPUpstreams: []service.MCPUpstream{{URL: upstream.URL}},
	}})

	var response service.MCPResponse
	if err := json.NewDecoder(recorder.Body).Decode(&response); err != nil {
		t.Fatalf("decode gateway response: %v", err)
	}
	if recorder.Code != http.StatusOK || response.Jsonrpc != "2.0" || response.ID != 42 {
		t.Fatalf("gateway response = status %d, %#v", recorder.Code, response)
	}
	if response.Error == nil || response.Error.Code != -32000 || !strings.Contains(response.Error.Message, "upstream quota exhausted") {
		t.Fatalf("gateway error = %#v, want retained upstream JSON-RPC failure", response.Error)
	}
}

// Two distinct servers exposing the same tool: every copy is qualified and
// reaches only its own server, whatever order the sources are configured
// or discovered in; the plain name names no server.
func TestMCPRuntimeDistinctServersSharingAToolName(t *testing.T) {
	for _, order := range [][2]string{{"prod", "staging"}, {"staging", "prod"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			clients := map[string]*fakeRuntimeMCPClient{
				"prod":    {tools: []service.Tool{{Name: "dataport_query"}, {Name: "prod_only"}}, callResult: "prod db"},
				"staging": {tools: []service.Tool{{Name: "dataport_query"}}, callResult: "staging db"},
			}
			runtime := newMCPRuntime()
			runtime.addTool(service.Tool{Name: "local_tool"}, "MCP inline tool", func(context.Context, map[string]any) (string, error) { return "local", nil })
			for _, name := range order {
				client := clients[name]
				source := fmt.Sprintf("MCP upstream %q", "https://dataport-"+name+".example/mcp")
				runtime.labels[source] = "dataport-" + name
				runtime.addClientSource(source, func(context.Context) (mcpClientLease, error) {
					return mcpClientLease{client: client, owned: true}, nil
				})
			}
			defer runtime.Close(context.Background()) //nolint:errcheck

			// Calling a qualified name before listing discovers every source.
			got, err := runtime.CallTool(context.Background(), "dataport-staging__dataport_query", nil)
			if err != nil || got != "staging db" {
				t.Fatalf("staging call = %q, %v", got, err)
			}
			names := map[string]bool{}
			for _, tool := range runtime.ListTools(context.Background()) {
				names[tool.Name] = true
			}
			for _, want := range []string{"local_tool", "prod_only", "dataport-prod__dataport_query", "dataport-staging__dataport_query"} {
				if !names[want] {
					t.Fatalf("tools %v lack %q", names, want)
				}
			}
			if names["dataport_query"] {
				t.Fatal("the shared plain name must not be advertised")
			}
			if got, err := runtime.CallTool(context.Background(), "dataport-prod__dataport_query", nil); err != nil || got != "prod db" {
				t.Fatalf("prod call = %q, %v", got, err)
			}
			if got, err := runtime.CallTool(context.Background(), "prod_only", nil); err != nil || got != "prod db" {
				t.Fatalf("prod_only = %q, %v", got, err)
			}
			_, err = runtime.CallTool(context.Background(), "dataport_query", nil)
			if err == nil || !strings.Contains(err.Error(), "dataport-prod__dataport_query") {
				t.Fatalf("plain call err = %v, want the qualified alternatives", err)
			}
			if len(clients["prod"].calls) != 2 || len(clients["staging"].calls) != 1 {
				t.Fatalf("calls prod=%v staging=%v", clients["prod"].calls, clients["staging"].calls)
			}
			for _, c := range clients {
				for _, call := range c.calls {
					if call != "dataport_query" && call != "prod_only" {
						t.Fatalf("server got exposed name %q, want its own name", call)
					}
				}
			}
		})
	}
}

// A configured tool keeps its plain name; a server tool of the same name is
// qualified. A qualified name keeps working when the other server is down.
func TestMCPRuntimeConfiguredToolKeepsItsName(t *testing.T) {
	upstream := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "search"}}, callResult: "remote"}
	runtime := newMCPRuntime()
	runtime.addTool(service.Tool{Name: "search"}, "HTTP tool", func(context.Context, map[string]any) (string, error) { return "http", nil })
	runtime.addClient(context.Background(), mcpClientLease{client: upstream, owned: true}, `MCP upstream "https://search.example/mcp"`)
	defer runtime.Close(context.Background()) //nolint:errcheck

	if got, err := runtime.CallTool(context.Background(), "search", nil); err != nil || got != "http" {
		t.Fatalf("search = %q, %v", got, err)
	}
	if got, err := runtime.CallTool(context.Background(), "search_example__search", nil); err != nil || got != "remote" {
		t.Fatalf("qualified = %q, %v", got, err)
	}

	alone := newMCPRuntime()
	alone.addClient(context.Background(), mcpClientLease{client: upstream, owned: true}, `MCP upstream "https://search.example/mcp"`)
	if got, err := alone.CallTool(context.Background(), "search_example__search", nil); err != nil || got != "remote" {
		t.Fatalf("alias without a collision = %q, %v", got, err)
	}
	if tools := alone.Tools(); len(tools) != 1 || tools[0].Name != "search" {
		t.Fatalf("tools = %+v, want the plain name", tools)
	}
}

func TestMCPToolNameHelpers(t *testing.T) {
	if got := mcpToolPrefix(" My  Dataport (prod)! "); got != "my_dataport_prod" {
		t.Fatalf("prefix = %q", got)
	}
	long := mcpQualifiedToolName("a-very-long-server-prefix-that-goes-on", "and_an_even_longer_tool_name_that_overflows")
	if len(long) > 64 || !strings.HasPrefix(long, "a-very-long-server-prefix-that-goes-on__") {
		t.Fatalf("long name = %q (%d)", long, len(long))
	}
	plan := planMCPToolNames([]mcpNameGroup{
		{Key: "a", Label: "dataport", Tools: []string{"q"}},
		{Key: "b", Label: "dataport", Tools: []string{"q"}},
	})
	if plan.Names["a"]["q"] != "dataport__q" || plan.Names["b"]["q"] != "dataport2__q" {
		t.Fatalf("plan = %+v", plan.Names)
	}
}

// Through the set builder: two upstreams serving dataport_query are named by
// their hosts in either configuration order; the same upstream listed twice
// stays one server under the plain name.
func TestMCPSetRuntimeQualifiesSharedUpstreamTools(t *testing.T) {
	for _, urls := range [][]string{
		{"https://prod.dataport.example/mcp", "https://staging.dataport.example/mcp"},
		{"https://staging.dataport.example/mcp", "https://prod.dataport.example/mcp"},
	} {
		var upstreams []service.MCPUpstream
		for _, u := range urls {
			upstreams = append(upstreams, service.MCPUpstream{URL: u})
		}
		s := &Server{mcpSetStore: &runtimeMCPSetStore{set: &service.MCPSet{Name: "data", Config: service.MCPServerConfig{MCPUpstreams: upstreams}}}}
		builder := s.newMCPRuntimeBuilder()
		builder.acquireUpstream = func(_ context.Context, u service.MCPUpstream) (mcpClientLease, error) {
			return mcpClientLease{client: &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "dataport_query"}}, callResult: u.URL}, owned: true}, nil
		}
		runtime, err := builder.buildSet(executiontest.Context(t), "data")
		if err != nil {
			t.Fatal(err)
		}
		for _, host := range []string{"prod", "staging"} {
			name := host + "_dataport_example__dataport_query"
			got, err := runtime.CallTool(executiontest.Context(t), name, nil)
			if err != nil || got != "https://"+host+".dataport.example/mcp" {
				t.Fatalf("order %v: %s = %q, %v", urls, name, got, err)
			}
		}
		runtime.Close(context.Background()) //nolint:errcheck
	}

	same := service.MCPUpstream{URL: "https://dataport.example/mcp"}
	s := &Server{mcpSetStore: &runtimeMCPSetStore{set: &service.MCPSet{Name: "data", Config: service.MCPServerConfig{MCPUpstreams: []service.MCPUpstream{same, same}}}}}
	builder := s.newMCPRuntimeBuilder()
	builder.acquireUpstream = func(context.Context, service.MCPUpstream) (mcpClientLease, error) {
		return mcpClientLease{client: &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "dataport_query"}}, callResult: "ok"}, owned: true}, nil
	}
	runtime, err := builder.buildSet(executiontest.Context(t), "data")
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(context.Background()) //nolint:errcheck
	if tools := runtime.ListTools(executiontest.Context(t)); len(tools) != 1 || tools[0].Name != "dataport_query" {
		t.Fatalf("tools = %+v, want one plain name for one server", tools)
	}
}
