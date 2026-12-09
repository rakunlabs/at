package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

// Past Chats conversations as a model tool: the run's own account can look
// up what it discussed before ("as we decided last week…"). Only the account's
// own saved conversations are read, never another account's, and never from
// runs whose answers other people see (bots, schedules, channels, gateways).

const (
	chatHistoryMaxTerms     = 8
	chatHistorySnippetRunes = 160
	chatHistoryTextRunes    = 4000
	chatHistoryToolRunes    = 600
)

var chatHistoryToolSchemas = []builtinToolDef{
	{Name: "chat_history_search", Description: "Search the user's earlier Chats conversations (their own saved chats only). Every word must appear in a message (case-insensitive). Returns matching messages newest first, each with its conversation, sequence and a snippet; read the surrounding messages with chat_history_read. Use it when the user refers to something discussed in another chat.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"query": map[string]any{"type": "string", "description": "Words to look for"},
		"limit": map[string]any{"type": "integer", "description": "Maximum results (default 10, max 30)"},
	}, "required": []string{"query"}}},
	{Name: "chat_history_read", Description: "Read messages of one of the user's earlier Chats conversations, in order. Use around_sequence from a chat_history_search result to read the context of a match.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"conversation_id": map[string]any{"type": "string"},
		"around_sequence": map[string]any{"type": "integer", "description": "Start a few messages before this one (default: the beginning)"},
		"limit":           map[string]any{"type": "integer", "description": "Messages to return (default 20, max 60)"},
	}, "required": []string{"conversation_id"}}},
}

// chatHistoryOwner is the account whose chats the run may read, or an error
// when the run's output reaches people other than that account.
func (s *Server) chatHistoryOwner(ctx context.Context) (string, service.PlaygroundSearcher, error) {
	prov, _, ok := service.ExecutionFromContext(ctx)
	if !ok || prov.UserID == "" {
		return "", nil, errors.New("no authenticated user is bound to this run")
	}
	if prov.ServiceID != "" || prov.Source == "agent-gateway" {
		return "", nil, errors.New("chat history is private to its owner and is not available to bots, schedules, MCP servers or the agent gateway")
	}
	if _, inChannel := channelRunFromContext(ctx); inChannel {
		return "", nil, errors.New("chat history is private to its owner and is not available in channels, where others read the answer")
	}
	store, ok := s.store.(service.PlaygroundSearcher)
	if s.store == nil || !ok {
		return "", nil, errors.New("chat history storage is unavailable")
	}
	return prov.UserID, store, nil
}

func chatHistoryTerms(query string) []string {
	seen := map[string]bool{}
	var out []string
	for _, word := range strings.Fields(strings.ToLower(query)) {
		word = strings.Trim(word, `"'.,;:!?()[]{}`)
		if utf8.RuneCountInString(word) < 2 || seen[word] {
			continue
		}
		if utf8.RuneCountInString(word) > 64 {
			word = string([]rune(word)[:64])
		}
		seen[word] = true
		out = append(out, word)
		if len(out) == chatHistoryMaxTerms {
			break
		}
	}
	return out
}

// chatHistorySnippet cuts a window around the first term. strings.ToLower
// maps rune to rune, so rune offsets in the lowered text match the original.
func chatHistorySnippet(text string, terms []string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	lower := []rune(strings.ToLower(text))
	at := -1
	for _, term := range terms {
		if i := strings.Index(string(lower), term); i >= 0 {
			at = utf8.RuneCountInString(string(lower)[:i])
			break
		}
	}
	if at < 0 {
		at = 0
	}
	start := max(0, at-chatHistorySnippetRunes/3)
	end := min(len(runes), start+chatHistorySnippetRunes)
	snippet := string(runes[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(runes) {
		snippet += "…"
	}
	return snippet
}

func chatHistoryInt(args map[string]any, key string, def, maxValue int) int {
	n := def
	switch v := args[key].(type) {
	case float64:
		n = int(v)
	case int:
		n = v
	case json.Number:
		if i, err := v.Int64(); err == nil {
			n = int(i)
		}
	}
	if n <= 0 {
		return def
	}
	return min(n, maxValue)
}

func clipRunes(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n]) + "… [clipped]"
}

