package nodes

import (
	"context"
	"fmt"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/agentloop"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// codeModeBuiltinDef returns the code_execute definition when the run may use
// it: the server registered it, its feature is on and the execution policy
// allows it. MCP code mode falls back to listing the tools otherwise.
func codeModeBuiltinDef(ctx context.Context, reg *workflow.Registry) (workflow.BuiltinToolDef, bool) {
	if reg.BuiltinToolDispatcher == nil {
		return workflow.BuiltinToolDef{}, false
	}
	for _, def := range reg.BuiltinToolDefs {
		if def.Name != service.CodeModeToolName {
			continue
		}
		if service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: def.Name}) != nil {
			return workflow.BuiltinToolDef{}, false
		}
		if def.Available != nil && !def.Available(ctx) {
			return workflow.BuiltinToolDef{}, false
		}
		return def, true
	}
	return workflow.BuiltinToolDef{}, false
}

// codeModeSources are the agent_call run's tools a code_execute script may
// reach: its built-ins, attached workflows and MCP tools (URLs and sets).
// Sub-agent delegation is left out, like delegation in the other loops.
type codeModeSources struct {
	reg           *workflow.Registry
	allTools      []service.Tool
	mcpTools      []service.Tool
	isBuiltin     func(string) bool
	workflowID    func(string) string
	mcpSetToolMap map[string]string
	spaceTools    map[string]*service.CodeModeToolset
	mcpToolNames  map[string]bool
	mcpClients    []service.MCPClient
	toolTimeout   time.Duration
}

// codeModeProvider builds the toolset. Every nested call goes through the
// same dispatcher, admission and per-tool deadline as a direct call.
func codeModeProvider(src codeModeSources) service.CodeModeProvider {
	return func(context.Context) (*service.CodeModeToolset, func(), error) {
		var tools []service.Tool
		seen := map[string]bool{}
		add := func(t service.Tool) {
			if seen[t.Name] || service.CodeModeExcludedTools[t.Name] {
				return
			}
			// The node runs subagents through reg.AgentRunner, not the
			// dispatcher; a script would bypass that path.
			if src.reg.AgentRunner != nil && (t.Name == "agent_run" || t.Name == "agent_run_status" || t.Name == "agent_run_cancel") {
				return
			}
			seen[t.Name] = true
			tools = append(tools, t)
		}
		for _, t := range src.allTools {
			if src.isBuiltin(t.Name) || src.workflowID(t.Name) != "" {
				add(t)
			}
		}
		for _, t := range src.mcpTools {
			add(t)
		}
		builtinScope := func(name string) bool { return seen[name] && src.isBuiltin(name) }
		call := func(ctx context.Context, name string, args map[string]any) (string, error) {
			if src.toolTimeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, src.toolTimeout)
				defer cancel()
			}
			reg := src.reg
			switch {
			case !seen[name]:
				return "", fmt.Errorf("unknown tool %q", name)
			case src.isBuiltin(name):
				return reg.BuiltinToolDispatcher(service.ContextWithBuiltinToolScope(ctx, builtinScope), name, args)
			case src.workflowID(name) != "":
				if reg.WorkflowExecutor == nil || reg.WorkflowLookup == nil {
					return "", fmt.Errorf("workflow executor not configured")
				}
				if err := workflow.AuthorizeToolHandler(ctx, name, "workflow", "", src.workflowID(name)); err != nil {
					return "", err
				}
				wf, err := reg.WorkflowLookup(ctx, src.workflowID(name))
				if err != nil || wf == nil {
					return "", fmt.Errorf("workflow for %q not found: %w", name, err)
				}
				return reg.WorkflowExecutor(ctx, wf, args)
			case src.mcpSetToolMap[name] != "":
				return reg.MCPSetToolCaller(ctx, src.mcpSetToolMap[name], name, args)
			case src.spaceTools[name] != nil:
				return src.spaceTools[name].Call(ctx, name, args)
			case src.mcpToolNames[name]:
				return agentloop.CallMCPTool(ctx, src.mcpClients, name, args)
			}
			return "", fmt.Errorf("unknown tool %q", name)
		}
		return &service.CodeModeToolset{Tools: tools, Call: call}, nil, nil
	}
}
