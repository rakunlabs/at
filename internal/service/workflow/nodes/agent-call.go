package nodes

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/agentloop"
	"github.com/rakunlabs/at/internal/service/workflow"
	"github.com/rakunlabs/logi"
)

// agentCallNode runs an agentic loop: it sends a prompt to an LLM provider,
// collects tool calls, executes them (via MCP or independently configured
// handlers), feeds results back, and repeats until the LLM produces a final
// answer or the iteration limit is reached.
//
// Config (node.Data):
//
//	"agent_id":       string   — ID of a stored Agent (optional); its system
//	                             prompt, model, skills, MCP sets, built-in tools
//	                             and workflows are loaded
//	"provider":       string   — provider key for registry lookup (required if agent_id empty)
//	"model":          string   — model override (optional, empty = provider default)
//	"system_prompt":  string   — system message prepended to conversation (optional)
//	"max_iterations": float64  — max tool-call rounds (default 10, 0 = unlimited)
//	"tool_timeout":   float64  — bash tool execution timeout in seconds (default 60)
//	"mcp_urls":       []string — MCP server URLs to connect to (optional)
//	"skills":         []string — skill names or IDs to load (optional)
//	"tools":          []map    — inline tool definitions (optional)
//
// Input ports:
//
//	"prompt"  — the user message text (string)
//	"context" — additional context to include (optional, string)
//
// Output ports:
//
//	"response" — the final LLM response text
//	"text"     — alias for response
type agentCallNode struct {
	agentID         string
	providerKey     string
	model           string
	systemPrompt    string
	maxIterations   int
	toolTimeout     time.Duration
	mcpURLs         []string
	allowedSpaceMCP []string
	skillNames      []string
	inlineTools     []service.Tool
}

func (n *agentCallNode) AllowSpaceMCP(raw any) {
	n.allowedSpaceMCP = append(n.allowedSpaceMCP, inputStrings(raw)...)
}

