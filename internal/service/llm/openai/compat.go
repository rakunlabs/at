package openai

import (
	"encoding/json"
	"slices"
)

// rawString decodes a JSON string and ignores any other shape, because some
// hosts send `reasoning` as a string and others as an object.
type rawString string

func (s *rawString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = rawString(v)
	}
	return nil
}

var knownReasoningFields = []string{"reasoning_content", "reasoning", "reasoning_text"}

// reasoningOf returns the reasoning text of a delta or message: the
// configured field first, then reasoning_content, reasoning, reasoning_text.
// raw is the whole chunk/body, read again only for a custom field name.
func (c Compatibility) reasoningOf(content, reasoning, text string, raw []byte, key string) string {
	byField := map[string]string{"reasoning_content": content, "reasoning": reasoning, "reasoning_text": text}
	if f := c.ReasoningField; f != "" {
		if v, known := byField[f]; known {
			if v != "" {
				return v
			}
		} else if v := customReasoning(raw, key, f); v != "" {
			return v
		}
	}
	for _, f := range knownReasoningFields {
		if v := byField[f]; v != "" {
			return v
		}
	}
	return ""
}

func customReasoning(raw []byte, key, field string) string {
	var doc struct {
		Choices []map[string]map[string]json.RawMessage `json:"choices"`
	}
	if json.Unmarshal(raw, &doc) != nil || len(doc.Choices) == 0 {
		return ""
	}
	var v string
	if json.Unmarshal(doc.Choices[0][key][field], &v) != nil {
		return ""
	}
	return v
}

// adaptMessages applies message-shape quirks to an already converted request:
// the reasoning field sent back on assistant messages, and an assistant turn
// between a tool result and the next user message. Messages are copied before
// they change; the caller's maps are never modified.
func (c Compatibility) adaptMessages(messages []any) []any {
	field := c.ReasoningField
	require := c.requireReasoning()
	reasoning := field != "" || require
	afterTool := c.RequireAssistantAfterTool != nil && *c.RequireAssistantAfterTool
	if !reasoning && !afterTool {
		return messages
	}
	if field == "" {
		field = "reasoning_content"
	}

	out := make([]any, 0, len(messages)+1)
	prevRole := ""
	for _, msg := range messages {
		m, ok := msg.(map[string]any)
		if !ok {
			out = append(out, msg)
			continue
		}
		role, _ := m["role"].(string)
		if afterTool && prevRole == "tool" && role == "user" {
			out = append(out, map[string]any{"role": "assistant", "content": "Done."})
		}
		if role == "assistant" && reasoning {
			m = adaptReasoning(m, field, require)
		}
		out = append(out, m)
		prevRole = role
	}
	return out
}

func adaptReasoning(m map[string]any, field string, require bool) map[string]any {
	value, has := m[field]
	if !has {
		for _, f := range knownReasoningFields {
			if v, ok := m[f]; ok && f != field {
				value, has = v, true
				break
			}
		}
	}
	if !has && !require {
		return m
	}
	out := make(map[string]any, len(m)+1)
	for k, v := range m {
		if slices.Contains(knownReasoningFields, k) && k != field {
			continue
		}
		out[k] = v
	}
	if !has {
		value = ""
	}
	out[field] = value
	return out
}

// applyMaxTokensField renames the output limit to the field the endpoint
// accepts.
func (c Compatibility) applyMaxTokensField(body map[string]any) {
	from := ""
	switch c.MaxTokensField {
	case "max_tokens":
		from = "max_completion_tokens"
	case "max_completion_tokens":
		from = "max_tokens"
	default:
		return
	}
	if v, ok := body[from]; ok {
		delete(body, from)
		body[c.MaxTokensField] = v
	}
}
