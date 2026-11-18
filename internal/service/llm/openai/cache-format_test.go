package openai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestAnthropicCacheFormat(t *testing.T) {
	passthrough := map[string]any{"role": "user", "content": "from gateway"}
	msgs := []service.Message{
		{Role: "system", Content: "You are helpful."},
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "answer"},
		{Role: "user", Content: passthrough},
		{Role: "assistant", Content: map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "read", "arguments": "{}"}}}}},
		{Role: "tool", Content: map[string]any{"role": "tool", "tool_call_id": "c1", "content": "file body"}},
	}
	tools := []service.Tool{{Name: "a"}, {Name: "read"}}

	p := &Provider{compat: Compatibility{CacheFormat: "anthropic"}}
	body := p.buildRequestBody("claude-sonnet-5", msgs, tools, nil)
	raw, _ := json.Marshal(body)
	if got := strings.Count(string(raw), `"cache_control":{"type":"ephemeral"}`); got != 4 {
		t.Fatalf("markers = %d, want 4 (system, last tool, user, tool): %s", got, raw)
	}

	sent := body["messages"].([]any)
	tool := sent[len(sent)-1].(map[string]any)
	if tool["cache_control"] == nil || tool["content"] != "file body" {
		t.Fatalf("tool message must carry the marker itself, content untouched: %v", tool)
	}
	for _, m := range sent {
		if mm := m.(map[string]any); mm["role"] == "assistant" && mm["cache_control"] != nil {
			t.Fatalf("assistant message marked: %v", mm)
		}
	}
	if strings.Contains(string(raw), `"text":"first"`) {
		t.Fatalf("older user message should stay unmarked: %s", raw)
	}
	sentTools := body["tools"].([]map[string]any)
	if sentTools[0]["cache_control"] != nil || sentTools[1]["cache_control"] == nil {
		t.Fatalf("only the last tool definition is marked: %v", sentTools)
	}
	if _, changed := passthrough["cache_control"]; changed || passthrough["content"] != "from gateway" {
		t.Fatalf("caller's message was modified: %v", passthrough)
	}

	plain, _ := json.Marshal((&Provider{}).buildRequestBody("m", msgs, tools, nil))
	if strings.Contains(string(plain), "cache_control") {
		t.Fatalf("markers sent without cache_format: %s", plain)
	}
}
