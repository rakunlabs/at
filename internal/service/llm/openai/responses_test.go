package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

type responsesCapture struct {
	mu     sync.Mutex
	paths  []string
	bodies []map[string]any
}

func (c *responsesCapture) server(t *testing.T, sse string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		c.mu.Lock()
		c.paths = append(c.paths, r.URL.Path)
		c.bodies = append(c.bodies, body)
		c.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/responses") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, sse)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": "chat"}, "finish_reason": "stop"}},
		})
	}))
	t.Cleanup(server.Close)
	return server
}

const responsesToolSSE = "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c1\",\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"go\\\"}\"}}\n\n" +
	"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":4},\"output_tokens\":3,\"total_tokens\":13}}}\n\n"

func TestWireAPIResponsesSendsRequestsToResponses(t *testing.T) {
	capture := &responsesCapture{}
	server := capture.server(t, responsesToolSSE)
	p, err := New("sk", "gpt-6", server.URL+"/v1/chat/completions", "", false, nil, WithCompatibility(Compatibility{WireAPI: WireAPIResponses}))
	if err != nil {
		t.Fatal(err)
	}
	maxTokens := 512
	temperature := 0.2
	resp, err := p.Chat(context.Background(), "", []service.Message{
		{Role: "system", Content: "be brief"},
		{Role: "user", Content: "find go"},
	}, []service.Tool{{Name: "lookup", InputSchema: map[string]any{"type": "object"}}}, &service.ChatOptions{MaxTokens: &maxTokens, Temperature: &temperature})
	if err != nil {
		t.Fatal(err)
	}
	if capture.paths[0] != "/v1/responses" {
		t.Fatalf("path = %s", capture.paths[0])
	}
	if resp.Finished || resp.FinishReason != "tool_calls" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Arguments["q"] != "go" {
		t.Fatalf("response = %+v", resp)
	}
	if resp.Usage.PromptTokens != 6 || resp.Usage.CacheReadTokens != 4 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	body := capture.bodies[0]
	if body["max_output_tokens"] != float64(512) || body["temperature"] != 0.2 || body["store"] != false {
		t.Fatalf("request controls = %#v", body)
	}
	input := body["input"].([]any)
	if input[0].(map[string]any)["role"] != "developer" {
		t.Fatalf("system prompt not sent as developer: %#v", input[0])
	}
}

func TestResponsesOnlyModelsRouteAutomaticallyOnOpenAI(t *testing.T) {
	for model, want := range map[string]bool{
		"gpt-5.3-codex":           true,
		"gpt-6-pro":               true,
		"o3-pro":                  true,
		"o3-deep-research":        true,
		"computer-use-preview":    true,
		"gpt-6":                   false,
		"gpt-4.1":                 false,
		"openai/gpt-5.3-codex":    true,
		"gpt-5-process-assistant": false,
	} {
		if got := openAIResponsesOnlyModel("https://api.openai.com/v1/chat/completions", model); got != want {
			t.Errorf("openAIResponsesOnlyModel(%q) = %v, want %v", model, got, want)
		}
	}
	if openAIResponsesOnlyModel("https://api.groq.com/openai/v1/chat/completions", "gpt-5.3-codex") {
		t.Error("other hosts must not be guessed at")
	}
}

func TestWireAPIChatKeepsChatCompletions(t *testing.T) {
	capture := &responsesCapture{}
	server := capture.server(t, "")
	p, _ := New("sk", "gpt-5.3-codex", server.URL+"/v1/chat/completions", "", false, nil, WithCompatibility(Compatibility{WireAPI: WireAPIChat}))
	if _, err := p.Chat(context.Background(), "", []service.Message{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if capture.paths[0] != "/v1/chat/completions" {
		t.Fatalf("path = %s", capture.paths[0])
	}
}

func TestResponsesRequestSkipsReasoningForNonReasoningModels(t *testing.T) {
	request := buildResponsesRequest("gpt-4.1", []service.Message{{Role: "user", Content: "hi"}}, nil, &service.ChatOptions{ReasoningEffort: "none"}, responsesStyleAPI)
	if _, has := request["reasoning"]; has {
		t.Fatalf("gpt-4.1 rejects reasoning settings: %#v", request)
	}
	if _, has := request["include"]; has {
		t.Fatalf("include must not ask for reasoning state: %#v", request)
	}
	if _, has := request["tools"]; has {
		t.Fatal("an empty tool list must not be sent")
	}

	request = buildResponsesRequest("gpt-5.5", nil, nil, &service.ChatOptions{ReasoningEffort: "high"}, responsesStyleAPI)
	reasoning, _ := request["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("reasoning = %#v", request["reasoning"])
	}
}

func TestResponsesIncompleteIsALengthStop(t *testing.T) {
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n" +
			"data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
	))}
	ch := make(chan service.StreamChunk, 4)
	go readResponsesStream(resp, ch, func() {}, openAIResponsesLabel)
	response, err := collectResponsesStream(ch, nil, openAIResponsesLabel)
	if err != nil {
		t.Fatal(err)
	}
	if response.FinishReason != "length" || response.Content != "partial" {
		t.Fatalf("response = %+v", response)
	}
}

