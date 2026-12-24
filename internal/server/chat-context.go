package server

import (
	"strings"

	"github.com/rakunlabs/at/internal/gateway/wire"
	"github.com/rakunlabs/at/internal/service"
)

// When a background run compacts its conversation: by how full the model's
// context window is, never by how many messages there are. Mirrors
// _ui/src/lib/helper/chat-context.ts.

const (
	chatCompactMinHistory = 0.2
	chatCharsPerToken     = 4

	chatContinuePrefix = "Continue from the summary above."
)

func chatMessageTokens(m wire.OpenAIMessage) int {
	n := len(extractChatRunText(m.Content))
	for _, call := range m.ToolCalls {
		n += len(call.Function.Arguments)
	}
	return (n + chatCharsPerToken - 1) / chatCharsPerToken
}

// storedContextTokens is the context size after a stored model call, 0 when
// the row has none. A summary's usage is that of writing it, so it is skipped.
func storedContextTokens(m service.PlaygroundMessage) int {
	if compacted, _ := m.Data["compaction"].(bool); compacted {
		return 0
	}
	usage, _ := m.Data["at_usage"].(map[string]any)
	prompt, _ := usage["prompt"].(float64)
	completion, _ := usage["completion"].(float64)
	if prompt <= 0 {
		return 0
	}
	return int(prompt + completion)
}

// contextTokens estimates the next request: the last reported size plus what
// was added since.
func (c *chatRun) contextTokens() int {
	tokens := c.reported
	for _, m := range c.history[min(c.reportedAt, len(c.history)):] {
		tokens += chatMessageTokens(m)
	}
	return tokens
}

func (c *chatRun) shouldCompact() bool {
	if c.window <= 0 || c.contextTokens() < chatCompactionCeiling(c.window) {
		return false
	}
	history := 0
	for _, m := range c.history {
		history += chatMessageTokens(m)
	}
	return float64(history) >= float64(c.window)*chatCompactMinHistory
}

// continueAfterCompaction keeps the pending request word for word.
func continueAfterCompaction(latest string) string {
	latest = strings.TrimSpace(latest)
	if strings.HasPrefix(latest, chatContinuePrefix) {
		return latest
	}
	if latest == "" {
		return chatContinuePrefix + " My latest request is still pending; finish it."
	}
	if runes := []rune(latest); len(runes) > 8000 {
		latest = string(runes[:8000]) + "…"
	}
	return chatContinuePrefix + " My latest request, unless the summary says it is done:\n\n" + latest
}
