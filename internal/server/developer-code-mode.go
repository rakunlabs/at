package server

import (
	"context"
	"fmt"

	"github.com/rakunlabs/at/internal/service"
)

// Developer Space tools inside code_execute. A script may read, search, edit
// and (when the conversation's approval mode lets the command run without
// asking) run shell commands in the caller's own space, so one script can fan
// out many reads or chain a build and its checks. A command that would ask is
// refused inside the script: a script cannot stop for the person, so the
// model must call dev_bash directly, where the approval is shown.

// codeModeDeveloper is the conversation's Developer Space setup as the
// code_execute call sees it.
type codeModeDeveloper struct {
	Project string `json:"project"`
	// Space is the conversation's Developer Space; empty is the default.
	Space string `json:"space,omitempty"`
	// Spaces are the other spaces attached to the conversation.
	Spaces    []string `json:"spaces,omitempty"`
	Mode      string   `json:"mode"`
	Approvals []string `json:"approvals,omitempty"`
}

type developerExecFunc func(ctx context.Context, name string, args map[string]any, project string) (developerToolResult, error)

// withDeveloperCodeMode adds the dev_* tools to a code-mode provider. exec is
// executeDeveloperTool (or a channel's replacement).
func withDeveloperCodeMode(inner service.CodeModeProvider, developer *codeModeDeveloper, exec developerExecFunc, mcpTools ...func(context.Context) []service.Tool) service.CodeModeProvider {
	if developer == nil || exec == nil {
		return inner
	}
	mode := parseDeveloperMode(developer.Mode)
	var listMCP func(context.Context) []service.Tool
	if len(mcpTools) > 0 {
		listMCP = mcpTools[0]
	}
	return func(ctx context.Context) (*service.CodeModeToolset, func(), error) {
		toolset, cleanup, err := inner(ctx)
		if err != nil {
			return toolset, cleanup, err
		}
		if toolset == nil {
			toolset = &service.CodeModeToolset{}
		}
		seen := map[string]bool{}
		for _, tool := range toolset.Tools {
			seen[tool.Name] = true
		}
		out := &service.CodeModeToolset{Tools: append([]service.Tool(nil), toolset.Tools...)}
		for _, tool := range developerToolDefs {
			if seen[tool.Name] || (developerToolShell[tool.Name] && mode == developerModeAsk) {
				continue
			}
			out.Tools = append(out.Tools, tool)
		}
		// The space's own MCP servers are callable from scripts too.
		if listMCP != nil {
			for _, tool := range listMCP(contextWithDeveloperSpaceSet(contextWithDeveloperSpace(ctx, developer.Space), developer.Spaces)) {
				if !seen[tool.Name] {
					out.Tools = append(out.Tools, tool)
				}
			}
		}
		next := toolset.Call
		out.Call = func(ctx context.Context, name string, args map[string]any) (string, error) {
			if (!isDeveloperTool(name) && !isDeveloperMCPTool(name)) || seen[name] {
				if next == nil {
					return "", fmt.Errorf("unknown tool %q", name)
				}
				return next(ctx, name, args)
			}
			if args == nil {
				args = map[string]any{}
			}
			if developerCallNeedsApproval(name, args, developer.Approvals, mode) {
				return "", fmt.Errorf("%s needs the user's approval in this conversation's mode; call it directly instead of from code_execute", name)
			}
			result, err := exec(contextWithDeveloperSpaceSet(contextWithDeveloperSpace(ctx, developer.Space), developer.Spaces), name, args, developer.Project)
			if err != nil {
				return "", err
			}
			if result.Error != "" {
				return "", fmt.Errorf("%s", developerToolResultText(result))
			}
			return developerToolResultText(result), nil
		}
		return out, cleanup, nil
	}
}
