package server

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// executionSkillLookup resolves a skill by ID, then by name, after checking
// that the bound execution identity may use it. It is nil without a store.
func (s *Server) executionSkillLookup(ctx context.Context) func(string) (*service.Skill, error) {
	if s.skillStore == nil {
		return nil
	}
	return func(nameOrID string) (*service.Skill, error) {
		if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "skills.use", ResourceID: nameOrID}); err != nil {
			return nil, err
		}
		return s.lookupSkill(ctx, nameOrID)
	}
}

// storeSkillLookup is executionSkillLookup without the admission check, for
// workflow registries whose nodes apply their own.
func (s *Server) storeSkillLookup(ctx context.Context) func(string) (*service.Skill, error) {
	if s.skillStore == nil {
		return nil
	}
	return func(nameOrID string) (*service.Skill, error) {
		return s.lookupSkill(ctx, nameOrID)
	}
}

func (s *Server) lookupSkill(ctx context.Context, nameOrID string) (*service.Skill, error) {
	skill, err := s.skillStore.GetSkill(ctx, nameOrID)
	if err != nil || skill != nil {
		return skill, err
	}
	return s.skillStore.GetSkillByName(ctx, nameOrID)
}

// agentMCPTools is the MCP surface of one agent run: server-side MCP-set tools
// dispatched in process, and tools served by connected MCP clients (gateway
// loopback for MCP servers, set URLs, legacy mcp_urls and set upstreams).
// Every loop builds it the same way so a tool an agent can use in Sessions is
// also usable through org delegation.
type agentMCPTools struct {
	server    *Server
	logPrefix string
	// accept may refuse a tool (for example on a name collision); refused
	// tools are neither advertised nor dispatched. Nil accepts everything.
	accept func(service.Tool) bool

	tools       []service.Tool
	setTools    map[string]string // exposed tool name -> MCP set name
	clientTools map[string]service.MCPClient
	// remote maps an exposed name to the name its server knows, where the
	// two differ (a name several servers serve is qualified).
	remote     map[string]string
	spaceTools map[string]*service.CodeModeToolset
	clients    []service.MCPClient
	// groups are the tool sources in connection order; names are planned
	// over all of them (planMCPToolNames) each time one is added.
	groups    []agentMCPGroup
	connected map[string]bool
	// features carries the connected servers' instructions and resources.
	features mcpFeatureSet
	// developer holds the agent's dev_* tools (agent-developer-tools.go).
	developer *service.CodeModeToolset
	// developerMode is how their commands are approved (ask or auto).
	developerMode string
	// featuresOnly connects servers for their instructions, resources and
	// skills; their tools are listed elsewhere (agent_call nodes).
	featuresOnly bool
}

// agentMCPGroup is one server's tools: an MCP set's server-side tools
// (setName) or a connected client's.
type agentMCPGroup struct {
	key, label string
	setName    string
	client     service.MCPClient
	tools      []service.Tool
}

func (s *Server) newAgentMCPTools(logPrefix string, accept func(service.Tool) bool) *agentMCPTools {
	return &agentMCPTools{
		server:      s,
		logPrefix:   logPrefix,
		accept:      accept,
		setTools:    map[string]string{},
		clientTools: map[string]service.MCPClient{},
		remote:      map[string]string{},
		connected:   map[string]bool{},
	}
}

