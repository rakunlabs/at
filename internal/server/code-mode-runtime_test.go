package server

import (
	"context"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestSearchCodeModeTools(t *testing.T) {
	tools := []service.Tool{
		{Name: "github_search_issues", Description: "Search issues in a repository."},
		{Name: "github_create_issue", Description: "Open a new issue."},
		{Name: "jira_search", Description: "Search Jira tickets with JQL."},
		{Name: "send_mail", Description: "Send an email."},
	}
	names := func(got []service.Tool) string {
		out := make([]string, len(got))
		for i, tool := range got {
			out[i] = tool.Name
		}
		return strings.Join(out, ",")
	}
	tests := []struct {
		name, query string
		limit       int
		want        string
	}{
		{name: "name words outrank description words", query: "search issues", limit: 10, want: "github_search_issues,jira_search"},
		{name: "whole query in the name wins", query: "jira_search", limit: 10, want: "jira_search,github_search_issues"},
		{name: "no match is left out", query: "calendar", limit: 10, want: ""},
		{name: "empty query lists by name", query: "", limit: 2, want: "github_create_issue,github_search_issues"},
		{name: "limit", query: "issue", limit: 1, want: "github_create_issue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := names(searchCodeModeTools(tools, tt.query, tt.limit)); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// searchTools returns a tool's output schema, and nested calls ask MCP
// clients for structured results.
func TestCodeModeOutputSchemaAndStructuredResults(t *testing.T) {
	var structured bool
	toolset := &service.CodeModeToolset{
		Tools: []service.Tool{{Name: "weather", OutputSchema: map[string]any{"type": "object"}}},
		Call: func(ctx context.Context, _ string, _ map[string]any) (string, error) {
			structured = service.PreferStructuredResults(ctx)
			return `{"temp": 21}`, nil
		},
	}
	got, err := runCodeMode(context.Background(), `const s = searchTools("weather")[0]; const r = await tools.weather({}); return s.output_schema.type + ":" + r.temp;`, toolset, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != "object:21" || !structured {
		t.Fatalf("got %q, structured=%v", got, structured)
	}
}

// code_execute called through an MCP runtime (a gateway MCP server or an MCP
// set) reaches every tool the runtime serves, including lazily discovered
// upstreams, and each nested call is routed like a direct tools/call.
func TestMCPRuntimeServesCodeExecute(t *testing.T) {
	s := &Server{}
	upstream := &fakeRuntimeMCPClient{tools: []service.Tool{{Name: "remote_echo"}}, callResult: `{"echoed": true}`}

	runtime := newMCPRuntime()
	runtime.addSource("upstream", func(ctx context.Context) ([]mcpDiscoveredTool, error) {
		return runtime.discoverClient(ctx, mcpClientLease{client: upstream, owned: true}, "upstream")
	})
	runtime.addTool(service.Tool{Name: "local_add"}, "inline", func(context.Context, map[string]any) (string, error) {
		return "3", nil
	})
	runtime.addTool(service.Tool{Name: codeModeToolName}, "builtin", func(ctx context.Context, args map[string]any) (string, error) {
		return s.execCodeExecute(ctx, args)
	})

	got, err := runtime.CallTool(context.Background(), codeModeToolName, map[string]any{
		"code": `const [r, n] = await Promise.all([tools.remote_echo({}), tools.local_add({}), tools.local_add({}), tools.local_add({})]); return [r.echoed, n, typeof tools.code_execute].join(",");`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "true,3,undefined" {
		t.Fatalf("got %q", got)
	}
	if len(upstream.calls) != 1 || upstream.calls[0] != "remote_echo" {
		t.Fatalf("upstream calls = %v", upstream.calls)
	}
	if !service.PreferStructuredResults(upstream.callCtx) {
		t.Fatal("nested MCP calls should ask for structured results")
	}
}

// A surface that recorded its own toolset keeps it when its tools are served
// through a runtime.
func TestMCPRuntimeKeepsRecordedCodeModeToolset(t *testing.T) {
	s := &Server{}
	runtime := newMCPRuntime()
	runtime.addTool(service.Tool{Name: "runtime_only"}, "inline", func(context.Context, map[string]any) (string, error) { return "x", nil })
	runtime.addTool(service.Tool{Name: codeModeToolName}, "builtin", func(ctx context.Context, args map[string]any) (string, error) {
		return s.execCodeExecute(ctx, args)
	})
	ctx := service.ContextWithCodeModeTools(context.Background(), func(context.Context) (*service.CodeModeToolset, func(), error) {
		return &service.CodeModeToolset{Tools: []service.Tool{{Name: "recorded"}}, Call: func(context.Context, string, map[string]any) (string, error) { return "r", nil }}, nil, nil
	})
	got, err := runtime.CallTool(ctx, codeModeToolName, map[string]any{"code": `return Object.keys(tools).join();`})
	if err != nil {
		t.Fatal(err)
	}
	if got != "recorded" {
		t.Fatalf("got %q", got)
	}
}

type fixedTokenUsage struct{ total int64 }

func (f *fixedTokenUsage) RecordUsage(context.Context, string, string, service.Usage) error {
	return nil
}
func (f *fixedTokenUsage) GetTokenUsage(context.Context, string) ([]service.TokenUsage, error) {
	return nil, nil
}
func (f *fixedTokenUsage) GetTokenTotalUsage(context.Context, string) (int64, error) {
	return f.total, nil
}
func (f *fixedTokenUsage) ResetTokenUsage(context.Context, string) error { return nil }

// Over the gateway MCP endpoint a script's nested calls re-check the API
// token's budget, so a script cannot keep spending once it is used up.
func TestCodeModeGatewayTokenBudget(t *testing.T) {
	usage := &fixedTokenUsage{}
	s := &Server{tokenUsageStore: usage}
	token := &service.APIToken{ID: "tok"}
	token.TotalTokenLimit.Valid, token.TotalTokenLimit.V = true, 100
	ctx := contextWithGatewayToken(context.Background(), token)

	calls := 0
	ctx = service.ContextWithCodeModeTools(ctx, func(context.Context) (*service.CodeModeToolset, func(), error) {
		return &service.CodeModeToolset{Tools: []service.Tool{{Name: "spend"}}, Call: func(context.Context, string, map[string]any) (string, error) {
			calls++
			usage.total += 60
			return "ok", nil
		}}, nil, nil
	})
	got, err := s.execCodeExecute(ctx, map[string]any{"code": `const out = []; for (let i = 0; i < 4; i++) { try { out.push(await tools.spend({})); } catch (e) { out.push(e.message); } } return out.join();`})
	if err != nil {
		t.Fatal(err)
	}
	if got != "ok,ok,token usage limit exceeded,token usage limit exceeded" || calls != 2 {
		t.Fatalf("got %q after %d calls", got, calls)
	}
	if err := s.gatewayMCPTokenLimit(ctx); err == nil {
		t.Fatal("a direct gateway tool call must be refused too")
	}
	if err := s.gatewayMCPTokenLimit(context.Background()); err != nil {
		t.Fatalf("calls without an API token are not limited: %v", err)
	}
}