func TestResponsesErrorsAreTyped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"bad model","code":"model_not_supported","param":"model"}}`))
	}))
	defer server.Close()
	p, _ := New("sk", "x", server.URL+"/v1/chat/completions", "", false, nil, WithCompatibility(Compatibility{WireAPI: WireAPIResponses}))
	_, err := p.Chat(context.Background(), "", []service.Message{{Role: "user", Content: "hi"}}, nil, nil)
	var upstream *service.UpstreamError
	if !asUpstream(err, &upstream) || upstream.StatusCode != 400 || upstream.Code != "model_not_supported" || upstream.Provider != "openai" {
		t.Fatalf("error = %#v", err)
	}
}

func asUpstream(err error, target **service.UpstreamError) bool {
	return errors.As(err, target)
}

func TestResponsesRequestDropsReasoningForNonReasoningModels(t *testing.T) {
	signature := `{"type":"reasoning","id":"r1","summary":[],"encrypted_content":"opaque"}`
	history := []service.Message{{Role: "assistant", Content: []service.ContentBlock{{
		Type: "tool_use", ID: "c1", Name: "lookup", Input: map[string]any{}, ThoughtSignature: signature,
	}}}}
	request := buildResponsesRequest("gpt-4.1", history, nil, nil, responsesStyleAPI)
	for _, item := range request["input"].([]any) {
		if item.(map[string]any)["type"] == "reasoning" {
			t.Fatalf("reasoning item sent to a non-reasoning model: %#v", request["input"])
		}
	}
	request = buildResponsesRequest("gpt-5.5", history, nil, nil, responsesStyleAPI)
	if request["input"].([]any)[0].(map[string]any)["type"] != "reasoning" {
		t.Fatalf("reasoning item must replay for a reasoning model: %#v", request["input"])
	}
}

// Newer OpenAI request fields reach both upstream APIs. prompt_cache_key and
// safety_identifier follow the host rules (strict compatible servers refuse
// unknown fields), verbosity is sent only when the caller set it.
func TestNewOpenAIRequestFields(t *testing.T) {
	maxCalls := 4
	opts := &service.ChatOptions{
		Verbosity: "low", PromptCacheKey: "explicit", SafetyIdentifier: "u1",
		ReasoningSummary: "detailed", MaxToolCalls: &maxCalls, ReasoningEffort: "high",
	}
	ctx := service.ContextWithUpstreamSession(context.Background(), "derived")

	t.Run("responses on api.openai.com", func(t *testing.T) {
		p, err := New("sk", "gpt-6", "https://api.openai.com/v1/chat/completions", "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		request := buildResponsesRequest("gpt-6", []service.Message{{Role: "user", Content: "hi"}}, nil, opts, responsesStyleAPI)
		p.applyRequestIdentity(ctx, opts, request, http.Header{})
		text, _ := request["text"].(map[string]any)
		reasoning, _ := request["reasoning"].(map[string]any)
		if text["verbosity"] != "low" || reasoning["summary"] != "detailed" || request["max_tool_calls"] != 4 ||
			request["prompt_cache_key"] != "explicit" || request["safety_identifier"] != "u1" {
			t.Fatalf("request = %#v", request)
		}
	})

	t.Run("chat completions on a strict compatible host", func(t *testing.T) {
		capture := &responsesCapture{}
		server := capture.server(t, "")
		p, err := New("sk", "m", server.URL+"/v1/chat/completions", "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Chat(ctx, "m", []service.Message{{Role: "user", Content: "hi"}}, nil, opts); err != nil {
			t.Fatal(err)
		}
		body := capture.bodies[0]
		if body["verbosity"] != "low" {
			t.Fatalf("verbosity missing: %#v", body)
		}
		for _, key := range []string{"prompt_cache_key", "safety_identifier", "max_tool_calls"} {
			if _, ok := body[key]; ok {
				t.Fatalf("%s sent to a host that may refuse it: %#v", key, body)
			}
		}
	})

	t.Run("an explicit cache key wins over the conversation key", func(t *testing.T) {
		p, err := New("sk", "m", "https://api.openai.com/v1/chat/completions", "", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{}
		p.applyRequestIdentity(ctx, opts, body, http.Header{})
		if body["prompt_cache_key"] != "explicit" || body["safety_identifier"] != "u1" {
			t.Fatalf("body = %#v", body)
		}
		body = map[string]any{}
		p.applyRequestIdentity(ctx, nil, body, http.Header{})
		if body["prompt_cache_key"] != "derived" {
			t.Fatalf("derived key = %#v", body)
		}
	})
}

// On api.openai.com, GPT-5.6 and GPT-6 refuse function tools on
// /chat/completions unless reasoning_effort is "none" (400 "use /v1/responses
// or set reasoning_effort to 'none'"). Agent loops always send tools, so such
// requests are routed to /responses automatically.
func TestChatToolsNeedResponses(t *testing.T) {
	for _, tt := range []struct {
		model, effort string
		want          bool
	}{
		{"gpt-6-luna", "", true},
		{"gpt-6-luna", "high", true},
		{"gpt-6-luna", "none", false},
		{"gpt-6.1-terra", "", true},
		{"gpt-6-astra", "low", true},
		{"openai/gpt-6.2-sol", "", true},
		{"gpt-5.6-terra", "", false},
		{"gpt-5.6-terra", "medium", true},
		{"gpt-5.6-terra", "none", false},
		{"gpt-5.5", "high", false},
		{"gpt-4.1", "", false},
		{"gpt-6-chat-latest", "", false},
		{"o3", "high", false},
	} {
		if got := ChatToolsNeedResponses(tt.model, tt.effort); got != tt.want {
			t.Errorf("ChatToolsNeedResponses(%q, %q) = %v, want %v", tt.model, tt.effort, got, tt.want)
		}
	}
}

func TestToolRequestsRouteToResponses(t *testing.T) {
	tools := []service.Tool{{Name: "lookup", InputSchema: map[string]any{"type": "object"}}}
	messages := []service.Message{{Role: "user", Content: "find"}}
	run := func(t *testing.T, base string, compat Compatibility, model string, tools []service.Tool, opts *service.ChatOptions) string {
		t.Helper()
		capture := &responsesCapture{}
		server := capture.server(t, responsesToolSSE)
		if base == "" {
			base = server.URL + "/v1/chat/completions"
		}
		// The route is decided on the configured host; the transport sends
		// every request to the test server.
		p, err := New("sk", model, base, "", false, nil, WithCompatibility(compat), WithTransport(rewriteTo(server.URL)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Chat(context.Background(), model, messages, tools, opts); err != nil {
			t.Fatal(err)
		}
		return capture.paths[0]
	}
	openAI := "https://api.openai.com/v1/chat/completions"
	if got := run(t, openAI, Compatibility{}, "gpt-6-luna", tools, nil); got != "/v1/responses" {
		t.Fatalf("gpt-6 with tools went to %s", got)
	}
	if got := run(t, openAI, Compatibility{}, "gpt-6-luna", nil, nil); got != "/v1/chat/completions" {
		t.Fatalf("gpt-6 without tools went to %s", got)
	}
	if got := run(t, openAI, Compatibility{}, "gpt-6-luna", tools, &service.ChatOptions{ReasoningEffort: "none"}); got != "/v1/chat/completions" {
		t.Fatalf("effort none went to %s", got)
	}
	if got := run(t, openAI, Compatibility{WireAPI: WireAPIChat}, "gpt-6-luna", tools, nil); got != "/v1/chat/completions" {
		t.Fatalf("explicit chat wire API went to %s", got)
	}
	// Other hosts serve their own catalogs; nothing is guessed there.
	if got := run(t, "", Compatibility{}, "gpt-6-luna", tools, nil); got != "/v1/chat/completions" {
		t.Fatalf("compatible host went to %s", got)
	}
}

type rewriteTransport struct{ target *url.URL }

func (rt rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = rt.target.Scheme, rt.target.Host, rt.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func rewriteTo(raw string) http.RoundTripper {
	u, _ := url.Parse(raw)
	return rewriteTransport{target: u}
}