// Connect resolves setNames (skipping sets the identity may not use) and
// connects every resulting MCP endpoint plus urls. Failures are logged and
// skipped, never fatal, so one unreachable server does not stop the run.
//
// A set with server-side tools serves its upstreams' tools too (its runtime
// names them); those upstreams are still connected, for their instructions
// and resources, but their tools are not listed twice. The same endpoint
// reached twice is one server, connected once.
func (m *agentMCPTools) Connect(ctx context.Context, setNames, urls []string) {
	s := m.server
	type endpoint struct{ url, label string }
	var endpoints []endpoint
	for _, url := range urls {
		endpoints = append(endpoints, endpoint{url: url, label: mcpServerLabel(url)})
	}
	type upstreamRef struct {
		upstream  service.MCPUpstream
		withTools bool
	}
	var upstreams []upstreamRef

	if s.mcpSetStore != nil {
		for _, setName := range setNames {
			if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "mcp.use", ResourceID: setName}) != nil {
				continue
			}
			set, err := s.mcpSetStore.GetMCPSetByName(ctx, setName)
			if err != nil || set == nil {
				slog.Warn(m.logPrefix+": MCP set not found", "set", setName, "error", err)
				continue
			}
			for _, serverName := range set.Servers {
				endpoints = append(endpoints, endpoint{url: fmt.Sprintf("http://127.0.0.1:%s%s/gateway/v1/mcp/%s", s.config.Port, s.config.BasePath, serverName), label: serverName})
			}
			for _, url := range set.URLs {
				endpoints = append(endpoints, endpoint{url: url, label: mcpServerLabel(url)})
			}

			serverSide := len(set.Config.InlineTools) > 0 || len(set.Config.HTTPTools) > 0 || len(set.Config.EnabledBuiltinTools) > 0 || len(set.Config.WorkflowIDs) > 0
			for _, upstream := range set.Config.MCPUpstreams {
				upstreams = append(upstreams, upstreamRef{upstream: upstream, withTools: !serverSide})
			}
			if serverSide {
				m.addSetGroup(ctx, setName)
			}
		}
	}

	for _, e := range endpoints {
		if m.connected["url:"+e.url] {
			continue
		}
		m.connected["url:"+e.url] = true
		client, err := service.NewExecutionHTTPMCPClient(ctx, e.url)
		if err != nil {
			slog.Warn(m.logPrefix+": failed to connect to MCP server, skipping", "url", e.url, "error", err)
			continue
		}
		m.addClientAs(ctx, client, e.url, e.label, true)
	}
	for _, ref := range upstreams {
		label := ref.upstream.URL + ref.upstream.Command
		id := "upstream:" + mcpUpstreamIdentity(ref.upstream)
		if m.connected[id] {
			continue
		}
		m.connected[id] = true
		client, err := s.newExecutionMCPClient(ctx, ref.upstream)
		if err != nil {
			slog.Warn(m.logPrefix+": failed to connect to MCP upstream, skipping", "upstream", label, "error", err)
			continue
		}
		m.addClientAs(ctx, client, label, mcpUpstreamLabel(ref.upstream), ref.withTools)
	}
}

// addSetGroup lists a set's server-side tools as one source.
func (m *agentMCPTools) addSetGroup(ctx context.Context, setName string) {
	if m.featuresOnly || m.connected["set:"+setName] {
		return
	}
	m.connected["set:"+setName] = true
	tools, err := m.server.listExecutionMCPSetTools(ctx, setName)
	if err != nil {
		slog.Warn(m.logPrefix+": failed to list MCP set tools", "set", setName, "error", err)
		return
	}
	m.groups = append(m.groups, agentMCPGroup{key: "set:" + setName, label: setName, setName: setName, tools: tools})
	m.plan()
}

// ConnectSets adds each set as one tool source, served by the set's own
// runtime (the one CallMCPSetToolAPI uses): the set's name labels its tools
// when a name is shared. The Chats page names the sets it lists the same
// way (_ui/src/lib/helper/mcp-tool-names.ts), so a code_execute script sees
// the names the page shows. Sets are connected in sorted order, as the page
// plans them.
func (m *agentMCPTools) ConnectSets(ctx context.Context, setNames []string) {
	names := slices.Clone(setNames)
	slices.Sort(names)
	for _, setName := range slices.Compact(names) {
		if setName == "" || m.connected["runtime:"+setName] {
			continue
		}
		m.connected["runtime:"+setName] = true
		if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "mcp.use", ResourceID: setName}); err != nil {
			continue
		}
		runtime, err := m.server.newMCPRuntimeBuilder().buildSet(ctx, setName)
		if err != nil {
			slog.Warn(m.logPrefix+": failed to load MCP set", "set", setName, "error", err)
			continue
		}
		m.addClientAs(ctx, &mcpRuntimeClient{ctx: ctx, runtime: runtime, setName: setName}, setName, setName, true)
	}
}

// mcpRuntimeClient serves an MCP set runtime as a client. Each tool keeps
// the set's per-tool execution policy, as the per-run set path applies it.
type mcpRuntimeClient struct {
	ctx     context.Context
	runtime *mcpRuntime
	setName string
}

func (c *mcpRuntimeClient) ListTools(ctx context.Context) ([]service.Tool, error) {
	var out []service.Tool
	for _, tool := range c.runtime.ListTools(ctx) {
		if workflow.AuthorizeMCPSetTool(ctx, c.setName, tool.Name) == nil {
			out = append(out, tool)
		}
	}
	return out, nil
}

