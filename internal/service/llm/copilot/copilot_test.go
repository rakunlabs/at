package copilot

import (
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

type fakeCopilot struct {
	t *testing.T
	// exchangeStatus is the token endpoint's status; 200 issues "cop-token".
	exchangeStatus int

	mu        sync.Mutex
	exchanges int
	calls     []fakeCall
}

type fakeCall struct {
	path   string
	auth   string
	apiKey string
	header http.Header
	body   map[string]any
}

func (f *fakeCopilot) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tokenPath:
			f.mu.Lock()
			f.exchanges++
			f.mu.Unlock()
			if r.Header.Get("Authorization") != "token gho_test" {
				f.t.Errorf("exchange authorization = %q", r.Header.Get("Authorization"))
			}
			if f.exchangeStatus != http.StatusOK {
				w.WriteHeader(f.exchangeStatus)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "cop-token", "expires_at": 4102444800})
			return
		case userPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"chat_enabled": true, "copilot_plan": "business"})
			return
		}
		body := map[string]any{}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		f.mu.Lock()
		f.calls = append(f.calls, fakeCall{path: r.URL.Path, auth: r.Header.Get("Authorization"), apiKey: r.Header.Get("X-Api-Key"), header: r.Header.Clone(), body: body})
		f.mu.Unlock()
		switch r.URL.Path {
		case "/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{
				{"id": "gpt-4.1", "supported_endpoints": []string{"/chat/completions"}, "capabilities": map[string]any{"type": "chat"}},
				{"id": "gpt-6-luna", "supported_endpoints": []string{"/chat/completions", "/responses"}, "capabilities": map[string]any{"type": "chat"}},
				{"id": "claude-opus-5", "supported_endpoints": []string{"/chat/completions", "/v1/messages"}, "capabilities": map[string]any{"type": "chat"}},
				{"id": "text-embedding-3-small", "capabilities": map[string]any{"type": "embeddings"}},
				{"id": "old-model", "policy": map[string]any{"state": "disabled"}, "capabilities": map[string]any{"type": "chat"}},
				{"id": "pending-model", "policy": map[string]any{"state": "unconfigured"}, "capabilities": map[string]any{"type": "chat"}},
				{"id": 42},
			}})
		case "/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": "chat ok"}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
			})
		case "/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"responses ok\"}\n\n"+
				"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":4,\"output_tokens\":2,\"total_tokens\":6}}}\n\n")
		case "/v1/messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": "message", "role": "assistant", "stop_reason": "end_turn",
				"content": []map[string]any{{"type": "text", "text": "messages ok"}},
				"usage":   map[string]any{"input_tokens": 5, "output_tokens": 2},
			})
		default:
			http.NotFound(w, r)
		}
	})
}

