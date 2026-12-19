package antropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/agentloop"
)

// findToolUseBlocks walks a marshalled messages payload and returns every
// tool_use content block as a map.
func findToolUseBlocks(t *testing.T, messages []service.Message) []map[string]any {
	t.Helper()
	raw, err := json.Marshal(messages)
	if err != nil {
		t.Fatalf("marshal messages: %v", err)
	}
	var back []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal messages: %v", err)
	}
	var out []map[string]any
	for _, m := range back {
		// Content can be a string or a []any
		var asSlice []map[string]any
		if err := json.Unmarshal(m.Content, &asSlice); err != nil {
			continue
		}
		for _, b := range asSlice {
			if b["type"] == "tool_use" {
				out = append(out, b)
			}
		}
	}
	return out
}

// TestToolUseBlocksAfterMergeKeepInput guards against the regression where
// two consecutive assistant messages with tool_use content blocks got merged
// via mergeConsecutiveMessages. The merge path stored raw service.ContentBlock
// structs into a []any; convertContent's []any branch only normalized
// map[string]any entries; and Go's json.Marshal dropped the empty
// Input map via omitempty — producing a wire payload whose tool_use
// block lacked "input", which MiniMax/Anthropic reject with
//
//	"invalid function arguments json string" (error 2013).
func TestToolUseBlocksAfterMergeKeepInput(t *testing.T) {
	msgs := []service.Message{
		{Role: "user", Content: "hi"},
		{
			Role: "assistant",
			Content: []service.ContentBlock{
				{Type: "text", Text: "calling tool"},
				{Type: "tool_use", ID: "call_a", Name: "do_thing", Input: nil},
			},
		},
		// Adjacent second assistant message — triggers the merge path.
		{
			Role: "assistant",
			Content: []service.ContentBlock{
				{Type: "tool_use", ID: "call_b", Name: "other_thing", Input: map[string]any{}},
			},
		},
	}

	merged := mergeConsecutiveMessages(msgs)
	for i := range merged {
		merged[i].Content = convertContent(merged[i].Content)
	}

	blocks := findToolUseBlocks(t, merged)
	if len(blocks) != 2 {
		t.Fatalf("expected 2 tool_use blocks, got %d (payload: %+v)", len(blocks), merged)
	}
	for _, b := range blocks {
		if _, has := b["input"]; !has {
			t.Errorf("tool_use block %v is missing required \"input\" field", b)
		}
	}
}