func (c *mcpRuntimeClient) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if err := workflow.AuthorizeMCPSetTool(ctx, c.setName, name); err != nil {
		return "", err
	}
	return c.runtime.CallTool(ctx, name, args)
}

func (c *mcpRuntimeClient) Close() error {
	closeMCPRuntime(c.ctx, c.runtime)
	return nil
}

// AddSetTools advertises a set's server-side tools without connecting its
// endpoints. Paired MCP sets migrated from legacy skill tools carry only those.
func (m *agentMCPTools) AddSetTools(ctx context.Context, setNames []string) {
	for _, setName := range setNames {
		m.addSetGroup(ctx, setName)
	}
}

func (m *agentMCPTools) addClient(ctx context.Context, client service.MCPClient, label string) {
	m.addClientAs(ctx, client, label, mcpServerLabel(label), true)
}

// addClientAs connects a server; prefix labels its tools when a name is
// shared. withTools false keeps only its instructions and resources.
func (m *agentMCPTools) addClientAs(ctx context.Context, client service.MCPClient, label, prefix string, withTools bool) {
	m.clients = append(m.clients, client)
	m.features.add(client, mcpServerLabel(label))
	if !withTools || m.featuresOnly {
		return
	}
	tools, err := client.ListTools(ctx)
	if err != nil {
		slog.Warn(m.logPrefix+": failed to list MCP tools, skipping", "server", label, "error", err)
		return
	}
	m.groups = append(m.groups, agentMCPGroup{key: fmt.Sprintf("client:%d", len(m.clients)), label: prefix, client: client, tools: tools})
	m.plan()
}

// plan names every group's tools (planMCPToolNames: a name several servers
// serve is qualified in each) and rebuilds the dispatch tables. Resource and
// skill tools (list_mcp_resources, …) take no part: every server answers
// them alike, so the first keeps the name, as on the Chats page. Space
// tools, added last, keep their own (already prefixed) names.
func (m *agentMCPTools) plan() {
	groups := make([]mcpNameGroup, 0, len(m.groups))
	for _, g := range m.groups {
		names := make([]string, 0, len(g.tools))
		seen := map[string]bool{}
		for _, tool := range g.tools {
			if !seen[tool.Name] && !isMCPFeatureTool(tool.Name) {
				seen[tool.Name] = true
				names = append(names, tool.Name)
			}
		}
		groups = append(groups, mcpNameGroup{Key: g.key, Label: g.label, Tools: names})
	}
	plan := planMCPToolNames(groups)

	var space []service.Tool
	for _, tool := range m.tools {
		if m.spaceTools[tool.Name] != nil {
			space = append(space, tool)
		}
	}
	m.tools = m.tools[:0:0]
	m.setTools = map[string]string{}
	m.clientTools = map[string]service.MCPClient{}
	m.remote = map[string]string{}
	for _, g := range m.groups {
		for _, tool := range g.tools {
			name := tool.Name
			if !isMCPFeatureTool(name) {
				name = plan.Names[g.key][tool.Name]
			}
			if m.setTools[name] != "" || m.clientTools[name] != nil {
				continue
			}
			exposed := tool
			exposed.Name = name
			if m.accept != nil && !m.accept(exposed) {
				continue
			}
			m.tools = append(m.tools, exposed)
			if name != tool.Name {
				m.remote[name] = tool.Name
			}
			if g.setName != "" {
				m.setTools[name] = g.setName
			} else {
				m.clientTools[name] = g.client
			}
		}
	}
	for _, tool := range space {
		if m.setTools[tool.Name] != "" || m.clientTools[tool.Name] != nil {
			delete(m.spaceTools, tool.Name)
			continue
		}
		m.tools = append(m.tools, tool)
	}
}

// RemoteName is the name the serving server (or MCP set) knows a tool by;
// admission for set tools is checked against it.
func (m *agentMCPTools) RemoteName(name string) string {
	if m != nil {
		if remote, ok := m.remote[name]; ok {
			return remote
		}
	}
	return name
}