func (n *agentCallNode) spaceMCPInput(raw any) []string {
	var refs []string
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			refs = append(refs, n.spaceMCPInput(item)...)
		}
	case map[string]any:
		for _, ref := range inputStrings(v["developer_mcp"]) {
			if slices.Contains(n.allowedSpaceMCP, ref) {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

func runIsolatedSubagent(ctx context.Context, reg *workflow.Registry, agentID, task, taskContext, skillID string) (string, error) {
	depth := workflow.SubagentDepth(ctx)
	if depth >= service.MaxSubagentDepth {
		return "", fmt.Errorf("subagent depth limit reached (%d)", service.MaxSubagentDepth)
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: agentID}); err != nil {
		return "", err
	}
	task = strings.TrimSpace(task)
	if task == "" {
		return "", fmt.Errorf("subagent task is required")
	}
	if strings.TrimSpace(taskContext) != "" {
		task += "\n\nContext and constraints:\n" + strings.TrimSpace(taskContext)
	}
	subNode, err := newAgentCallNode(service.WorkflowNode{Data: map[string]any{"agent_id": agentID}})
	if err != nil {
		return "", fmt.Errorf("failed to init sub-agent %s: %w", agentID, err)
	}
	inputs := map[string]any{"prompt": task}
	if skillID != "" {
		inputs["skills"] = []string{skillID}
		inputs["activate_skill"] = skillID
	}
	childCtx := workflow.ContextWithSubagentDepth(ctx, depth+1)
	result, err := subNode.Run(childCtx, reg, inputs)
	if err != nil {
		return "", fmt.Errorf("sub-agent execution failed: %w", err)
	}
	if response, ok := result.Data()["response"].(string); ok {
		return response, nil
	}
	return fmt.Sprintf("%v", result.Data()), nil
}

func subagentToolMetadata(output string) map[string]any {
	var payload struct {
		AgentID   string `json:"agent_id"`
		AgentName string `json:"agent_name"`
		TraceID   string `json:"trace_id"`
	}
	if json.Unmarshal([]byte(output), &payload) != nil || payload.TraceID == "" || payload.AgentID == "" {
		return nil
	}
	return map[string]any{
		"child_trace_id": payload.TraceID, "child_agent_id": payload.AgentID,
		"child_agent_name": payload.AgentName,
	}
}

func init() {
	workflow.RegisterNodeType("agent_call", newAgentCallNode)
}

func newAgentCallNode(node service.WorkflowNode) (workflow.Noder, error) {
	agentID, _ := node.Data["agent_id"].(string)
	providerKey, _ := node.Data["provider"].(string)
	model, _ := node.Data["model"].(string)
	systemPrompt, _ := node.Data["system_prompt"].(string)

	maxIterations := -1
	if v, ok := node.Data["max_iterations"].(float64); ok {
		maxIterations = int(v)
	}

	var toolTimeout time.Duration
	if v, ok := node.Data["tool_timeout"].(float64); ok {
		toolTimeout = time.Duration(v) * time.Second
	} else {
		toolTimeout = -1
	}

	// Parse MCP URLs.
	var mcpURLs []string
	if raw, ok := node.Data["mcp_urls"].([]any); ok {
		for _, u := range raw {
			if s, ok := u.(string); ok && s != "" {
				mcpURLs = append(mcpURLs, s)
			}
		}
	}

	// Parse skill names/IDs.
	var skillNames []string
	if raw, ok := node.Data["skills"].([]any); ok {
		for _, s := range raw {
			if name, ok := s.(string); ok && name != "" {
				skillNames = append(skillNames, name)
			}
		}
	}

	// Parse inline tool definitions.
	var inlineTools []service.Tool
	if raw, ok := node.Data["tools"].([]any); ok {
		for _, t := range raw {
			toolMap, ok := t.(map[string]any)
			if !ok {
				continue
			}
			tool := service.Tool{}
			if name, ok := toolMap["name"].(string); ok {
				tool.Name = name
			}
			if desc, ok := toolMap["description"].(string); ok {
				tool.Description = desc
			}
			if schema, ok := toolMap["inputSchema"].(map[string]any); ok {
				tool.InputSchema = schema
			}
			if handler, ok := toolMap["handler"].(string); ok {
				tool.Handler = handler
			}
			if handlerType, ok := toolMap["handler_type"].(string); ok {
				tool.HandlerType = handlerType
			}
			if tool.Name != "" {
				inlineTools = append(inlineTools, tool)
			}
		}
	}

	return &agentCallNode{
		agentID:       agentID,
		providerKey:   providerKey,
		model:         model,
		systemPrompt:  systemPrompt,
		maxIterations: maxIterations,
		toolTimeout:   toolTimeout,
		mcpURLs:       mcpURLs,
		skillNames:    skillNames,
		inlineTools:   inlineTools,
	}, nil
}

func (n *agentCallNode) Type() string { return "agent_call" }

func (n *agentCallNode) Meta() workflow.NodeMeta {
	return workflow.NodeMeta{
		Type:        "agent_call",
		Label:       "Agent Call",
		Category:    "processing",
		Description: "Run an agent: a stored agent brings its system prompt, model, skills, MCP sets, built-in tools and workflows; or configure provider/model inline",
		Inputs: []workflow.PortMeta{
			{Name: "prompt", Type: workflow.PortTypeText, Required: true, Accept: []workflow.PortType{workflow.PortTypeData}, Label: "Prompt", Position: "left"},
			{Name: "context", Type: workflow.PortTypeData, Label: "Context", Position: "left"},
			{Name: "attachments", Type: workflow.PortTypeData, Accept: []workflow.PortType{workflow.PortTypeText}, Label: "Attachments", Position: "left"},
			{Name: "skills", Type: workflow.PortTypeConfig, Label: "Skills", Position: "bottom"},
			{Name: "mcp", Type: workflow.PortTypeConfig, Label: "MCP", Position: "bottom"},
			{Name: "agents", Type: workflow.PortTypeConfig, Label: "Agents", Position: "bottom"},
		},
		Outputs: []workflow.PortMeta{
			{Name: "response", Type: workflow.PortTypeText, Label: "Response", Position: "right"},
			{Name: "files", Type: workflow.PortTypeData, Label: "Files", Position: "right"},
			{Name: "image", Type: workflow.PortTypeData, Label: "Image", Position: "right"},
		},
		Fields: []workflow.FieldMeta{
			{Name: "label", Type: "string", Required: true, Description: "Display name"},
			{Name: "agent_id", Type: "string", Description: "Stored agent ID; its system prompt, model, skills, MCP sets, built-in tools and workflows are used"},
			{Name: "provider", Type: "string", Description: "Provider key (required without agent_id; overrides the agent's provider)"},
			{Name: "model", Type: "string", Description: "Model name (overrides the agent's model)"},
			{Name: "system_prompt", Type: "string", Description: "System prompt (appended to the agent's system prompt)"},
			{Name: "max_iterations", Type: "number", Default: 10, Description: "Max tool call iterations (>= 1; clamped to platform ceiling)"},
		},
		Color: "purple",
	}
}

func (n *agentCallNode) Validate(_ context.Context, reg *workflow.Registry) error {
	if n.agentID == "" && n.providerKey == "" {
		return fmt.Errorf("agent_call: 'provider' is required when 'agent_id' is not set")
	}

	if reg.ProviderLookup == nil {
		return fmt.Errorf("agent_call: no provider lookup configured")
	}

	// Reject the legacy "0 = unlimited" sentinel — runaway loops were
	// the leading cause of the 2026-04 token-burn incident. Use a real
	// number or omit the field to take the agent default. The platform
	// loop governor still clamps the effective value to its ceiling.
	if n.maxIterations == 0 {
		return fmt.Errorf("agent_call: max_iterations must be >= 1 (the legacy 0=unlimited mode is no longer supported)")
	}

	// Verify the provider exists if specified directly.
	if n.providerKey != "" {
		_, _, err := reg.ProviderLookup(n.providerKey)
		if err != nil {
			return fmt.Errorf("agent_call: provider %q: %w", n.providerKey, err)
		}
	}

	return nil
}

func (n *agentCallNode) Run(ctx context.Context, reg *workflow.Registry, inputs map[string]any) (workflow.NodeResult, error) {
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "node", Name: "agent_call"}); err != nil {
		return nil, err
	}
	reg = workflow.NewRegistryWithDependencies(workflow.ScopeDependencies(ctx, *reg.Dependencies), reg.RunInputs)
	// 1. Load Agent preset if configured.
	var preset *service.Agent
	if n.agentID != "" {
		if reg.AgentLookup == nil {
			return nil, fmt.Errorf("agent_call: agent lookup not configured")
		}
		var err error
		preset, err = reg.AgentLookup(ctx, n.agentID)
		if err != nil {
			return nil, fmt.Errorf("agent_call: agent %q: %w", n.agentID, err)
		}
		if preset == nil {
			return nil, fmt.Errorf("agent_call: agent %q not found", n.agentID)
		}
	}

	// 2. Resolve provider key.
	providerKey := n.providerKey
	if providerKey == "" && preset != nil {
		providerKey = preset.Config.Provider
	}
	if providerKey == "" {
		return nil, fmt.Errorf("agent_call: no provider specified (node or agent preset)")
	}

	provider, defaultModel, err := reg.ProviderLookup(providerKey)
	if err != nil {
		return nil, fmt.Errorf("agent_call: provider %q: %w", providerKey, err)
	}

	// 3. Resolve model.
	model := n.model
	if model == "" && preset != nil {
		model = preset.Config.Model
	}
	if model == "" {
		model = defaultModel
	}

	// ─── Collect Tools ───

	// toolHandlerInfo holds handler body and type for executable tools configured
	// independently from documentation skills.
	type toolHandlerInfo struct {
		handler     string
		handlerType string // "builtin" | "workflow" | "agent" | inline JS body
	}

	// toolHandlers maps tool names to independently configured handlers.
	toolHandlers := make(map[string]toolHandlerInfo)
	builtinAvailability := make(map[string]func(context.Context) bool)

	// MCP tools from URLs and sets are named over all their sources at once
	// (service.PlanMCPToolNames): a name two servers serve is qualified per
	// server and routed to that server only. mcpToolNames maps an exposed
	// client tool to its client, mcpSetToolMap an exposed set tool to its set,
	// and mcpRemoteNames an exposed name to the name its server knows.
	mcpToolNames := make(map[string]service.MCPClient)
	mcpSetToolMap := make(map[string]string)
	mcpRemoteNames := make(map[string]string)
	type mcpSource struct {
		key, label string
		client     service.MCPClient
		setName    string
		tools      []service.Tool
	}
	var mcpSources []mcpSource

	// mcpClients holds initialized MCP clients (closed at the end).
	var mcpClients []service.MCPClient
	defer func() {
		for _, c := range mcpClients {
			_ = c.Close()
		}
	}()

	var allTools []service.Tool
	// mcpTools are the MCP tools (URLs and sets) in the order discovered;
	// MCP code mode moves them behind code_execute.
	var mcpTools []service.Tool

	// ─── Merge MCP URLs from static config + agent preset + edge inputs ───

	// Log received input keys for debugging connectivity issues
	inputKeys := make([]string, 0, len(inputs))
	for k := range inputs {
		inputKeys = append(inputKeys, k)
	}
	logi.Ctx(ctx).Debug("agent_call: input keys", "keys", inputKeys)

	// Start with node config URLs
	mcpURLs := append([]string{}, n.mcpURLs...)
	// Add preset URLs
	if preset != nil {
		mcpURLs = append(mcpURLs, preset.Config.MCPs...)
	}

	inputMCPSets, inputMCPURLs := mcpConfigInput(inputs["mcp"])
	mcpURLs = append(mcpURLs, inputMCPURLs...)
	uniqueMCPs := uniqueStrings(mcpURLs)

	// Agent connection bindings must precede every MCP connection: OAuth
	// upstreams with the "agent" account source read them while connecting.
	// Skill-level overrides are applied once the skill runtime is resolved.
	if preset != nil {
		ctx = workflow.ContextWithAgentConnections(ctx, preset.Config.Connections, nil)
	}

	// 1. MCP tools (named once the sets are listed, below)
	for _, url := range uniqueMCPs {
		client, err := service.NewExecutionHTTPMCPClient(ctx, url)
		if err != nil {
			logi.Ctx(ctx).Warn("agent_call: failed to connect to MCP server, skipping",
				"url", url, "error", err)
			continue
		}
		mcpClients = append(mcpClients, client)

		tools, err := client.ListTools(ctx)
		if err != nil {
			logi.Ctx(ctx).Warn("agent_call: failed to list MCP tools, skipping",
				"url", url, "error", err)
			continue
		}

		mcpSources = append(mcpSources, mcpSource{key: "url:" + url, label: service.MCPServerLabel(url), client: client, tools: tools})
	}

	// 2. Skill instructions — LAZY (progressive disclosure).
	//
	// Skills are resolved into a SkillRuntime catalog up-front (single DB
	// pass per attached skill), but their Markdown instructions are not
	// injected into the LLM context until the LLM activates each one via
	// the `load_skill` meta-tool. The catalog and the meta-tool are added
	// below in the system-prompt and llmTools build sections.
	var extraSkillNames []string
	extraSkillNames = append(extraSkillNames, n.skillNames...)
	extraSkillNames = append(extraSkillNames, inputStrings(inputs["skills"])...)

	var presetSkillRefs []service.SkillRef
	if preset != nil {
		presetSkillRefs = preset.Config.Skills
	}
	activateSkill := strings.TrimSpace(toString(inputs["activate_skill"]))
	if activateSkill != "" {
		extraSkillNames = append(extraSkillNames, activateSkill)
	}

	skillRuntime, err := workflow.NewSkillRuntime(ctx, reg.SkillLookup, presetSkillRefs, extraSkillNames,
		func(name string, lookupErr error) {
			logi.Ctx(ctx).Warn("agent_call: skill lookup failed, skipping",
				"skill", name, "error", lookupErr)
		})
	if err != nil {
		return nil, fmt.Errorf("agent_call: skill runtime: %w", err)
	}
	if preset != nil {
		ctx = workflow.ContextWithAgentConnections(ctx, preset.Config.Connections, skillRuntime.ConnectionOverrides(preset.Config.Skills))
	}
	activatedSkillPrompt := ""
	if activateSkill != "" {
		activatedSkillPrompt, err = skillRuntime.HandleLoadSkill(map[string]any{"skill_name": activateSkill})
		if err != nil {
			return nil, fmt.Errorf("agent_call: activate forked skill: %w", err)
		}
	}
	logi.Ctx(ctx).Info("agent_call: skill catalog ready",
		"count", len(skillRuntime.Catalog()))
	var extraSets []string
	if reg.MCPSetToolLister != nil && reg.MCPSetToolCaller != nil {
		setNames := skillRuntime.ToolSetNames()
		if preset != nil {
			setNames = append(append([]string{}, preset.Config.MCPSets...), setNames...)
		}
		setNames = append(setNames, inputMCPSets...)
		for _, setName := range uniqueStrings(setNames) {
			tools, listErr := reg.MCPSetToolLister(ctx, setName)
			if listErr != nil {
				logi.Ctx(ctx).Warn("agent_call: failed to load MCP set tools", "set", setName, "error", listErr)
				continue
			}
			extraSets = append(extraSets, setName)
			if reg.AgentExtras != nil {
				// Served once for the whole run below, so a loaded skill stays held.
				_, tools = service.SplitMCPCodeModeTools(tools)
			}
			mcpSources = append(mcpSources, mcpSource{key: "set:" + setName, label: setName, setName: setName, tools: tools})
		}
	}
	nameGroups := make([]service.MCPNameGroup, 0, len(mcpSources))
	for _, src := range mcpSources {
		group := service.MCPNameGroup{Key: src.key, Label: src.label}
		for _, t := range src.tools {
			group.Tools = append(group.Tools, t.Name)
		}
		nameGroups = append(nameGroups, group)
	}
	namePlan := service.PlanMCPToolNames(nameGroups)
	for _, src := range mcpSources {
		for _, t := range src.tools {
			name := namePlan.Names[src.key][t.Name]
			if mcpToolNames[name] != nil || mcpSetToolMap[name] != "" {
				continue
			}
			if name != t.Name {
				mcpRemoteNames[name] = t.Name
			}
			if src.setName != "" {
				mcpSetToolMap[name] = src.setName
			} else {
				mcpToolNames[name] = src.client
			}
			t.Name = name
			allTools = append(allTools, t)
			mcpTools = append(mcpTools, t)
		}
	}
	remoteName := func(name string) string {
		if remote, ok := mcpRemoteNames[name]; ok {
			return remote
		}
		return name
	}
	if len(inputMCPSets) > 0 && (reg.MCPSetToolLister == nil || reg.MCPSetToolCaller == nil) {
		logi.Ctx(ctx).Warn("agent_call: MCP sets connected but MCP set runtime is unavailable",
			"sets", inputMCPSets)
	}
	spaceTools := map[string]*service.CodeModeToolset{}
	refs := n.spaceMCPInput(inputs["mcp"])
	if preset != nil {
		refs = append(refs, preset.Config.DeveloperMCP...)
	}
	if len(refs) > 0 && reg.SpaceMCPTools != nil {
		if set := reg.SpaceMCPTools(ctx, uniqueStrings(refs)); set != nil {
			for _, t := range set.Tools {
				if mcpToolNames[t.Name] != nil || mcpSetToolMap[t.Name] != "" || spaceTools[t.Name] != nil {
					continue
				}
				spaceTools[t.Name] = set
				allTools = append(allTools, t)
				mcpTools = append(mcpTools, t)
			}
		}
	}

	var extras *workflow.AgentExtras
	if reg.AgentExtras != nil && (preset != nil || len(extraSets) > 0 || len(uniqueMCPs) > 0 || len(refs) > 0) {
		extras = reg.AgentExtras(ctx, workflow.AgentExtrasRequest{Agent: preset, MCPSets: extraSets, MCPURLs: uniqueMCPs, SpaceMCP: uniqueStrings(refs)})
	}
	extraTools := map[string]bool{}
	if extras != nil {
		defer extras.Close()
		for _, t := range extras.Toolset.Tools {
			if mcpToolNames[t.Name] == nil && mcpSetToolMap[t.Name] == "" && spaceTools[t.Name] == nil {
				extraTools[t.Name] = true
				allTools = append(allTools, t)
			}
		}
	}

	// 3. Builtin tools (from agent preset config).
	if preset != nil && len(preset.Config.BuiltinTools) > 0 && reg.BuiltinToolDispatcher != nil {
		enabledSet := make(map[string]bool, len(preset.Config.BuiltinTools))
		for _, name := range preset.Config.BuiltinTools {
			enabledSet[name] = true
		}
		for _, def := range reg.BuiltinToolDefs {
			if service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: def.Name}) != nil {
				continue
			}
			if def.Available != nil && !def.Available(ctx) {
				continue
			}
			if !enabledSet[def.Name] {
				continue
			}
			allTools = append(allTools, service.Tool{
				Name:        def.Name,
				Description: def.Description,
				InputSchema: def.InputSchema,
			})
			toolHandlers[def.Name] = toolHandlerInfo{
				handler:     def.Name,
				handlerType: "builtin",
			}
			builtinAvailability[def.Name] = def.Available
		}
	}
	if skillRuntime.HasFork() && reg.BuiltinToolDispatcher != nil {
		for _, def := range reg.BuiltinToolDefs {
			if def.Name != "agent_run_status" && def.Name != "agent_run_cancel" {
				continue
			}
			if service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: def.Name}) != nil {
				continue
			}
			if _, exists := toolHandlers[def.Name]; exists {
				continue
			}
			allTools = append(allTools, service.Tool{Name: def.Name, Description: def.Description, InputSchema: def.InputSchema})
			toolHandlers[def.Name] = toolHandlerInfo{handler: def.Name, handlerType: "builtin"}
			builtinAvailability[def.Name] = def.Available
		}
	}

	// 3b. Workflow tools (from agent preset config).
	//
	// AgentConfig.Workflows holds workflow NAMES the agent wants to use as
	// callable tools. Each resolves to `wf_<slug>` in the LLM's tool list and
	// dispatches through reg.WorkflowExecutor. This is the direct, explicit
	// alternative to wiring workflows through an MCP set.
	if preset != nil && len(preset.Config.Workflows) > 0 && reg.WorkflowByNameLookup != nil {
		for _, wfName := range preset.Config.Workflows {
			if wfName == "" {
				continue
			}
			wf, err := reg.WorkflowByNameLookup(ctx, wfName)
			if err != nil {
				logi.Ctx(ctx).Warn("agent_call: failed to look up attached workflow",
					"workflow", wfName, "error", err)
				continue
			}
			if wf == nil {
				logi.Ctx(ctx).Warn("agent_call: attached workflow not found", "workflow", wfName)
				continue
			}
			toolDef := buildWorkflowToolDef(wf)
			allTools = append(allTools, toolDef)
			toolHandlers[toolDef.Name] = toolHandlerInfo{
				handler:     wf.ID, // store ID; executor will re-fetch if needed
				handlerType: "workflow",
			}
		}
	}

	// 4. Sub-agents (Delegates)
	// Collect agent IDs from input port "agents".
	uniqueAgentIDs := uniqueStrings(inputStrings(inputs["agents"]))

	for _, agentID := range uniqueAgentIDs {
		if reg.AgentLookup == nil {
			logi.Ctx(ctx).Warn("agent_call: agent lookup not configured, skipping sub-agent", "agent_id", agentID)
			continue
		}
		subAgent, err := reg.AgentLookup(ctx, agentID)
		if err != nil {
			logi.Ctx(ctx).Warn("agent_call: failed to look up sub-agent, skipping",
				"agent_id", agentID, "error", err)
			continue
		}
		if subAgent == nil {
			logi.Ctx(ctx).Warn("agent_call: sub-agent not found, skipping", "agent_id", agentID)
			continue
		}

		// Create a tool for this agent.
		// Sanitize name for tool use (alphanumeric + underscores).
		safeName := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
				return r
			}
			return '_'
		}, subAgent.Name)
		toolName := "delegate_to_" + strings.ToLower(safeName)

		toolDesc := fmt.Sprintf("Delegate a task to %s. %s", subAgent.Name, subAgent.Config.Description)
		tool := service.Tool{
			Name:        toolName,
			Description: toolDesc,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"task": map[string]any{
						"type":        "string",
						"description": "The task or instruction to delegate to the agent.",
					},
				},
				"required": []string{"task"},
			},
		}

		allTools = append(allTools, tool)

		// Register a special handler type for sub-agents.
		toolHandlers[toolName] = toolHandlerInfo{
			handler:     agentID, // Store ID as handler "body"
			handlerType: "agent", // New handler type
		}
	}

	// MCP code mode: the MCP tools stay dispatchable but leave the tool list;
	// the model reaches them through code_execute, listed in the prompt.
	mcpCodeModeCatalog := ""
	if preset != nil && preset.Config.MCPCodeMode && len(mcpTools) > 0 {
		if codeDef, ok := codeModeBuiltinDef(ctx, reg); ok {
			_, hidden := service.SplitMCPCodeModeTools(mcpTools)
			hiddenNames := make(map[string]bool, len(hidden))
			for _, t := range hidden {
				hiddenNames[t.Name] = true
			}
			kept := allTools[:0:0]
			for _, t := range allTools {
				if !hiddenNames[t.Name] {
					kept = append(kept, t)
				}
			}
			allTools = kept
			if _, exists := toolHandlers[codeDef.Name]; !exists {
				allTools = append(allTools, service.Tool{Name: codeDef.Name, Description: codeDef.Description, InputSchema: codeDef.InputSchema})
				toolHandlers[codeDef.Name] = toolHandlerInfo{handler: codeDef.Name, handlerType: "builtin"}
				builtinAvailability[codeDef.Name] = codeDef.Available
			}
			mcpCodeModeCatalog = service.MCPCodeModePrompt(hidden)
		}
	}

	// ─── Build System Prompt ───

	systemPrompt := n.systemPrompt
	if preset != nil && preset.Config.SystemPrompt != "" {
		if systemPrompt != "" {
			systemPrompt = preset.Config.SystemPrompt + "\n\n" + systemPrompt
		} else {
			systemPrompt = preset.Config.SystemPrompt
		}
	}
	if activatedSkillPrompt != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += activatedSkillPrompt
	}
	if catalog := skillRuntime.CatalogSystemPrompt(); catalog != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += catalog
	}
	if extras != nil && extras.Prompt != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += extras.Prompt
	}
	if mcpCodeModeCatalog != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += mcpCodeModeCatalog
	}

	// ─── Build Initial Prompt ───

	prompt := toString(inputs["prompt"])
	if prompt == "" {
		prompt = toString(inputs["text"])
		if prompt == "" {
			prompt = toString(inputs["data"])
		}
	}
	if prompt == "" {
		return nil, fmt.Errorf("agent_call: no prompt provided")
	}

	if ctxStr := toString(inputs["context"]); ctxStr != "" {
		prompt = prompt + "\n\nContext:\n" + ctxStr
	}

	// ─── Output directory ───
	//
	// Tools run with a per-invocation directory in the run workspace as their
	// working directory, and images the model returns directly are saved
	// there too. Everything left in it is emitted as "files", so a later node
	// (Email attachments) can use what the agent produced. Without a writable
	// run workspace the agent still runs, it just reports no files.
	outputRel := newRunOutputDir("agent")
	outputDir, outputErr := createRunOutputDir(ctx, outputRel)
	if outputErr != nil {
		logi.Ctx(ctx).Debug("agent_call: no run output directory", "error", outputErr)
		outputRel = ""
	} else {
		ctx = workflow.ContextWithWorkDir(ctx, outputDir)
		prompt += fmt.Sprintf("\n\nSave every file you produce (images, documents, …) in this directory: %s. Files saved there are passed on to the next workflow step automatically; mention them by file name in your answer.", outputDir)
	}
	inlineImageCount := 0
	finish := func(text string, extra map[string]any) (workflow.NodeResult, error) {
		out := map[string]any{"response": text, "files": []any{}}
		for k, v := range extra {
			out[k] = v
		}
		if outputRel != "" {
			files, err := collectRunOutputFiles(ctx, outputRel)
			if err != nil {
				logi.Ctx(ctx).Warn("agent_call: collect output files", "error", err)
			}
			if len(files) > 0 {
				out["files"] = runFileRefsToAny(files)
				for _, f := range files {
					if strings.HasPrefix(f.ContentType, "image/") {
						out["image"] = f.ToMap()
						break
					}
				}
			}
		}
		return workflow.NewResult(out), nil
	}
	// ─── Build Messages ───

	var messages []service.Message
	if systemPrompt != "" {
		messages = append(messages, service.Message{
			Role:    "system",
			Content: systemPrompt,
		})
	}
	userContent, err := userMessageContent(ctx, prompt, inputs["attachments"])
	if err != nil {
		return nil, fmt.Errorf("agent_call: attachments: %w", err)
	}
	messages = append(messages, service.Message{
		Role:    "user",
		Content: userContent,
	})

	// ─── Agentic Loop ───

	// Resolve maxIterations.
	// -1 means the field was absent in the workflow node — defer to the
	// preset agent's MaxIterations, falling back to 10. The Validate()
	// path already rejects an explicit 0 (legacy "unlimited" sentinel)
	// at workflow create/update time. Apply the platform ceiling
	// through the loop governor so config-time clamps are observable.
	maxIterations := n.maxIterations
	if maxIterations == -1 {
		if preset != nil && preset.Config.MaxIterations > 0 {
			maxIterations = preset.Config.MaxIterations
		} else {
			maxIterations = 10
		}
	}
	if reg.LoopGov != nil {
		var presetMax int
		if preset != nil {
			presetMax = preset.Config.MaxIterations
		}
		// Pass node-configured value as taskMax (a per-call override
		// of the agent's default), preset as agentMax. ClampIterations
		// resolves precedence and applies the ceiling.
		maxIterations = reg.LoopGov.ClampIterations(presetMax, maxIterations)
	}

	// Resolve toolTimeout
	toolTimeout := n.toolTimeout
	if toolTimeout == -1 {
		if preset != nil && preset.Config.ToolTimeout > 0 {
			toolTimeout = time.Duration(preset.Config.ToolTimeout) * time.Second
		} else {
			toolTimeout = 60 * time.Second // Default
		}
	}

	// Build the base tool set sent to the LLM — handlers stripped because
	// LLM providers (OpenAI / Anthropic) only consume Name/Description/Schema.
	// Documentation skills add only the load/read meta-tools below.
	baseLLMTools := make([]service.Tool, 0, len(allTools)+1)
	for _, t := range allTools {
		baseLLMTools = append(baseLLMTools, service.Tool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: t.InputSchema,
		})
	}
	if skillRuntime.HasSkills() {
		baseLLMTools = append(baseLLMTools, skillRuntime.LoadSkillToolDef())
		if skillRuntime.HasResources() {
			baseLLMTools = append(baseLLMTools, skillRuntime.ReadSkillResourceToolDef())
		}
	}

	// Trace identity: one agent_call node run is one trace. The Registry
	// does not carry the owning workflow's identity, so the session is
	// left empty and the recorder's source ("workflow") plus agent
	// attribution locate the run.
	runTraceID := ulid.Make().String()
	runSessionID := ""
	// Inside a traced workflow run, the node joins that trace beneath the
	// node's span rather than starting a disconnected trace.
	if parent, ok := service.TraceParentFromContext(ctx); ok {
		runTraceID, runSessionID = parent.TraceID, parent.SessionID
	}
	reasoningEffort := ""
	if preset != nil {
		reasoningEffort = preset.Config.ReasoningEffort
	}
	observationContext := agentloop.ObservationContext{
		Source:          "workflow",
		TraceID:         runTraceID,
		SessionID:       runSessionID,
		AgentID:         n.agentID,
		RunID:           runTraceID,
		Provider:        providerKey,
		Model:           model,
		ReasoningEffort: reasoningEffort,
	}
	runName := "agent_call"
	if preset != nil && preset.Name != "" {
		runName = preset.Name
	}
	var runSpan *agentloop.RunSpan
	ctx, runSpan = agentloop.StartRun(ctx, &observationContext, runName)
	var runOutput string
	var runErr error
	if reg.RecordObservation != nil {
		defer func() {
			reg.RecordObservation(context.WithoutCancel(ctx), runSpan.Finish(prompt, runOutput, runErr))
		}()
	}
	toolResultRunID := n.agentID
	if toolResultRunID == "" {
		toolResultRunID = "agent_call"
	}

	// The legacy 0 = unlimited semantics is no longer supported; the
	// loop runs at most maxIterations times and the platform ceiling
	// is enforced by the governor's ClampIterations above.
	for iteration := 0; iteration < maxIterations; iteration++ {
		// Skills provide instructions only; executable tools come from the
		// node, built-ins, MCP, workflows, or agent configuration.
		llmTools := append([]service.Tool{}, baseLLMTools...)
		available := make([]service.Tool, 0, len(llmTools))
		for _, tool := range llmTools {
			if handler, ok := toolHandlers[tool.Name]; ok && handler.handlerType == "builtin" {
				if service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: tool.Name}) != nil {
					continue
				}
				if available := builtinAvailability[tool.Name]; available != nil && !available(ctx) {
					continue
				}
			}
			available = append(available, tool)
		}
		llmTools = available

		// Check for cancellation between iterations.
		if err := ctx.Err(); err != nil {
			runErr = fmt.Errorf("agent_call: cancelled: %w", err)
			return nil, runErr
		}

		// Check agent budget before making an LLM call.
		if n.agentID != "" && reg.CheckBudget != nil {
			if err := reg.CheckBudget(ctx, n.agentID); err != nil {
				runErr = fmt.Errorf("agent_call: budget exceeded: %w", err)
				return nil, runErr
			}
		}

		resp, callMessages, latencyMs, err := agentloop.CallProvider(
			ctx, reg.LoopGov, provider, model, n.agentID, "", messages, llmTools, reasoningEffort,
		)
		if err != nil {
			// Record the failed call for the usage dashboard before returning.
			if n.agentID != "" && reg.RecordUsage != nil {
				if usageErr := reg.RecordUsage(ctx, workflow.UsageEvent{
					AgentID:      n.agentID,
					Model:        model,
					Provider:     providerKey,
					LatencyMs:    latencyMs,
					Status:       "error",
					ErrorCode:    classifyLLMError(err),
					ErrorMessage: err.Error(),
				}); usageErr != nil {
					logi.Ctx(ctx).Warn("agent_call: failed to record error usage",
						"agent_id", n.agentID, "error", usageErr)
				}
			}
			// Observation: failed generation.
			if reg.RecordObservation != nil {
				reg.RecordObservation(ctx, agentloop.NewGenerationObservation(agentloop.GenerationObservationParams{
					Context: observationContext, Messages: callMessages, Tools: llmTools,
					LatencyMs: latencyMs, Iteration: iteration, Err: err,
					ErrorCode: classifyLLMError(err),
					Started:   time.Now().Add(-time.Duration(latencyMs) * time.Millisecond),
				}))
			}
			runErr = fmt.Errorf("agent_call: chat failed (iteration %d): %w", iteration, err)
			return nil, runErr
		}

		// Record token usage for cost tracking.
		if n.agentID != "" && reg.RecordUsage != nil && resp.Usage.TotalTokenCount() > 0 {
			if usageErr := reg.RecordUsage(ctx, workflow.UsageEvent{
				AgentID:   n.agentID,
				Model:     model,
				Provider:  providerKey,
				Usage:     resp.Usage,
				LatencyMs: latencyMs,
				Status:    "ok",
			}); usageErr != nil {
				logi.Ctx(ctx).Warn("agent_call: failed to record usage",
					"agent_id", n.agentID, "error", usageErr)
			}
		}

		// Observation: completed generation. The returned ID parents this
		// iteration's tool observations. Body capture gating (llm_audit
		// feature) happens server-side in the recorder.
		genObsID := ""
		if reg.RecordObservation != nil {
			genObsID = reg.RecordObservation(ctx, agentloop.NewGenerationObservation(agentloop.GenerationObservationParams{
				Context: observationContext, Messages: callMessages, Tools: llmTools,
				Response: resp, LatencyMs: latencyMs, Iteration: iteration,
				Started: time.Now().Add(-time.Duration(latencyMs) * time.Millisecond),
			}))
		}

		messages = append(messages, agentloop.AssistantMessage(resp))

		if len(resp.InlineImages) > 0 && outputRel != "" {
			saved, saveErr := saveInlineImages(ctx, outputRel, inlineImageCount, resp.InlineImages)
			inlineImageCount += len(saved)
			if saveErr != nil {
				logi.Ctx(ctx).Warn("agent_call: save generated images", "error", saveErr)
			}
		}

		// If the LLM is done (no tool calls), return the final answer.
		if resp.Finished || len(resp.ToolCalls) == 0 {
			runOutput = resp.Content
			return finish(resp.Content, nil)
		}

		// Execute tool calls and build tool results.
		var toolResults []service.ContentBlock
		iterationCtx := ctx
		for _, tc := range resp.ToolCalls {
			toolStarted := time.Now()
			toolObsID := ulid.Make().String()
			ctx, _ = service.WithTraceParent(iterationCtx, observationContext.TraceID, toolObsID, observationContext.SessionID)
			logi.Ctx(ctx).Debug("agent_call: tool call",
				"tool", tc.Name, "iteration", iteration)

			var result string
			var callErr error

			if tc.Name == workflow.LoadSkillToolName {
				// Activate a skill. Its SystemPrompt is embedded inline in
				// the tool_result text so the LLM picks it up on the next
				// turn — preserving correct assistant→user tool-call
				// sequencing for Anthropic/OpenAI providers.
				forkRequest, forked, forkErr := skillRuntime.ForkRequest(tc.Arguments)
				if forkErr != nil {
					callErr = forkErr
				} else if forked {
					if execErr := service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: "agent_run"}); execErr != nil {
						callErr = execErr
					} else if preset == nil {
						callErr = fmt.Errorf("forked skills require an agent preset")
					} else if reg.AgentRunner != nil {
						result, callErr = reg.AgentRunner(ctx, preset.ID, "agent_run", map[string]any{
							"agent": forkRequest.Agent, "task": forkRequest.Task,
							"context": forkRequest.Context, "background": forkRequest.Background,
							"_skill_id": forkRequest.Skill.ID, "_parent_trace_id": runTraceID,
						})
					} else if reg.AgentLookup == nil {
						callErr = fmt.Errorf("agent lookup not configured")
					} else {
						child, lookupErr := reg.AgentLookup(ctx, forkRequest.Agent)
						if lookupErr != nil || child == nil {
							callErr = fmt.Errorf("forked skill agent %q not found: %w", forkRequest.Agent, lookupErr)
						} else if !service.AgentAllowsSubagent(preset, child) {
							callErr = fmt.Errorf("agent %q is not in %q's subagent allowlist", child.Name, preset.Name)
						} else {
							result, callErr = runIsolatedSubagent(ctx, reg, child.ID, forkRequest.Task, forkRequest.Context, forkRequest.Skill.ID)
						}
					}
				} else {
					result, callErr = skillRuntime.HandleLoadSkill(tc.Arguments)
				}
			} else if tc.Name == workflow.ReadSkillResourceToolName {
				result, callErr = skillRuntime.HandleReadSkillResource(tc.Arguments)
			} else if setName, ok := mcpSetToolMap[tc.Name]; ok {
				toolCtx, cancel := context.WithTimeout(ctx, toolTimeout)
				result, callErr = reg.MCPSetToolCaller(toolCtx, setName, remoteName(tc.Name), tc.Arguments)
				cancel()
			} else if extraTools[tc.Name] {
				result, callErr = extras.Toolset.Call(ctx, tc.Name, tc.Arguments)
			} else if set := spaceTools[tc.Name]; set != nil {
				toolCtx, cancel := context.WithTimeout(ctx, toolTimeout)
				result, callErr = set.Call(toolCtx, tc.Name, tc.Arguments)
				cancel()
			} else if client := mcpToolNames[tc.Name]; client != nil {
				// Dispatch to the one MCP client serving this name.
				result, callErr = client.CallTool(ctx, remoteName(tc.Name), tc.Arguments)
			} else if hi, ok := toolHandlers[tc.Name]; ok {
				if err := workflow.AuthorizeToolHandler(ctx, tc.Name, hi.handlerType, "", hi.handler); err != nil {
					_, block := agentloop.ToolResult(reg.LoopGov, toolResultRunID, tc, "Error: execution authority denied")
					toolResults = append(toolResults, block)
					ctx = iterationCtx
					continue
				}
				switch hi.handlerType {
				case "bash":
					// Execute bash handler.
					result, callErr = workflow.ExecuteBashHandler(ctx, hi.handler, tc.Arguments, reg.VarLister, toolTimeout)
				case "builtin":
					// Execute builtin tool via dispatcher.
					builtinTimeout := toolTimeout
					if tc.Name == service.CodeModeToolName {
						builtinTimeout = service.CodeModeTimeout(toolTimeout)
					}
					toolCtx, cancel := context.WithTimeout(ctx, builtinTimeout)
					if tc.Name == service.CodeModeToolName {
						toolCtx = service.ContextWithCodeModeTools(toolCtx, codeModeProvider(codeModeSources{
							reg: reg, allTools: allTools, mcpTools: mcpTools,
							isBuiltin: func(name string) bool { return toolHandlers[name].handlerType == "builtin" },
							workflowID: func(name string) string {
								if h := toolHandlers[name]; h.handlerType == "workflow" {
									return h.handler
								}
								return ""
							},
							mcpSetToolMap: mcpSetToolMap, mcpToolNames: mcpToolNames, remoteName: remoteName,
							spaceTools:  spaceTools,
							toolTimeout: toolTimeout,
						}))
					}
					if reg.AgentRunner != nil && (tc.Name == "agent_run" || tc.Name == "agent_run_status" || tc.Name == "agent_run_cancel") {
						runnerArgs := make(map[string]any, len(tc.Arguments)+1)
						for key, value := range tc.Arguments {
							runnerArgs[key] = value
						}
						runnerArgs["_parent_trace_id"] = runTraceID
						result, callErr = reg.AgentRunner(toolCtx, n.agentID, tc.Name, runnerArgs)
					} else {
						result, callErr = reg.BuiltinToolDispatcher(service.ContextWithBuiltinToolScope(toolCtx, func(name string) bool { return toolHandlers[name].handlerType == "builtin" }), tc.Name, tc.Arguments)
					}
					cancel()
				case "workflow":
					// Execute an agent-attached workflow via the engine-owned executor.
					if reg.WorkflowExecutor == nil || reg.WorkflowLookup == nil {
						callErr = fmt.Errorf("workflow executor not configured")
					} else {
						wf, lookupErr := reg.WorkflowLookup(ctx, hi.handler)
						if lookupErr != nil || wf == nil {
							callErr = fmt.Errorf("workflow %s not found: %w", hi.handler, lookupErr)
						} else {
							result, callErr = reg.WorkflowExecutor(ctx, wf, tc.Arguments)
						}
					}
				case "agent":
					// Execute sub-agent.
					// hi.handler contains the agent ID.
					// tc.Arguments["task"] contains the prompt.
					task, _ := tc.Arguments["task"].(string)
					subAgentID := hi.handler

					result, callErr = runIsolatedSubagent(ctx, reg, subAgentID, task, "", "")
				default:
					// Arbitrary handlers receive only the non-secret variable view
					// prepared by the server. Secret references resolve only at
					// approved tool boundaries.
					result, callErr = workflow.ExecuteJSHandlerWithOptions(hi.handler, tc.Arguments, workflow.JSHandlerOptions{
						Context:   ctx,
						VarLookup: reg.VarLookup,
					})
				}
			} else {
				// No handler found — return error to the LLM.
				callErr = fmt.Errorf("no handler for tool %q", tc.Name)
			}

			if callErr != nil {
				result = fmt.Sprintf("Error: %v", callErr)
			}

			// Apply governor truncation before the result enters the
			// LLM message history. The runID for dump file naming is
			// best-effort: agent_call doesn't always have a stable
			// task id, so we use the agent id as a coarse namespace.
			result, block := agentloop.ToolResult(reg.LoopGov, toolResultRunID, tc, result)

			// Observation: tool call, parented to this iteration's
			// generation — the workflow agent_call node leaves the same
			// kind of trace as the org-delegation / chat-session loops.
			ctx = iterationCtx
			if reg.RecordObservation != nil {
				toolObs := agentloop.NewToolObservation(agentloop.ToolObservationParams{
					Context: observationContext, ParentObservationID: genObsID,
					Tool: tc, Output: result, LatencyMs: time.Since(toolStarted).Milliseconds(),
					Iteration: iteration, Err: callErr, Metadata: subagentToolMetadata(result), Started: toolStarted,
				})
				toolObs.ID = toolObsID
				reg.RecordObservation(ctx, toolObs)
			}

			toolResults = append(toolResults, block)
		}
		ctx = iterationCtx

		messages = append(messages, service.Message{
			Role:    "user",
			Content: toolResults,
		})
	}

	// Max iterations reached — return whatever content we have.
	// Extract the last assistant text.
	lastContent := ""
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "assistant" {
			if s, ok := messages[i].Content.(string); ok {
				lastContent = s
				break
			}
			if blocks, ok := messages[i].Content.([]service.ContentBlock); ok {
				for _, b := range blocks {
					if b.Type == "text" && b.Text != "" {
						lastContent = b.Text
						break
					}
				}
				break
			}
		}
	}

	runOutput = lastContent
	return finish(lastContent, map[string]any{"text": lastContent})
}

// inputStrings reads an edge input that may be one string or a list of
// strings, trimming entries and dropping empty ones.
func inputStrings(v any) []string {
	var raw []string
	switch v := v.(type) {
	case string:
		raw = []string{v}
	case []string:
		raw = v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// mcpConfigInput splits what arrived on agent_call's "mcp" port into MCP set
// names and raw URLs. mcp_config emits {mcp_sets, urls}; edges from older
// graphs or other nodes may still deliver a URL string or list, which is kept
// as URLs.
func mcpConfigInput(v any) (sets, urls []string) {
	switch val := v.(type) {
	case map[string]any:
		return inputStrings(val["mcp_sets"]), inputStrings(val["urls"])
	case []any:
		for _, item := range val {
			s, u := mcpConfigInput(item)
			sets = append(sets, s...)
			urls = append(urls, u...)
		}
		return sets, urls
	default:
		return nil, inputStrings(v)
	}
}

// uniqueStrings drops empty and repeated entries, keeping first-seen order.
func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	var out []string
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
