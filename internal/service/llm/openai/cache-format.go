package openai

// installAnthropicCacheMarkers adds Anthropic-style prompt-cache breakpoints
// (`cache_control: {type: "ephemeral"}`) for OpenAI-compatible hosts that
// serve Claude and only cache what is marked (LiteLLM, OpenRouter, company
// gateways). Like OpenCode's `cacheFormat: "anthropic"`, it marks the last
// tool definition, the system prompt and the latest messages: at most four
// breakpoints, Anthropic's limit.
//
// Placement follows what such gateways honour (opencode#57199): a marker on a
// user message's last content part or on a tool message itself works; one
// inside a tool message's content array or on an assistant message is
// ignored. So tool messages are marked at message level and assistant
// messages are skipped.
//
// Messages are copied before they are changed; the caller's maps (gateway
// passthrough) are never modified.
func installAnthropicCacheMarkers(messages []any, ttl string) []any {
	out := make([]any, len(messages))
	copy(out, messages)

	lastSystem := -1
	var tail []int
	for i := len(out) - 1; i >= 0; i-- {
		m, ok := out[i].(map[string]any)
		if !ok {
			continue
		}
		switch role, _ := m["role"].(string); role {
		case "system", "developer":
			if lastSystem < 0 {
				lastSystem = i
			}
		case "user", "tool":
			if len(tail) < 2 {
				tail = append(tail, i)
			}
		}
	}
	if lastSystem >= 0 {
		out[lastSystem] = markMessage(out[lastSystem].(map[string]any), ttl)
	}
	for _, i := range tail {
		out[i] = markMessage(out[i].(map[string]any), ttl)
	}
	return out
}

// markLastTool marks the last tool definition, caching the tool list with
// the system prompt.
func markLastTool(tools []map[string]any, ttl string) {
	if len(tools) == 0 {
		return
	}
	last := tools[len(tools)-1]
	if _, has := last["cache_control"]; !has {
		last["cache_control"] = cacheMark(ttl)
	}
}

// cacheMark is the breakpoint; ttl "5m"/"1h" requests a cache lifetime,
// empty keeps the endpoint's default.
func cacheMark(ttl string) map[string]any {
	if ttl != "" {
		return map[string]any{"type": "ephemeral", "ttl": ttl}
	}
	return map[string]any{"type": "ephemeral"}
}

// markMessage puts the breakpoint on a user/system message's last content
// part (a string becomes one text part) and on a tool message, or a message
// without content parts, at message level.
func markMessage(m map[string]any, ttl string) map[string]any {
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	if role, _ := out["role"].(string); role == "tool" {
		out["cache_control"] = cacheMark(ttl)
		return out
	}
	switch c := out["content"].(type) {
	case string:
		if c == "" {
			out["cache_control"] = cacheMark(ttl)
			return out
		}
		out["content"] = []any{map[string]any{"type": "text", "text": c, "cache_control": cacheMark(ttl)}}
	case []map[string]any:
		parts := make([]any, len(c))
		for i, p := range c {
			parts[i] = p
		}
		out["content"] = parts
		return markMessage(out, ttl)
	case []any:
		if len(c) == 0 {
			out["cache_control"] = cacheMark(ttl)
			return out
		}
		parts := make([]any, len(c))
		copy(parts, c)
		last, ok := parts[len(parts)-1].(map[string]any)
		if !ok {
			out["cache_control"] = cacheMark(ttl)
			return out
		}
		if _, has := last["cache_control"]; !has {
			marked := make(map[string]any, len(last)+1)
			for k, v := range last {
				marked[k] = v
			}
			marked["cache_control"] = cacheMark(ttl)
			parts[len(parts)-1] = marked
		}
		out["content"] = parts
	default:
		out["cache_control"] = cacheMark(ttl)
	}
	return out
}