func (s *Server) execChatHistorySearch(ctx context.Context, args map[string]any) (string, error) {
	owner, store, err := s.chatHistoryOwner(ctx)
	if err != nil {
		return "", err
	}
	query, _ := args["query"].(string)
	terms := chatHistoryTerms(query)
	if len(terms) == 0 {
		return "", errors.New("query needs at least one word of two or more characters")
	}
	hits, err := store.SearchPlaygroundMessages(ctx, owner, sessionIDFromContext(ctx), terms, chatHistoryInt(args, "limit", 10, 30))
	if err != nil {
		return "", err
	}
	results := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		results = append(results, map[string]any{
			"conversation_id": h.ConversationID,
			"title":           h.Title,
			"sequence":        h.Sequence,
			"role":            h.Role,
			"created_at":      h.CreatedAt,
			"snippet":         chatHistorySnippet(h.Text, terms),
		})
	}
	out, err := json.Marshal(map[string]any{"results": results, "count": len(results)})
	return string(out), err
}

func (s *Server) execChatHistoryRead(ctx context.Context, args map[string]any) (string, error) {
	owner, store, err := s.chatHistoryOwner(ctx)
	if err != nil {
		return "", err
	}
	id, _ := args["conversation_id"].(string)
	if id == "" {
		return "", errors.New("conversation_id is required")
	}
	from := int64(1)
	if around := chatHistoryInt(args, "around_sequence", 0, 1<<30); around > 0 {
		from = max(1, int64(around)-4)
	}
	limit := chatHistoryInt(args, "limit", 20, 60)
	conversations, ok := s.store.(service.PlaygroundStorer)
	if !ok {
		return "", errors.New("chat history storage is unavailable")
	}
	conversation, err := conversations.GetPlaygroundConversation(ctx, owner, id)
	if err != nil {
		if errors.Is(err, service.ErrPlaygroundNotFound) {
			return "", fmt.Errorf("conversation %q not found", id)
		}
		return "", err
	}
	msgs, err := store.ReadPlaygroundMessages(ctx, owner, id, from, limit+1)
	if err != nil {
		return "", err
	}
	more := len(msgs) > limit
	if more {
		msgs = msgs[:limit]
	}
	items := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		item := map[string]any{"sequence": m.Sequence, "role": m.Role, "created_at": m.CreatedAt}
		text := playgroundDataText(m.Data)
		if m.Role == "tool" {
			item["text"] = clipRunes(text, chatHistoryToolRunes)
		} else {
			item["text"] = clipRunes(text, chatHistoryTextRunes)
		}
		if calls, ok := m.Data["tool_calls"].([]any); ok && len(calls) > 0 {
			names := make([]string, 0, len(calls))
			for _, c := range calls {
				if fn, ok := c.(map[string]any)["function"].(map[string]any); ok {
					if name, ok := fn["name"].(string); ok {
						names = append(names, name)
					}
				}
			}
			item["tool_calls"] = names
		}
		items = append(items, item)
	}
	result := map[string]any{"conversation_id": id, "title": conversation.Title, "messages": items}
	if more && len(msgs) > 0 {
		result["next_sequence"] = msgs[len(msgs)-1].Sequence + 1
	}
	out, err := json.Marshal(result)
	return string(out), err
}

// playgroundDataText is the readable text of a stored message body.
func playgroundDataText(data map[string]any) string {
	switch content := data["content"].(type) {
	case string:
		return content
	case []any:
		var parts []string
		for _, part := range content {
			m, ok := part.(map[string]any)
			if !ok {
				continue
			}
			switch m["type"] {
			case "text":
				if s, ok := m["text"].(string); ok {
					parts = append(parts, s)
				}
			case "image", "image_url", "file":
				parts = append(parts, "[attachment]")
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}