func TestProxyOAuthPreservesQueryAndAddsBeta(t *testing.T) {
	var gotQuery string
	var gotAuth string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","content":[],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)

	p, err := New("", "claude-3-5-sonnet", srv.URL, "", false, WithTokenSource(NewStaticTokenSource("oauth-token")))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/gateway/v1/providers/anthropic/v1/messages?foo=bar", strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[]}`))
	rec := httptest.NewRecorder()

	if err := p.Proxy(rec, req, "/v1/messages"); err != nil {
		t.Fatalf("Proxy() error = %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(gotQuery, "foo=bar") {
		t.Fatalf("query = %q, want foo=bar", gotQuery)
	}
	if !strings.Contains(gotQuery, "beta=true") {
		t.Fatalf("query = %q, want beta=true", gotQuery)
	}
	if gotAuth != "Bearer oauth-token" {
		t.Fatalf("Authorization = %q, want Bearer oauth-token", gotAuth)
	}
}

func TestOAuthRetriesWithRequiredClaudeCodeVersion(t *testing.T) {
	t.Cleanup(func() { learnedClaudeCodeVersion.Store("") })
	learnedClaudeCodeVersion.Store("")

	for _, stream := range []bool{false, true} {
		learnedClaudeCodeVersion.Store("")
		var agents []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			agents = append(agents, r.Header.Get("User-Agent"))
			w.Header().Set("Content-Type", "application/json")
			if !strings.Contains(r.Header.Get("User-Agent"), "9.0.0") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"Claude Code ` + claudeCodeCLIVersion + ` does not support this model; version 9.0.0 or newer is required. Run 'claude update', or update the Claude desktop app, then try again."}}`))
				return
			}
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"type\":\"content_block_start\",\"content_block\":{\"type\":\"text\"}}\n\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n"))
				return
			}
			_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
		}))

		p, err := New("", "claude-fable-9", srv.URL, "", false, WithTokenSource(NewStaticTokenSource("oauth-token")))
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		msgs := []service.Message{{Role: "user", Content: "hi"}}
		var content string
		if stream {
			ch, _, err := p.ChatStream(context.Background(), "", msgs, nil, nil)
			if err != nil {
				t.Fatalf("ChatStream() error = %v", err)
			}
			for chunk := range ch {
				if chunk.Error != nil {
					t.Fatalf("stream chunk error = %v", chunk.Error)
				}
				content += chunk.Content
			}
		} else {
			resp, err := p.Chat(context.Background(), "", msgs, nil, nil)
			if err != nil {
				t.Fatalf("Chat() error = %v", err)
			}
			content = resp.Content
		}
		srv.Close()

		if content != "ok" || len(agents) != 2 {
			t.Fatalf("stream=%v: content=%q requests=%v", stream, content, agents)
		}
		if !strings.Contains(agents[1], "claude-cli/9.0.0 ") {
			t.Fatalf("stream=%v: retry User-Agent = %q", stream, agents[1])
		}
	}
}

func TestThinkingToolUseRoundTripOAuth(t *testing.T) {
	var requestBodies [][]byte
	call := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		requestBodies = append(requestBodies, body)
		call++
		w.Header().Set("Content-Type", "application/json")
		if call == 1 {
			_, _ = w.Write([]byte(`{
				"type":"message",
				"content":[
					{"type":"thinking","thinking":"I should look this up.","signature":"signed-thinking-state"},
					{"type":"tool_use","id":"tool-1","name":"mcp_Lookup","input":{"query":"status"}}
				],
				"stop_reason":"tool_use",
				"usage":{"input_tokens":10,"output_tokens":5}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":12,"output_tokens":2}}`))
	}))
	t.Cleanup(srv.Close)

	p, err := New("", "claude-sonnet-4-6", srv.URL, "", false, WithTokenSource(NewStaticTokenSource("oauth-token")))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tools := []service.Tool{{
		Name: "lookup", Description: "Look up a value",
		InputSchema: map[string]any{"type": "object"},
	}}
	messages := []service.Message{{Role: "user", Content: "check status"}}
	resp, err := p.Chat(context.Background(), "claude-sonnet-4-6", messages, tools, nil)
	if err != nil {
		t.Fatalf("first Chat: %v", err)
	}
	if resp.ReasoningContent != "I should look this up." || resp.ReasoningSignature != "signed-thinking-state" {
		t.Fatalf("normalized reasoning = content %q signature %q", resp.ReasoningContent, resp.ReasoningSignature)
	}

	messages = append(messages, agentloop.AssistantMessage(resp))
	messages = append(messages, service.Message{Role: "user", Content: []service.ContentBlock{{
		Type: "tool_result", ToolUseID: "tool-1", Content: "green",
	}}})
	if _, err := p.Chat(context.Background(), "claude-sonnet-4-6", messages, tools, nil); err != nil {
		t.Fatalf("second Chat: %v", err)
	}
	if len(requestBodies) != 2 {
		t.Fatalf("request count = %d, want 2", len(requestBodies))
	}

	second := string(requestBodies[1])
	for _, want := range []string{
		`"thinking":{"type":"adaptive"}`,
		`{"signature":"signed-thinking-state","thinking":"I should look this up.","type":"thinking"}`,
		`"name":"mcp_Lookup"`,
		`"tool_use_id":"tool-1"`,
	} {
		if !strings.Contains(second, want) {
			t.Fatalf("second request missing %s: %s", want, second)
		}
	}
	if strings.Contains(second, `{"text":"I should look this up.","type":"thinking"}`) {
		t.Fatalf("thinking replayed with malformed text field: %s", second)
	}
}

