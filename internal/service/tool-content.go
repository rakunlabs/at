package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
)

// ToolContentCollector gathers non-text MCP content (images, audio) produced
// while one tool call runs. Tool executors return a string, which is all the
// agent loops can carry; a caller that can deliver richer content — the
// gateway MCP endpoint — installs a collector and appends what it gathered to
// the text result. Without a collector the content is simply not offered.
type ToolContentCollector struct {
	mu      sync.Mutex
	content []ToolContent
}

type toolContentCollectorKey struct{}

// ContextWithToolContentCollector installs a fresh collector.
func ContextWithToolContentCollector(ctx context.Context) (context.Context, *ToolContentCollector) {
	collector := &ToolContentCollector{}
	return context.WithValue(ctx, toolContentCollectorKey{}, collector), collector
}

// ToolContentCollectorFromContext reports the active collector, if any.
func ToolContentCollectorFromContext(ctx context.Context) *ToolContentCollector {
	collector, _ := ctx.Value(toolContentCollectorKey{}).(*ToolContentCollector)
	return collector
}

// AddToolContent appends content to the active collector and reports whether
// one was present.
func AddToolContent(ctx context.Context, content ...ToolContent) bool {
	collector := ToolContentCollectorFromContext(ctx)
	if collector == nil {
		return false
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	collector.content = append(collector.content, content...)
	return true
}

// Content returns the gathered content in arrival order.
func (c *ToolContentCollector) Content() []ToolContent {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ToolContent(nil), c.content...)
}

// ToolResultError is a tool result the server flagged isError, returned as an
// error to code_execute scripts (PreferStructuredResults) so the script's
// call rejects instead of resolving to the failure text. Error is the
// server's own text. Dispatchers that try several routes return it as is:
// the tool ran and failed, so another route would not answer differently.
type ToolResultError struct {
	Text string
}

func (e *ToolResultError) Error() string {
	if e.Text == "" {
		return "the tool reported an error"
	}
	return e.Text
}

// IsToolResultError reports whether err carries a ToolResultError.
func IsToolResultError(err error) bool {
	var target *ToolResultError
	return errors.As(err, &target)
}

// toolCallResult is what an MCP client returns for a tool result. A model
// reads a failure's text as the result, as before; a script gets an error.
func toolCallResult(ctx context.Context, result CallToolResult) (string, error) {
	text := toolResultText(ctx, result)
	if result.IsError && PreferStructuredResults(ctx) {
		return "", &ToolResultError{Text: text}
	}
	return text, nil
}

// toolResultText joins the text blocks of an MCP tool result and hands any
// image or audio blocks to the active collector. Upstream servers routinely
// split a result over several text blocks, so keeping only the first lost the
// rest of the answer.
func toolResultText(ctx context.Context, result CallToolResult) string {
	// A script works with data: hand it structuredContent as JSON. Errors
	// keep their text, which is where servers explain what went wrong.
	if result.StructuredContent != nil && !result.IsError && PreferStructuredResults(ctx) {
		if data, err := json.Marshal(result.StructuredContent); err == nil {
			collectToolResultMedia(ctx, result)
			return string(data)
		}
	}
	var text []string
	for _, block := range result.Content {
		switch block.Type {
		case "text", "":
			if block.Text != "" {
				text = append(text, block.Text)
			}
		case "image", "audio":
			if block.Data != "" && block.MimeType != "" {
				AddToolContent(ctx, ToolContent{Type: block.Type, Data: block.Data, MimeType: block.MimeType})
			}
		}
	}
	return strings.Join(text, "\n")
}

// collectToolResultMedia hands a result's image and audio blocks to the
// active collector.
func collectToolResultMedia(ctx context.Context, result CallToolResult) {
	for _, block := range result.Content {
		if (block.Type == "image" || block.Type == "audio") && block.Data != "" && block.MimeType != "" {
			AddToolContent(ctx, ToolContent{Type: block.Type, Data: block.Data, MimeType: block.MimeType})
		}
	}
}