// Tools returns the advertised tool definitions in discovery order, followed
// by the resource tools when a connected server exposes resources. Resource
// tools bypass accept (which may record names as a side effect); callers
// with their own name table add ResourceTools explicitly.
func (m *agentMCPTools) Tools() []service.Tool {
	if m == nil {
		return nil
	}
	resourceTools := m.features.Tools()
	if len(resourceTools) == 0 {
		return m.tools
	}
	out := append([]service.Tool(nil), m.tools...)
	for _, tool := range resourceTools {
		if m.setTools[tool.Name] == "" && m.clientTools[tool.Name] == nil {
			out = append(out, tool)
		}
	}
	return out
}

// ResourceTools returns list_mcp_resources / read_mcp_resource when a
// connected server exposes resources.
func (m *agentMCPTools) ResourceTools() []service.Tool {
	if m == nil {
		return nil
	}
	return m.features.Tools()
}

// InstructionsPrompt returns the connected servers' usage instructions as a
// system-prompt section, or "".
func (m *agentMCPTools) InstructionsPrompt() string {
	if m == nil {
		return ""
	}
	prompt := m.features.Prompt()
	if m.developer != nil {
		prompt = strings.TrimSpace(prompt + "\n\n" + developerRunPrompt)
	}
	return prompt
}

// SetName reports the MCP set serving name in process, if any.
func (m *agentMCPTools) SetName(name string) (string, bool) {
	setName, ok := m.setTools[name]
	return setName, ok
}

// Owns reports whether name is dispatched by Call.
func (m *agentMCPTools) Owns(name string) bool {
	if m == nil {
		return false
	}
	return m.spaceTools[name] != nil || m.setTools[name] != "" || m.clientTools[name] != nil || m.features.Owns(name) || m.ownsDeveloper(name)
}

// Call dispatches an owned tool by its exposed name. MCP-set tools are bounded by timeout (zero
// leaves ctx as is) and re-check set/tool admission; client tools use ctx
// directly, since the MCP client applies its own transport limits.
func (m *agentMCPTools) Call(ctx context.Context, name string, args map[string]any, timeout time.Duration) (string, error) {
	if set := m.spaceTools[name]; set != nil {
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		return set.Call(ctx, name, args)
	}
	if setName := m.setTools[name]; setName != "" {
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		return m.server.callExecutionMCPSetTool(ctx, setName, m.RemoteName(name), args)
	}
	// Each name has exactly one server; there is no fallback to another
	// server that happens to serve a tool of the same name.
	if client := m.clientTools[name]; client != nil {
		return client.CallTool(ctx, m.RemoteName(name), args)
	}
	if m.features.Owns(name) {
		return m.features.Call(ctx, name, args)
	}
	// dev_* tools carry their own timeouts (a clone or a build may run long).
	if m.ownsDeveloper(name) {
		return m.developer.Call(ctx, name, args)
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

// Close closes every connected MCP client.
func (m *agentMCPTools) Close() {
	if m == nil {
		return
	}
	for _, client := range m.clients {
		_ = client.Close()
	}
	m.clients = nil
}

// agentBuiltinTools returns the definitions of the named built-in tools the
// bound identity may run. agent_run is withheld at the subagent depth limit,
// and unknown names are logged rather than advertised.
func agentBuiltinTools(ctx context.Context, names []string, logPrefix string) []service.Tool {
	var tools []service.Tool
	for _, name := range names {
		if name == "agent_run" && subagentDepthFromContext(ctx) >= maxSubagentDepth {
			continue
		}
		if service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: name}) != nil {
			continue
		}
		if !isKnownBuiltinTool(name) {
			slog.Warn(logPrefix+": unknown builtin tool in agent config", "tool", name)
			continue
		}
		if bt, ok := builtinToolByName(name); ok {
			tools = append(tools, service.Tool{Name: bt.Name, Description: bt.Description, InputSchema: bt.InputSchema})
		}
	}
	return tools
}

// forkStatusBuiltinTools returns agent_run_status / agent_run_cancel for runs
// whose skills fork background subagents, skipping names already present.
func forkStatusBuiltinTools(ctx context.Context, present func(string) bool) []service.Tool {
	var tools []service.Tool
	for _, name := range []string{"agent_run_status", "agent_run_cancel"} {
		if present(name) || service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: name}) != nil {
			continue
		}
		if bt, ok := builtinToolByName(name); ok {
			tools = append(tools, service.Tool{Name: bt.Name, Description: bt.Description, InputSchema: bt.InputSchema})
		}
	}
	return tools
}

// mcpServerLabel names a server that reports no name: the host of its URL,
// or the command for stdio.
func mcpServerLabel(label string) string { return service.MCPServerLabel(label) }