func TestConvertContentDropsUnsignedThinking(t *testing.T) {
	content := convertContent([]service.ContentBlock{
		{Type: "thinking", Thinking: "cannot be verified"},
		{Type: "text", Text: "safe answer"},
	})
	encoded, err := json.Marshal(content)
	if err != nil {
		t.Fatalf("marshal converted content: %v", err)
	}
	if strings.Contains(string(encoded), `"type":"thinking"`) {
		t.Fatalf("unsigned thinking survived conversion: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"text":"safe answer"`) {
		t.Fatalf("text block was lost: %s", encoded)
	}
}

// TestToolUseBlocksNoMergeKeepInput covers the non-merge path where
// convertContent's []service.ContentBlock branch runs directly.
func TestToolUseBlocksNoMergeKeepInput(t *testing.T) {
	msgs := []service.Message{
		{Role: "user", Content: "hi"},
		{
			Role: "assistant",
			Content: []service.ContentBlock{
				{Type: "tool_use", ID: "call_a", Name: "do_thing", Input: nil},
			},
		},
	}

	merged := mergeConsecutiveMessages(msgs)
	for i := range merged {
		merged[i].Content = convertContent(merged[i].Content)
	}

	blocks := findToolUseBlocks(t, merged)
	if len(blocks) != 1 {
		t.Fatalf("expected 1 tool_use block, got %d", len(blocks))
	}
	if _, has := blocks[0]["input"]; !has {
		t.Errorf("tool_use block %v is missing required \"input\" field", blocks[0])
	}
}

// TestBuildRequestBodyDropsAdjacencyOrphanToolUse guards against the
// regression where mergeConsecutiveMessages collapses two adjacent
// assistant messages — leaving an assistant tool_use block whose
// matching tool_result is no longer in the immediately next user
// message. Anthropic rejects this with
//
//	"tool_use ids were found without tool_result blocks immediately
//	 after... tool_use block must have a corresponding tool_result
//	 block in the next message"
//
// The fix runs loopgov.RepairToolPairs *after* the merge so adjacency
// orphans created by the merge are pruned before the request goes out.
//
// We exercise the static-API-key path (tokenSource = nil) because the
// OAuth-only wire repair (transformAnthropicSystem) does NOT run here
// — proving the post-merge in-memory pass is what catches the bug.
func TestBuildRequestBodyDropsAdjacencyOrphanToolUse(t *testing.T) {
	p := &Provider{
		MaxTokens: 1024,
	}

	// Conversation shape: user → assistant(tool_use) → assistant(text)
	// → user(tool_result). After mergeConsecutiveMessages collapses
	// the two adjacent assistants, the merged assistant message
	// contains a tool_use whose matching tool_result is in the NEXT
	// message — that part looks fine globally. But the ordering of
	// the merge can interleave a non-tool_use block between the
	// tool_use and the user tool_result. More importantly, this test
	// constructs the case that mimics the production failure: the
	// loop governor dropped a user tool_result that used to sit
	// between the two assistants.
	msgs := []service.Message{
		{Role: "user", Content: "do things"},
		{
			Role: "assistant",
			Content: []service.ContentBlock{
				{Type: "tool_use", ID: "call_dropped", Name: "x", Input: map[string]any{}},
			},
		},
		// A second adjacent assistant message — triggers the merge
		// path. The matching tool_result for call_dropped never
		// arrives (was dropped by upstream windowing).
		{Role: "assistant", Content: "I gave up"},
	}

	body := p.buildRequestBody("claude-3-5-sonnet-latest", msgs, nil, nil)

	// Verify the outgoing payload contains NO tool_use blocks at all
	// (the only one was an adjacency orphan and must be dropped).
	bodyJSON, err := json.Marshal(body["messages"])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytesContainsString(bodyJSON, `"type":"tool_use"`) {
		t.Fatalf("orphan tool_use survived: %s", string(bodyJSON))
	}
}

// TestBuildRequestBodyDropsTrailingToolUse covers the simplest
// failure mode: the LAST message in the conversation is an assistant
// tool_use with no following user tool_result. Anthropic rejects
// this with the same "tool_use without tool_result" error.
func TestBuildRequestBodyDropsTrailingToolUse(t *testing.T) {
	p := &Provider{MaxTokens: 1024}

	msgs := []service.Message{
		{Role: "user", Content: "hi"},
		{
			Role: "assistant",
			Content: []service.ContentBlock{
				{Type: "text", Text: "let me try..."},
				{Type: "tool_use", ID: "call_dangling", Name: "x", Input: map[string]any{}},
			},
		},
	}

	body := p.buildRequestBody("claude-3-5-sonnet-latest", msgs, nil, nil)

	bodyJSON, err := json.Marshal(body["messages"])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytesContainsString(bodyJSON, `"type":"tool_use"`) {
		t.Fatalf("trailing orphan tool_use survived: %s", string(bodyJSON))
	}
	// The text block should still be there.
	if !bytesContainsString(bodyJSON, `let me try`) {
		t.Fatalf("expected text block to survive: %s", string(bodyJSON))
	}
}

func TestBuildRequestBodyPromptCachingOAuth(t *testing.T) {
	p := &Provider{
		MaxTokens:   1024,
		tokenSource: NewStaticTokenSource("oauth-token"),
	}
	messages := []service.Message{
		{Role: "system", Content: "stable agent instructions"},
		{Role: "user", Content: "first turn"},
		{Role: "assistant", Content: "working"},
		{Role: "user", Content: "latest turn"},
	}
	tools := []service.Tool{{
		Name:        "task_get",
		Description: "Get a task",
		InputSchema: map[string]any{"type": "object"},
	}}

	body := p.buildRequestBody("claude-sonnet-4-6", messages, tools, nil)
	bodyJSON, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}

	if got := strings.Count(string(bodyJSON), `"cache_control":{"type":"ephemeral"}`); got != 3 {
		t.Fatalf("cache marker count = %d, want 3; body=%s", got, bodyJSON)
	}
	if !bytesContainsString(bodyJSON, `"name":"mcp_Task_get"`) {
		t.Fatalf("OAuth tool transform missing: %s", bodyJSON)
	}
}