func newTestProvider(t *testing.T, f *fakeCopilot, token string) *Provider {
	t.Helper()
	server := httptest.NewServer(f.handler())
	t.Cleanup(server.Close)
	p, err := New(Config{
		GitHubToken: token, Model: "gpt-4.1", BaseURL: server.URL + "/chat/completions?api-version=2025-04-01",
		// The old preset saved this header; it must not replace a stream's Accept.
		ExtraHeaders: map[string]string{"Accept": "application/vnd.github+json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p.auth.githubAPI = server.URL
	return p
}

func TestProviderRoutesEachModelToItsEndpoint(t *testing.T) {
	f := &fakeCopilot{t: t, exchangeStatus: http.StatusOK}
	p := newTestProvider(t, f, "gho_test")
	ctx := context.Background()
	user := []service.Message{{Role: "user", Content: "hi"}}

	for model, want := range map[string]string{"gpt-4.1": "chat ok", "gpt-6-luna": "responses ok", "claude-opus-5": "messages ok"} {
		resp, err := p.Chat(ctx, model, user, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		if resp.Content != want {
			t.Fatalf("%s: content = %q, want %q", model, resp.Content, want)
		}
	}

	paths := map[string]fakeCall{}
	for _, c := range f.calls {
		paths[c.path] = c
	}
	for _, path := range []string{"/chat/completions", "/responses", "/v1/messages"} {
		call, ok := paths[path]
		if !ok {
			t.Fatalf("no request to %s", path)
		}
		if call.auth != "Bearer cop-token" || call.apiKey != "" {
			t.Errorf("%s: authorization %q, x-api-key %q", path, call.auth, call.apiKey)
		}
		for _, h := range []string{"Copilot-Integration-Id", "Editor-Version", "X-Github-Api-Version"} {
			if call.header.Get(h) == "" {
				t.Errorf("%s: missing %s", path, h)
			}
		}
		if call.header.Get("X-Initiator") != "user" {
			t.Errorf("%s: X-Initiator = %q", path, call.header.Get("X-Initiator"))
		}
	}
	if got := paths["/responses"].header.Get("Accept"); got != "text/event-stream" {
		t.Errorf("responses Accept = %q", got)
	}
	if paths["/responses"].body["store"] != false {
		t.Errorf("responses request must be stateless: %#v", paths["/responses"].body)
	}
	if _, has := paths["/chat/completions"].body["prompt_cache_key"]; has {
		t.Error("Copilot does not take prompt_cache_key")
	}
	if f.exchanges != 1 {
		t.Errorf("token exchanged %d times, want 1 (cached)", f.exchanges)
	}
}

func TestProviderFallsBackToGitHubTokenWhenExchangeIsRefused(t *testing.T) {
	f := &fakeCopilot{t: t, exchangeStatus: http.StatusNotFound}
	p := newTestProvider(t, f, "gho_test")
	if _, err := p.Chat(context.Background(), "gpt-4.1", []service.Message{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	last := f.calls[len(f.calls)-1]
	if last.auth != "Bearer gho_test" {
		t.Fatalf("authorization = %q, want the GitHub token", last.auth)
	}
}

func TestFineGrainedTokenSkipsExchange(t *testing.T) {
	f := &fakeCopilot{t: t, exchangeStatus: http.StatusOK}
	p := newTestProvider(t, f, "github_pat_abc")
	if _, err := p.Chat(context.Background(), "gpt-4.1", []service.Message{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if f.exchanges != 0 {
		t.Fatalf("exchange called %d times for a fine-grained PAT", f.exchanges)
	}
	if got := f.calls[len(f.calls)-1].auth; got != "Bearer github_pat_abc" {
		t.Fatalf("authorization = %q", got)
	}
}

func TestProviderListsModelsByCapability(t *testing.T) {
	f := &fakeCopilot{t: t, exchangeStatus: http.StatusOK}
	p := newTestProvider(t, f, "gho_test")
	chat, err := p.Models(context.Background(), "chat")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(chat, ","); got != "claude-opus-5,gpt-4.1,gpt-6-luna,pending-model" {
		t.Fatalf("chat models = %s", got)
	}
	embeddings, _ := p.Models(context.Background(), "embeddings")
	if len(embeddings) != 1 || embeddings[0] != "text-embedding-3-small" {
		t.Fatalf("embedding models = %v", embeddings)
	}
}

func TestGatewayMessagesReachClaudeAsBlocks(t *testing.T) {
	f := &fakeCopilot{t: t, exchangeStatus: http.StatusOK}
	p := newTestProvider(t, f, "gho_test")
	messages := []service.Message{
		{Role: "system", Content: map[string]any{"role": "system", "content": "be brief"}},
		{Role: "user", Content: map[string]any{"role": "user", "content": "hi"}},
		{Role: "assistant", Content: map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "look", "arguments": `{"q":"x"}`}}}}},
		{Role: "tool", Content: map[string]any{"role": "tool", "tool_call_id": "c1", "content": "found"}},
	}
	if _, err := p.Chat(context.Background(), "claude-opus-5", messages, nil, nil); err != nil {
		t.Fatal(err)
	}
	var call fakeCall
	for _, c := range f.calls {
		if c.path == "/v1/messages" {
			call = c
		}
	}
	if call.body["system"] == nil {
		t.Fatalf("system prompt was not moved to the system field: %#v", call.body)
	}
	if call.header.Get("X-Initiator") != "agent" {
		t.Errorf("a tool-result turn is an agent follow-up, got %q", call.header.Get("X-Initiator"))
	}
	msgs, _ := call.body["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %#v", msgs)
	}
}

func TestAPIRoot(t *testing.T) {
	tests := []struct {
		in, want string
		follow   bool
	}{
		{"", DefaultAPIURL, true},
		{"https://api.githubcopilot.com/chat/completions?api-version=2025-04-01", DefaultAPIURL, true},
		{"https://api.business.githubcopilot.com/responses", "https://api.business.githubcopilot.com", false},
		{"https://relay.example.com/copilot/chat/completions", "https://relay.example.com/copilot", false},
		{"https://copilot-api.acme.ghe.com/", "https://copilot-api.acme.ghe.com", false},
	}
	for _, tt := range tests {
		got, follow, err := APIRoot(tt.in)
		if err != nil || got != tt.want || follow != tt.follow {
			t.Errorf("APIRoot(%q) = %q, %v, %v; want %q, %v", tt.in, got, follow, err, tt.want, tt.follow)
		}
	}
}

func TestFallbackEndpoint(t *testing.T) {
	for model, want := range map[string]Endpoint{
		"claude-sonnet-5":  EndpointMessages,
		"gpt-5.5":          EndpointResponses,
		"gpt-5-mini":       EndpointChat,
		"gpt-5.3-codex":    EndpointResponses,
		"grok-code-fast-1": EndpointResponses,
		"gpt-4.1":          EndpointChat,
		"gemini-3.5-pro":   EndpointChat,
	} {
		if got := FallbackEndpoint(model); got != want {
			t.Errorf("FallbackEndpoint(%q) = %s, want %s", model, got, want)
		}
	}
}

func TestCleanEndpointRejectsForeignHosts(t *testing.T) {
	for raw, want := range map[string]string{
		"https://api.individual.githubcopilot.com/": "https://api.individual.githubcopilot.com",
		"https://copilot-api.acme.ghe.com":          "https://copilot-api.acme.ghe.com",
		"https://evil.example.com":                  "",
		"http://api.githubcopilot.com":              "",
	} {
		if got := cleanEndpoint(raw); got != want {
			t.Errorf("cleanEndpoint(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestAnthropicMessagesGroupsParallelToolResults(t *testing.T) {
	out := anthropicMessages([]service.Message{
		{Role: "user", Content: map[string]any{"role": "user", "content": "hi"}},
		{Role: "assistant", Content: map[string]any{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "a", "type": "function", "function": map[string]any{"name": "x", "arguments": "{}"}},
			map[string]any{"id": "b", "type": "function", "function": map[string]any{"name": "x", "arguments": "{}"}},
		}}},
		{Role: "tool", Content: map[string]any{"role": "tool", "tool_call_id": "a", "content": "1"}},
		{Role: "tool", Content: map[string]any{"role": "tool", "tool_call_id": "b", "content": "2"}},
	})
	if len(out) != 3 {
		t.Fatalf("messages = %d, want user, assistant, one user with both results: %#v", len(out), out)
	}
	results, _ := out[2].Content.([]service.ContentBlock)
	if len(results) != 2 || results[0].ToolUseID != "a" || results[1].ToolUseID != "b" {
		t.Fatalf("tool results = %#v", out[2].Content)
	}
}

func TestMessagesRouteCapsOutputAtModelLimit(t *testing.T) {
	f := &fakeCopilot{t: t, exchangeStatus: http.StatusOK}
	p := newTestProvider(t, f, "gho_test")
	p.catalog = NewCatalog(func(context.Context) ([]Model, error) {
		m := Model{ID: "claude-small", SupportedEndpoints: []string{"/v1/messages"}}
		m.Capabilities.Limits.MaxOutputTokens = 8192
		return []Model{m}, nil
	}, catalogTTL)
	if _, err := p.Chat(context.Background(), "claude-small", []service.Message{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	last := f.calls[len(f.calls)-1]
	if last.path != "/v1/messages" || last.body["max_tokens"] != float64(8192) {
		t.Fatalf("max_tokens = %v on %s", last.body["max_tokens"], last.path)
	}
}

func TestLargeBodiesStreamUnchanged(t *testing.T) {
	body := strings.Repeat("x", 100)
	req, _ := http.NewRequest(http.MethodPost, "https://example.com", strings.NewReader(body))
	if got := readBody(req, 10); got != nil {
		t.Fatalf("over-limit body buffered: %d bytes", len(got))
	}
	rest, _ := io.ReadAll(req.Body)
	if string(rest) != body {
		t.Fatalf("body after inspection = %d bytes, want the full %d", len(rest), len(body))
	}
}
