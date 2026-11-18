package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func ptr[T any](v T) *T { return &v }

func TestCompatibilityRequestShape(t *testing.T) {
	assistant := map[string]any{"role": "assistant", "content": "a", "reasoning_content": "thought"}
	msgs := []service.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: assistant},
		{Role: "assistant", Content: map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "t", "arguments": "{}"}}}}},
		{Role: "tool", Content: map[string]any{"role": "tool", "tool_call_id": "c1", "content": "r"}},
		{Role: "user", Content: "next"},
	}
	p := &Provider{compat: Compatibility{
		ReasoningField: "reasoning", MaxTokensField: "max_tokens", RequireAssistantAfterTool: ptr(true),
		CacheFormat: "anthropic", CacheTTL: "1h",
	}}
	body := p.buildRequestBody("m", msgs, nil, &service.ChatOptions{MaxCompletionTokens: ptr(100)})
	if body["max_tokens"] != 100 || body["max_completion_tokens"] != nil {
		t.Fatalf("max tokens field not renamed: %v", body)
	}
	sent := body["messages"].([]any)
	if len(sent) != 6 {
		t.Fatalf("want an inserted assistant turn, got %d messages", len(sent))
	}
	if m := sent[4].(map[string]any); m["role"] != "assistant" || sent[3].(map[string]any)["role"] != "tool" {
		t.Fatalf("assistant not inserted after tool: %v", sent)
	}
	first := sent[1].(map[string]any)
	if first["reasoning"] != "thought" || first["reasoning_content"] != nil {
		t.Fatalf("reasoning not moved to configured field: %v", first)
	}
	if second := sent[2].(map[string]any); second["reasoning"] != "" {
		t.Fatalf("required empty reasoning missing: %v", second)
	}
	if assistant["reasoning_content"] != "thought" {
		t.Fatalf("caller's message modified")
	}
	raw, _ := json.Marshal(body)
	if !strings.Contains(string(raw), `"ttl":"1h"`) {
		t.Fatalf("cache ttl missing: %s", raw)
	}
}

func TestCompatibilityReasoningAndCacheKey(t *testing.T) {
	// Only "assistant after tool": reasoning fields must pass through as sent.
	only := Compatibility{RequireAssistantAfterTool: ptr(true)}
	in := []any{map[string]any{"role": "assistant", "content": "a", "reasoning": "r"}}
	if got := only.adaptMessages(in)[0].(map[string]any); got["reasoning"] != "r" || got["reasoning_content"] != nil {
		t.Fatalf("reasoning field rewritten without a reasoning setting: %v", got)
	}
	c := Compatibility{ReasoningField: "think"}
	raw := []byte(`{"choices":[{"delta":{"think":"custom"}}]}`)
	if got := c.reasoningOf("", "", "", raw, "delta"); got != "custom" {
		t.Fatalf("custom field = %q", got)
	}
	if got := (Compatibility{}).reasoningOf("", "plain", "", nil, "delta"); got != "plain" {
		t.Fatalf("reasoning fallback = %q", got)
	}

	ctx := service.ContextWithUpstreamSession(context.Background(), "sess")
	body := map[string]any{}
	applyPromptCacheKey(ctx, "https://gateway.example/v1", ptr(true), body, http.Header{})
	if body["prompt_cache_key"] != "sess" {
		t.Fatalf("forced cache key missing: %v", body)
	}
	body = map[string]any{}
	applyPromptCacheKey(ctx, "https://api.openai.com/v1", ptr(false), body, http.Header{})
	if _, ok := body["prompt_cache_key"]; ok {
		t.Fatalf("disabled cache key sent")
	}
}