func TestBuildRequestBodyPromptCachingOAuthDisabled(t *testing.T) {
	p := &Provider{
		MaxTokens:             1024,
		tokenSource:           NewStaticTokenSource("oauth-token"),
		promptCachingDisabled: true,
	}

	body := p.buildRequestBody("claude-sonnet-4-6", []service.Message{
		{Role: "system", Content: "stable agent instructions"},
		{Role: "user", Content: "latest turn"},
	}, nil, nil)
	bodyJSON, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	if bytesContainsString(bodyJSON, `"cache_control"`) {
		t.Fatalf("cache marker present while disabled: %s", bodyJSON)
	}
}

// bytesContainsString is a small helper to keep the test asserts
// readable without pulling in another dep.
func bytesContainsString(b []byte, sub string) bool {
	return len(b) >= len(sub) && stringIndex(string(b), sub) >= 0
}

func stringIndex(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// TestBuildRequestBodyWebSearchServerTool verifies the synthetic
// `web_search` tool name is converted into Anthropic's server-side
// web_search_20250305 tool (and deduplicated), while regular tools keep
// the custom {name, description, input_schema} shape.
func TestBuildRequestBodyWebSearchServerTool(t *testing.T) {
	p := &Provider{MaxTokens: 1024}

	msgs := []service.Message{{Role: "user", Content: "what happened today?"}}
	tools := []service.Tool{
		{Name: "web_search", Description: "search the web", InputSchema: map[string]any{"type": "object"}},
		{Name: "__web_search", Description: "dup marker", InputSchema: map[string]any{"type": "object"}},
		{Name: "get_time", Description: "clock", InputSchema: map[string]any{"type": "object"}},
	}

	body := p.buildRequestBody("claude-sonnet-4-20250514", msgs, tools, nil)

	rawTools, ok := body["tools"].([]map[string]any)
	if !ok {
		t.Fatalf("tools has unexpected type %T", body["tools"])
	}
	if len(rawTools) != 2 {
		t.Fatalf("expected 2 tools (server tool deduped + get_time), got %d: %+v", len(rawTools), rawTools)
	}

	server := rawTools[0]
	if server["type"] != "web_search_20250305" || server["name"] != "web_search" {
		t.Errorf("expected server web_search tool first, got %+v", server)
	}
	if _, has := server["input_schema"]; has {
		t.Errorf("server tool must not carry input_schema: %+v", server)
	}

	custom := rawTools[1]
	if custom["name"] != "get_time" {
		t.Errorf("expected custom tool get_time, got %+v", custom)
	}
	if _, has := custom["input_schema"]; !has {
		t.Errorf("custom tool must carry input_schema: %+v", custom)
	}
}

// TestBuildRequestBodyWebSearchOAuthFallthrough verifies that under Claude
// Code OAuth (tokenSource != nil), a `web_search` tool is NOT converted into
// the server-side web_search_20250305 tool (which isn't provisioned on that
// scope) and instead passes through as a normal function tool the agent loop
// can dispatch.
func TestBuildRequestBodyWebSearchOAuthFallthrough(t *testing.T) {
	p := &Provider{MaxTokens: 1024, tokenSource: NewStaticTokenSource("oauth-tok")}

	msgs := []service.Message{{Role: "user", Content: "what happened today?"}}
	tools := []service.Tool{
		{Name: "web_search", Description: "search the web", InputSchema: map[string]any{"type": "object"}},
		{Name: "get_time", Description: "clock", InputSchema: map[string]any{"type": "object"}},
	}

	body := p.buildRequestBody("claude-sonnet-5", msgs, tools, nil)

	// Under OAuth the tools slice is coerced to []any by transformAnthropicSystem.
	var toolMaps []map[string]any
	switch tv := body["tools"].(type) {
	case []map[string]any:
		toolMaps = tv
	case []any:
		for _, x := range tv {
			if m, ok := x.(map[string]any); ok {
				toolMaps = append(toolMaps, m)
			}
		}
	default:
		t.Fatalf("tools has unexpected type %T", body["tools"])
	}

	if len(toolMaps) != 2 {
		t.Fatalf("expected 2 function tools, got %d: %+v", len(toolMaps), toolMaps)
	}
	for _, tm := range toolMaps {
		if tm["type"] == "web_search_20250305" {
			t.Errorf("web_search must NOT become a server tool under OAuth: %+v", tm)
		}
		if tm["name"] == "web_search" {
			if _, has := tm["input_schema"]; !has {
				t.Errorf("web_search function tool must carry input_schema: %+v", tm)
			}
		}
	}
}

func TestIsAnthropicBuiltinSearchName(t *testing.T) {
	yes := []string{"web_search", "WEB_SEARCH", " __web_search ", "websearch"}
	no := []string{"", "google_search", "search_web", "web_searcher"}
	for _, n := range yes {
		if !isAnthropicBuiltinSearchName(n) {
			t.Errorf("expected %q to be a builtin search name", n)
		}
	}
	for _, n := range no {
		if isAnthropicBuiltinSearchName(n) {
			t.Errorf("expected %q NOT to be a builtin search name", n)
		}
	}
}

// TestConvertContentHandlesRawAnySlice ensures a []any containing raw
// service.ContentBlock structs (e.g. produced by a future code path) is
// normalized so tool_use blocks still carry an "input" field.
func TestConvertContentHandlesRawAnySlice(t *testing.T) {
	content := []any{
		service.ContentBlock{Type: "tool_use", ID: "call_a", Name: "do_thing", Input: nil},
		map[string]any{"type": "tool_use", "id": "call_b", "name": "other"}, // missing input
	}

	got := convertContent(content)
	slice, ok := got.([]any)
	if !ok {
		t.Fatalf("expected []any, got %T", got)
	}
	if len(slice) != 2 {
		t.Fatalf("expected 2 elements, got %d", len(slice))
	}
	for i, b := range slice {
		m, ok := b.(map[string]any)
		if !ok {
			t.Fatalf("element %d: expected map[string]any, got %T", i, b)
		}
		if _, has := m["input"]; !has {
			t.Errorf("element %d: tool_use block missing \"input\": %+v", i, m)
		}
	}
}

func TestBuildRequestBodyDynamicWebSearch(t *testing.T) {
	tools := []service.Tool{{Name: "web_search", InputSchema: map[string]any{"type": "object"}}}
	msgs := []service.Message{{Role: "user", Content: "news?"}}

	dynamic := &Provider{MaxTokens: 1024}
	WithWebSearch(WebSearchDynamic)(dynamic)
	tool := dynamic.buildRequestBody("claude-opus-5", msgs, tools, nil)["tools"].([]map[string]any)[0]
	if tool["type"] != "web_search_20260318" || tool["response_inclusion"] != "excluded" {
		t.Fatalf("dynamic web search tool = %+v", tool)
	}

	plain := &Provider{MaxTokens: 1024}
	WithoutNativeWebSearch()(plain)
	tool = plain.buildRequestBody("claude-opus-5", msgs, tools, nil)["tools"].([]map[string]any)[0]
	if tool["type"] != nil || tool["input_schema"] == nil {
		t.Fatalf("without native search the tool stays a function tool: %+v", tool)
	}
}

// json_schema used to become a system-prompt instruction on every model.
// Claude models with structured outputs get output_config.format instead, so
// the API guarantees valid JSON; effort and format share output_config.
func TestBuildRequestBodyStructuredOutputs(t *testing.T) {
	msgs := []service.Message{{Role: "user", Content: "extract"}}
	schema := map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}
	opts := &service.ChatOptions{
		ReasoningEffort: "high",
		ResponseFormat:  map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "contact", "schema": schema}},
		ServiceTier:     "priority",
	}

	native := &Provider{MaxTokens: 1024}
	body := native.buildRequestBody("claude-opus-5-5", msgs, nil, opts)
	config, _ := body["output_config"].(map[string]any)
	format, _ := config["format"].(map[string]any)
	if config["effort"] != "high" || format["type"] != "json_schema" || format["schema"] == nil {
		t.Fatalf("output_config = %#v", body["output_config"])
	}
	if system := systemText(body); strings.Contains(system, "JSON schema") {
		t.Fatalf("schema also added to the prompt: %q", system)
	}
	if _, ok := body["service_tier"]; ok {
		t.Fatalf("an OpenAI service tier must not reach Anthropic: %#v", body["service_tier"])
	}

	for _, tt := range []struct {
		name  string
		model string
		p     *Provider
	}{
		{"legacy model", "claude-3-5-sonnet-20241022", &Provider{MaxTokens: 1024}},
		{"host without structured outputs", "claude-opus-5-5", func() *Provider {
			p := &Provider{MaxTokens: 1024}
			WithoutNativeStructuredOutputs()(p)
			return p
		}()},
	} {
		body := tt.p.buildRequestBody(tt.model, msgs, nil, &service.ChatOptions{ResponseFormat: opts.ResponseFormat})
		if config, _ := body["output_config"].(map[string]any); config["format"] != nil {
			t.Errorf("%s: format sent: %#v", tt.name, config)
		}
		if system := systemText(body); !strings.Contains(system, "JSON schema") {
			t.Errorf("%s: prompt fallback missing: %q", tt.name, system)
		}
	}

	body = native.buildRequestBody("claude-opus-5-5", msgs, nil, &service.ChatOptions{ServiceTier: "standard_only"})
	if body["service_tier"] != "standard_only" {
		t.Fatalf("anthropic service tier = %#v", body["service_tier"])
	}
}

// systemText reads the system prompt as a string or as the cache-marked block
// array prompt caching turns it into.
func systemText(body map[string]any) string {
	switch system := body["system"].(type) {
	case string:
		return system
	case []any:
		var text strings.Builder
		for _, block := range system {
			if m, ok := block.(map[string]any); ok {
				t, _ := m["text"].(string)
				text.WriteString(t)
			}
		}
		return text.String()
	}
	return ""
}
