package service

import (
	"context"
	"testing"
)

func TestToolResultText(t *testing.T) {
	result := CallToolResult{Content: []ToolContent{
		{Type: "text", Text: "first"},
		{Type: "image", Data: "aW1n", MimeType: "image/png"},
		{Type: "text", Text: "second"},
		{Type: "image", Data: "", MimeType: "image/png"},
		{Type: "resource"},
	}}

	if got := toolResultText(context.Background(), result); got != "first\nsecond" {
		t.Fatalf("text without collector = %q", got)
	}

	ctx, collector := ContextWithToolContentCollector(context.Background())
	if got := toolResultText(ctx, result); got != "first\nsecond" {
		t.Fatalf("text = %q", got)
	}
	content := collector.Content()
	if len(content) != 1 || content[0].Type != "image" || content[0].Data != "aW1n" || content[0].MimeType != "image/png" {
		t.Fatalf("collected = %+v", content)
	}
	if AddToolContent(context.Background(), ToolContent{Type: "image"}) {
		t.Fatal("content accepted without a collector")
	}
}

// Scripts get structuredContent as JSON; models keep the text, and errors
// always keep the text that explains them.
func TestToolResultTextStructured(t *testing.T) {
	result := CallToolResult{
		Content:           []ToolContent{{Type: "text", Text: "It is 21 degrees."}},
		StructuredContent: map[string]any{"temp": 21},
	}
	if got := toolResultText(context.Background(), result); got != "It is 21 degrees." {
		t.Fatalf("model view = %q", got)
	}
	ctx := ContextPreferStructuredResults(context.Background())
	if got := toolResultText(ctx, result); got != `{"temp":21}` {
		t.Fatalf("script view = %q", got)
	}
	result.IsError = true
	if got := toolResultText(ctx, result); got != "It is 21 degrees." {
		t.Fatalf("error result = %q", got)
	}
}
