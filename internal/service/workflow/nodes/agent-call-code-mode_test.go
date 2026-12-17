package nodes_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// With MCPCodeMode the agent's MCP set tools leave the tool list, code_execute
// is offered with a catalog in the system prompt, and the script's nested
// calls reach the set tool through the MCP-set caller.
func TestAgentCall_MCPCodeMode(t *testing.T) {
	ctx := executiontest.Context(t)
	calls := 0
	mp := &mockProvider{chatFunc: func(_ context.Context, _ string, messages []service.Message, tools []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
		calls++
		if calls == 1 {
			if len(tools) != 1 || tools[0].Name != service.CodeModeToolName {
				t.Fatalf("tools = %+v, want only code_execute", tools)
			}
			if prompt, _ := messages[0].Content.(string); !strings.Contains(prompt, "- lookup: Find things.") {
				t.Fatalf("system prompt lacks the MCP catalog: %q", prompt)
			}
			return &service.LLMResponse{ToolCalls: []service.ToolCall{{ID: "tc1", Name: service.CodeModeToolName, Arguments: map[string]any{"code": "x"}}}}, nil
		}
		return &service.LLMResponse{Content: "done", Finished: true}, nil
	}}
	reg := newTestRegistryWithProvider(mp)
	reg.AgentLookup = func(context.Context, string) (*service.Agent, error) {
		return &service.Agent{ID: "a1", Config: service.AgentConfig{
			Provider: "test-provider", MCPSets: []string{"docs"}, MCPCodeMode: true,
		}}, nil
	}
	reg.MCPSetToolLister = func(context.Context, string) ([]service.Tool, error) {
		return []service.Tool{{Name: "lookup", Description: "Find things. Slowly."}}, nil
	}
	var setCalls []string
	reg.MCPSetToolCaller = func(_ context.Context, set, tool string, _ map[string]any) (string, error) {
		setCalls = append(setCalls, set+"/"+tool)
		return "found", nil
	}
	var scriptTools []string
	reg.BuiltinToolDispatcher = func(toolCtx context.Context, name string, _ map[string]any) (string, error) {
		if name != service.CodeModeToolName {
			t.Fatalf("dispatched %q", name)
		}
		provider, ok := service.CodeModeToolsFromContext(toolCtx)
		if !ok {
			t.Fatal("code_execute ran without a recorded toolset")
		}
		toolset, _, err := provider(toolCtx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range toolset.Tools {
			scriptTools = append(scriptTools, tool.Name)
		}
		return toolset.Call(toolCtx, "lookup", nil)
	}

	reg.BuiltinToolDefs = []workflow.BuiltinToolDef{{Name: service.CodeModeToolName, Description: "run code"}}
	node := makeNode(t, "agent_call", map[string]any{"agent_id": "a1", "max_iterations": float64(3)})
	res, err := node.Run(ctx, reg, map[string]any{"prompt": "find x"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Join(scriptTools, ",") != "lookup" || strings.Join(setCalls, ",") != "docs/lookup" || res.Data()["response"] != "done" {
		t.Fatalf("script tools=%v set calls=%v result=%+v", scriptTools, setCalls, res.Data())
	}
}

// Without code_execute available the MCP tools stay in the tool list.
func TestAgentCall_MCPCodeModeNeedsCodeExecute(t *testing.T) {
	ctx := executiontest.Context(t)
	mp := &mockProvider{chatFunc: func(_ context.Context, _ string, _ []service.Message, tools []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
		if len(tools) != 1 || tools[0].Name != "lookup" {
			t.Fatalf("tools = %+v, want lookup listed", tools)
		}
		return &service.LLMResponse{Content: "done", Finished: true}, nil
	}}
	reg := newTestRegistryWithProvider(mp)
	reg.AgentLookup = func(context.Context, string) (*service.Agent, error) {
		return &service.Agent{ID: "a1", Config: service.AgentConfig{Provider: "test-provider", MCPSets: []string{"docs"}, MCPCodeMode: true}}, nil
	}
	reg.MCPSetToolLister = func(context.Context, string) ([]service.Tool, error) { return []service.Tool{{Name: "lookup"}}, nil }
	reg.MCPSetToolCaller = func(context.Context, string, string, map[string]any) (string, error) { return "", nil }
	node := makeNode(t, "agent_call", map[string]any{"agent_id": "a1", "max_iterations": float64(2)})
	if _, err := node.Run(ctx, reg, map[string]any{"prompt": "x"}); err != nil {
		t.Fatal(err)
	}
}
