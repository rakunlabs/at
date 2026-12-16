package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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
