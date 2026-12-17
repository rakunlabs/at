package service

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// CodeModeToolset is what a code_execute script may call: the tools of the
// surrounding run, already admitted the way that run admits them.
type CodeModeToolset struct {
	Tools []Tool
	Call  func(ctx context.Context, name string, args map[string]any) (string, error)
}

// CodeModeProvider builds the toolset lazily, with the bound execution context
// the code_execute call runs under. The returned cleanup (may be nil) runs when
// the script ends.
type CodeModeProvider func(ctx context.Context) (*CodeModeToolset, func(), error)

type codeModeKey struct{}

// ContextWithCodeModeTools records which tools a code_execute call on this
// context may reach. Surfaces that do not record one fall back to the
// built-in tools in scope (ContextWithBuiltinToolScope).
func ContextWithCodeModeTools(ctx context.Context, provider CodeModeProvider) context.Context {
	return context.WithValue(ctx, codeModeKey{}, provider)
}

// CodeModeToolsFromContext returns the recorded provider, if any.
func CodeModeToolsFromContext(ctx context.Context) (CodeModeProvider, bool) {
	provider, ok := ctx.Value(codeModeKey{}).(CodeModeProvider)
	return provider, ok && provider != nil
}

// CodeModeToolName is the built-in that runs a script over the run's tools.
const CodeModeToolName = "code_execute"

// CodeModeMinTimeout is the least a script gets: it runs many tool calls, so
// the per-tool deadline (60s by default) would cut it short. Each nested call
// still has the per-tool deadline.
const CodeModeMinTimeout = 15 * time.Minute

// CodeModeTimeout is the deadline for one code_execute call on a surface whose
// per-tool deadline is toolTimeout.
func CodeModeTimeout(toolTimeout time.Duration) time.Duration {
	return max(toolTimeout, CodeModeMinTimeout)
}

// CodeModeExcludedTools orchestrate other tools, need a person, or end the
// run; they are not reachable from a script.
var CodeModeExcludedTools = map[string]bool{
	CodeModeToolName: true,
	"batch_execute":  true,
	"question":       true,
	"ask_user":       true,
	"task_complete":  true,
	"task_block":     true,
}

// mcpFeatureToolNames are the MCP resource and skill tools. They read
// instructions and data rather than act, so MCP code mode keeps them in the
// tool list instead of behind code_execute.
var mcpFeatureToolNames = map[string]bool{
	"list_mcp_resources": true,
	"read_mcp_resource":  true,
	"list_mcp_skills":    true,
	"read_mcp_skill":     true,
}

// IsMCPFeatureTool reports whether name is an MCP resource or skill tool.
func IsMCPFeatureTool(name string) bool { return mcpFeatureToolNames[name] }

// SplitMCPCodeModeTools separates the tools MCP code mode keeps in the tool
// list (resource and skill tools) from those it hides behind code_execute.
func SplitMCPCodeModeTools(tools []Tool) (direct, hidden []Tool) {
	for _, tool := range tools {
		if IsMCPFeatureTool(tool.Name) {
			direct = append(direct, tool)
		} else {
			hidden = append(hidden, tool)
		}
	}
	return direct, hidden
}

// MCPCodeModeCatalogLimit bounds the tool list written into the system
// prompt; searchTools still finds every tool.
const MCPCodeModeCatalogLimit = 200

// MCPCodeModePrompt tells the model which MCP tools sit behind code_execute.
// Only names and the first sentence of each description are listed, which is
// what keeps a large catalog cheap; schemas come from searchTools.
func MCPCodeModePrompt(tools []Tool) string {
	if len(tools) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## MCP tools (through code_execute)\n")
	b.WriteString("These tools are not in your tool list. Call them from `code_execute`: `await tools[\"name\"]({...})`. ")
	b.WriteString("Use `searchTools(\"query\")` inside the script to get a tool's input schema (and output schema, when it has one) before calling it, and return only what you need.\n")
	for i, tool := range tools {
		if i == MCPCodeModeCatalogLimit {
			fmt.Fprintf(&b, "- … %d more; find them with searchTools\n", len(tools)-i)
			break
		}
		fmt.Fprintf(&b, "- %s", tool.Name)
		if summary := FirstSentence(tool.Description, 120); summary != "" {
			b.WriteString(": " + summary)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// FirstSentence returns the first sentence of text, whitespace-collapsed and
// cut at limit bytes on a rune boundary.
func FirstSentence(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if i := strings.Index(text, ". "); i >= 0 {
		text = text[:i+1]
	}
	if len(text) > limit {
		cut := limit
		for cut > 0 && (text[cut]&0xC0) == 0x80 {
			cut--
		}
		text = strings.TrimSpace(text[:cut]) + "…"
	}
	return text
}

type structuredResultKey struct{}

// ContextPreferStructuredResults asks MCP clients to return a tool result's
// structuredContent (as JSON) instead of its text blocks. code_execute sets it
// for nested calls, because a script works with data; a model reading the
// result keeps the text the server wrote for it.
func ContextPreferStructuredResults(ctx context.Context) context.Context {
	return context.WithValue(ctx, structuredResultKey{}, true)
}

// PreferStructuredResults reports whether ContextPreferStructuredResults is set.
func PreferStructuredResults(ctx context.Context) bool {
	v, _ := ctx.Value(structuredResultKey{}).(bool)
	return v
}
