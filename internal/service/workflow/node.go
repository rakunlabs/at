// Package workflow implements a graph-based workflow execution engine.
//
// The design is inspired by worldline-go/chore: nodes implement the Noder
// interface, return NodeResult variants that control routing, and the engine
// uses a two-phase approach (validate → run) with concurrent goroutine-per-branch
// execution.
package workflow

import (
	"context"
	"errors"
	"sync"

	"github.com/rakunlabs/at/internal/service"
)

// ─── Sentinel Errors ───

// ErrStopBranch is returned by a node to gracefully terminate its branch
// without propagating an error. Used by multi-input nodes when not all
// inputs have arrived yet, or by loops with empty iterations.
var ErrStopBranch = errors.New("stop branch")

// ─── Node Result Interfaces ───
//
// The engine inspects the returned NodeResult via type assertion to decide
// how data flows to downstream nodes. This is the "return-type routing"
// pattern from chore.

// NodeResult is the base interface returned by every node's Run method.
// It carries the output data as a map[string]any keyed by output port name.
type NodeResult interface {
	// Data returns the node's output keyed by output port name.
	// Example: {"text": "hello", "usage": {...}}
	Data() map[string]any
}

// NodeResultSelection is returned by nodes that route to specific output
// ports. The engine only activates the ports listed in Selection().
// Used by conditional/if nodes and script nodes.
//
// Output ports are identified by name (e.g. "success", "error", "always")
// matching the output handle IDs defined in the frontend.
type NodeResultSelection interface {
	NodeResult
	// Selection returns the names of output ports to activate.
	Selection() []string
}

// NodeResultFanOut is returned by loop/iterator nodes. The engine spawns
// a separate goroutine for each item in Items(), all going to output port 0.
type NodeResultFanOut interface {
	NodeResult
	// Items returns multiple data maps, each spawning a separate downstream branch.
	Items() []map[string]any
}

// ─── Noder Interface ───

// Noder is the interface that all node types must implement.
// Inspired by chore's Noder but simplified for AT's needs.
type Noder interface {
	// Type returns the node type name (e.g., "input", "llm_call").
	Type() string

	// Validate checks the node's configuration before execution.
	// Called during the validation phase. Return an error if the node
	// is misconfigured (e.g., missing required fields).
	Validate(ctx context.Context, reg *Registry) error

	// Run executes the node with the given input data.
	// The inputs map is keyed by input port name, with values coming from
	// upstream nodes. The run inputs are the original workflow trigger inputs.
	Run(ctx context.Context, reg *Registry, inputs map[string]any) (NodeResult, error)
}

// ─── Port & Node Metadata ───
//
// Nodes may optionally implement NodeMetaProvider to declare their input/output
// port schemas. This metadata drives frontend handle rendering, connection
// validation, and the GET /api/v1/workflow-node-types endpoint.

// PortType identifies the data type carried by a port.
type PortType string

const (
	PortTypeText      PortType = "text"      // plain string
	PortTypeData      PortType = "data"      // structured JSON object / map[string]any
	PortTypeMessages  PortType = "messages"  // chat message array ([]service.Message)
	PortTypeImage     PortType = "image"     // image URL, base64, or binary reference
	PortTypeAudio     PortType = "audio"     // audio URL, base64, or binary reference
	PortTypeVideo     PortType = "video"     // video URL, base64, or binary reference
	PortTypeEmbedding PortType = "embedding" // float vector ([]float64)
	PortTypeBoolean   PortType = "boolean"   // true/false routing signal
	PortTypeConfig    PortType = "config"    // resource configuration blob
)

// portCompatibility defines implicit coercions: a source of type K can
// connect to any target whose type is in the V slice, even without an
// explicit "accept" list on the target port.
var portCompatibility = map[PortType][]PortType{
	PortTypeText: {PortTypeData}, // text is always accepted where data is expected
}

// PortsCompatible checks whether a source port type can connect to a target
// port. It returns true when:
//  1. sourceType == targetType (exact match), or
//  2. sourceType is in the target's Accept list, or
//  3. sourceType has an implicit coercion to targetType.
func PortsCompatible(sourceType PortType, targetType PortType, targetAccept []PortType) bool {
	if sourceType == targetType {
		return true
	}
	for _, a := range targetAccept {
		if sourceType == a {
			return true
		}
	}
	for _, compat := range portCompatibility[sourceType] {
		if compat == targetType {
			return true
		}
	}
	return false
}

// PortMeta describes a single input or output port on a node type.
type PortMeta struct {
	Name     string     `json:"name"`               // port identifier (matches handle ID / map key)
	Type     PortType   `json:"type"`               // data type
	Required bool       `json:"required,omitempty"` // true if the node cannot run without this input
	Accept   []PortType `json:"accept,omitempty"`   // additional types accepted (input ports only)
	Label    string     `json:"label,omitempty"`    // human-readable label
	Position string     `json:"position,omitempty"` // "left", "right", "top", "bottom"
}

// FieldMeta describes a configuration field on a node type.
// Used by the frontend to auto-generate property panels, system prompts,
// and default node data.
type FieldMeta struct {
	Name        string   `json:"name"`                  // field key in node.Data
	Type        string   `json:"type"`                  // "string", "number", "boolean", "array", "object"
	Required    bool     `json:"required,omitempty"`    // true if the node needs this field
	Default     any      `json:"default,omitempty"`     // default value
	Description string   `json:"description,omitempty"` // brief description for LLM / UI hints
	Enum        []string `json:"enum,omitempty"`        // valid values for selects / dropdowns
}

// NodeMeta describes a node type's identity, port schema, and configuration fields.
type NodeMeta struct {
	Type        string      `json:"type"`             // registered type name
	Label       string      `json:"label"`            // display name
	Category    string      `json:"category"`         // palette group: entry, processing, knowledge, flow_control, resources, output, annotation, media
	Description string      `json:"description"`      // brief description
	Inputs      []PortMeta  `json:"inputs"`           // input port definitions
	Outputs     []PortMeta  `json:"outputs"`          // output port definitions
	Fields      []FieldMeta `json:"fields,omitempty"` // configuration field schema
	Color       string      `json:"color,omitempty"`  // theme color hint (tailwind color name)
}

// NodeMetaProvider is an optional interface that Noder implementations may
// implement to declare their port schemas. The engine and API layer use this
// for connection validation and to serve the node-type catalog.
type NodeMetaProvider interface {
	Meta() NodeMeta
}

// GetAllNodeMetas instantiates every registered node type with a dummy
// WorkflowNode and collects their Meta(). Nodes that do not implement
// NodeMetaProvider are skipped.
func GetAllNodeMetas() []NodeMeta {
	var metas []NodeMeta
	for typeName, factory := range nodeFactories {
		dummy := service.WorkflowNode{
			ID:   "__meta__",
			Type: typeName,
			Data: map[string]any{},
		}
		noder, err := factory(dummy)
		if err != nil {
			continue
		}
		if mp, ok := noder.(NodeMetaProvider); ok {
			metas = append(metas, mp.Meta())
		}
	}
	return metas
}

// ─── Node Factory ───

// NodeFactory creates a Noder from a workflow node definition.
// Each node type registers a factory via RegisterNodeType.
type NodeFactory func(node service.WorkflowNode) (Noder, error)

// nodeFactories is the global registry of node type factories.
// Populated by init() functions in the nodes/ package.
var nodeFactories = make(map[string]NodeFactory)

// RegisterNodeType registers a node factory for a given type name.
// Called from init() functions in the nodes/ package.
func RegisterNodeType(typeName string, factory NodeFactory) {
	nodeFactories[typeName] = factory
}

// GetNodeFactory returns the factory for a given node type, or nil if not registered.
func GetNodeFactory(typeName string) NodeFactory {
	return nodeFactories[typeName]
}

// RegisteredNodeTypes returns all registered node type names.
func RegisteredNodeTypes() []string {
	types := make([]string, 0, len(nodeFactories))
	for t := range nodeFactories {
		types = append(types, t)
	}
	return types
}

// ─── Concrete Result Types ───

// result is the default NodeResult implementation.
type result struct {
	data map[string]any
}

func (r *result) Data() map[string]any { return r.data }

// NewResult creates a basic NodeResult with the given output data.
func NewResult(data map[string]any) NodeResult {
	return &result{data: data}
}

// selectionResult implements NodeResultSelection.
type selectionResult struct {
	data      map[string]any
	selection []string
}

func (r *selectionResult) Data() map[string]any { return r.data }
func (r *selectionResult) Selection() []string  { return r.selection }

// NewSelectionResult creates a NodeResult that routes to specific output ports.
func NewSelectionResult(data map[string]any, selection []string) NodeResultSelection {
	return &selectionResult{data: data, selection: selection}
}

// fanOutResult implements NodeResultFanOut.
type fanOutResult struct {
	data    map[string]any
	items   []map[string]any
	options FanOutOptions
}

// FanOutOptions controls how the items of a fan-out are run.
type FanOutOptions struct {
	// Concurrency is how many items run at once; 0 selects the default.
	Concurrency int
	// ContinueOnError keeps running the other items when one fails.
	ContinueOnError bool
}

const (
	DefaultFanOutConcurrency = 10
	MaxFanOutConcurrency     = 50
)

func (r *fanOutResult) Data() map[string]any    { return r.data }
func (r *fanOutResult) Items() []map[string]any { return r.items }

// NewFanOutResult creates a NodeResult that fans out to multiple downstream branches.
func NewFanOutResult(items []map[string]any) NodeResultFanOut {
	return &fanOutResult{data: map[string]any{}, items: items}
}

// NewFanOutResultWithOptions is NewFanOutResult with explicit run options.
func NewFanOutResultWithOptions(items []map[string]any, options FanOutOptions) NodeResultFanOut {
	return &fanOutResult{data: map[string]any{}, items: items, options: options}
}

func fanOutOptions(r NodeResultFanOut) FanOutOptions {
	var options FanOutOptions
	if f, ok := r.(*fanOutResult); ok {
		options = f.options
	}
	if options.Concurrency <= 0 {
		options.Concurrency = DefaultFanOutConcurrency
	}
	options.Concurrency = min(options.Concurrency, MaxFanOutConcurrency)
	return options
}

// ─── Registry ───

// Dependencies contains the runtime services available to workflow nodes.
// Engine and Registry share one instance so child engines can inherit the
// complete dependency set without reconstructing positional arguments.
type Dependencies struct {
	// ProviderLookup resolves LLM provider keys to provider instances.
	ProviderLookup       ProviderLookup
	ScopedProviderLookup func(context.Context, string) (service.LLMProvider, string, error)

	// SkillLookup resolves a skill name or ID to a Skill definition.
	// Used by agent_call nodes to load documentation skill instructions.
	SkillLookup SkillLookup

	// MCPSetToolLister/Caller expose independently configured MCP-set tools to
	// agent_call nodes without coupling the workflow package to the server.
	MCPSetToolLister MCPSetToolListerFunc
	MCPSetToolCaller MCPSetToolCallerFunc
	SpaceMCPTools    SpaceMCPToolsFunc
	AgentExtras      AgentExtrasFunc

	// ChannelPoster posts in team channels (channel_post nodes).
	ChannelPoster ChannelPosterFunc

	// VarLookup resolves a variable key to its plaintext value.
	// Used by getVar() in the Goja JS VM.
	VarLookup VarLookup

	// VarLister returns all variable key-value pairs.
	// Used by bash tool handlers to inject variables as environment variables.
	VarLister VarLister

	// ScopedVarLister is the runtime adapter for workspace-filtered variables.
	// Unlike VarLister it receives the current run context on each invocation.
	ScopedVarLister func(context.Context) (map[string]string, error)

	// UserPrefLookup resolves a per-user preference key to its JSON value string.
	// Used by getUserPref() in the Goja JS VM.
	UserPrefLookup UserPrefLookup

	// NodeConfigLookup resolves a node config ID to its full configuration.
	// Used by nodes that reference external configs (e.g. email node looking up SMTP settings).
	NodeConfigLookup NodeConfigLookup

	// WorkflowLookup resolves a workflow ID to its definition.
	// Used by workflow_call nodes to load and execute sub-workflows.
	WorkflowLookup WorkflowLookup

	// WorkflowByNameLookup resolves a workflow by its unique name.
	// Used by agent_call nodes to attach workflows by name (AgentConfig.Workflows)
	// and expose them to the LLM as `wf_<name>` tools.
	// nil when workflow store is not configured.
	WorkflowByNameLookup WorkflowByNameLookupFunc

	// WorkflowExecutor runs a workflow synchronously with the given args and
	// returns the textual result. Used by agent_call to dispatch `wf_*` tool
	// calls to the server's workflow engine. nil when workflow execution is
	// not wired.
	WorkflowExecutor WorkflowExecutorFunc

	// AgentLookup resolves an agent ID to its definition.
	// Used by agent_call nodes to load pre-configured agent settings.
	AgentLookup AgentLookup

	// ConnectionLookup resolves a connection ID to its credentials bundle.
	// Used by agent_call nodes to build a per-tool VarLookup that maps
	// provider-scoped keys (e.g. "youtube_refresh_token") to the bound
	// connection's credentials before falling back to global variables.
	// nil when connection store is not configured.
	ConnectionLookup ConnectionLookup

	// VarSave creates or updates a variable by key.
	// nil when variable store is not configured.
	VarSave VarSaveFunc

	// ChatMessageCreator creates a message in a chat session.
	// Used by chat_reply nodes to push messages into a conversation.
	// nil when chat session store is not configured.
	ChatMessageCreator ChatMessageCreatorFunc

	// ChatSessionLookup resolves a chat session by ID.
	// Used by chat_reply nodes to verify the target session exists.
	// nil when chat session store is not configured.
	ChatSessionLookup ChatSessionLookupFunc

	// BuiltinToolDispatcher dispatches a call to a server-side built-in tool.
	// nil when builtin tools are not available.
	BuiltinToolDispatcher BuiltinToolDispatcher

	// AgentRunner invokes the server's isolated subagent lifecycle while
	// preserving the current workflow execution identity.
	AgentRunner AgentRunnerFunc

	// BuiltinToolDefs lists the available built-in tool definitions (name, description, schema).
	// Used by agent_call nodes to include enabled builtin tools in the LLM tool list.
	BuiltinToolDefs []BuiltinToolDef

	// RecordUsage records token usage for an agent after each LLM call.
	// Used by agent_call nodes for cost tracking. nil when budget tracking is not configured.
	RecordUsage RecordUsageFunc

	// CheckBudget checks if an agent has exceeded its budget before making an LLM call.
	// Returns an error if the agent is over budget. nil when budget tracking is not configured.
	CheckBudget CheckBudgetFunc

	// RecordObservation records a trace observation (generation, tool
	// call, or event) into the unified LLM trace store, returning the
	// observation ID so callers can parent follow-up observations.
	// Used by agent_call nodes. nil when tracing is not configured.
	RecordObservation RecordObservationFunc

	// GoalAncestry returns the full goal chain for a given goal ID (for system prompt injection).
	// nil when goal store is not configured.
	GoalAncestry GoalAncestryFunc

	// VersionLookup resolves a workflow's active version graph.
	// Used by workflow_call nodes to run the published (active) version
	// instead of the draft graph. nil when version store is not configured.
	VersionLookup VersionLookupFunc

	// LoopGov enforces context-window, iteration, and tool-result
	// limits inside the agent_call node's agentic loop. nil means
	// "no enforcement" (legacy behaviour); callers SHOULD populate it.
	LoopGov LoopGovernor
}

// Registry holds shared state and dependencies available to all nodes
// during execution. Similar to chore's registry.Registry.
type Registry struct {
	*Dependencies

	// RunInputs are the original inputs passed when triggering the workflow.
	RunInputs map[string]any

	engine *Engine

	// mu protects errors and outputs.
	mu sync.Mutex

	// errors collects non-fatal errors during execution.
	errors []error

	// outputs collects final output data from Output nodes.
	outputs map[string]any

	// handled collects failures the run survived through on_error.
	handled      []service.WorkflowRunHandledError
	handledCount int

	// response is the HTTP response shape chosen by the first Output node;
	// shared with fan-out branches.
	response *responseSlot
}

// ProviderLookup returns a provider, its default model, and an error.
type ProviderLookup func(key string) (service.LLMProvider, string, error)

// SkillLookup resolves a skill name or ID to a Skill definition.
type SkillLookup func(nameOrID string) (*service.Skill, error)

type MCPSetToolListerFunc func(context.Context, string) ([]service.Tool, error)

type SpaceMCPToolsFunc func(context.Context, []string) *service.CodeModeToolset

// AgentExtrasRequest names the MCP sources of one agent_call run. Agent is nil
// for a node without a stored agent.
type AgentExtrasRequest struct {
	Agent                      *service.Agent
	MCPSets, MCPURLs, SpaceMCP []string
}

// AgentExtras are MCP resource and skill tools plus the agent's Developer
// Space tools, with the prompt that explains them. Close ends its clients.
type AgentExtras struct {
	Toolset service.CodeModeToolset
	Prompt  string
	Close   func()
}

type AgentExtrasFunc func(context.Context, AgentExtrasRequest) *AgentExtras

type MCPSetToolCallerFunc func(context.Context, string, string, map[string]any) (string, error)

// VarLookup resolves a variable key to its plaintext value.
type VarLookup func(key string) (string, error)

// VarLister returns all variable key-value pairs.
// Used by bash tool handlers to inject all variables as environment variables.
type VarLister func() (map[string]string, error)

// UserPrefLookup resolves a per-user preference key to its JSON value string.
// Used by getUserPref() in the Goja JS VM.
type UserPrefLookup func(key string) (string, error)

// NodeConfigLookup resolves a node config ID to its full NodeConfig.
// Used by nodes that reference external configs (e.g. email node looking up SMTP settings).
type NodeConfigLookup func(id string) (*service.NodeConfig, error)

// WorkflowLookup resolves a workflow ID to its definition.
// Used by workflow_call nodes to load and execute sub-workflows.
type WorkflowLookup func(ctx context.Context, id string) (*service.Workflow, error)

// WorkflowByNameLookupFunc resolves a workflow by its unique name.
type WorkflowByNameLookupFunc func(ctx context.Context, name string) (*service.Workflow, error)

// WorkflowExecutorFunc runs a workflow synchronously and returns the stringified result.
// args typically contains "inputs" (map) and optionally "entry" (string) matching
// the existing workflow-tool dispatch contract (see builtin-tools-workflow.go).
type WorkflowExecutorFunc func(ctx context.Context, wf *service.Workflow, args map[string]any) (string, error)

// AgentLookup resolves an agent ID to its definition.
type AgentLookup func(ctx context.Context, id string) (*service.Agent, error)

type AgentRunnerFunc func(ctx context.Context, parentAgentID, name string, args map[string]any) (string, error)

// ConnectionLookup resolves a connection ID to its decrypted definition.
type ConnectionLookup func(ctx context.Context, id string) (*service.Connection, error)

// VarSaveFunc creates or updates a variable by key. If the variable already
// exists it is updated; otherwise a new one is created.
type VarSaveFunc func(ctx context.Context, key, value string) error

// ChatMessageCreatorFunc creates a message in a chat session.
// Used by chat_reply nodes to push messages into a conversation.
type ChatMessageCreatorFunc func(ctx context.Context, sessionID, role, content string) error

// ChatSessionLookupFunc resolves a chat session by ID.
// Returns nil, nil if the session does not exist.
type ChatSessionLookupFunc func(ctx context.Context, id string) (*service.ChatSession, error)

// BuiltinToolDispatcher executes a server-side built-in tool by name.
// Returns the tool's text result or an error.
type BuiltinToolDispatcher func(ctx context.Context, name string, args map[string]any) (string, error)

// UsageEvent carries full per-LLM-call attribution for cost/usage tracking.
// Only AgentID, Model, and Usage are required; the remaining fields are
// best-effort attribution that callers provide when available.
type UsageEvent struct {
	UserID         string
	Source         string
	AgentID        string
	Model          string
	Provider       string
	OrganizationID string
	TaskID         string
	ProjectID      string
	GoalID         string
	RunID          string
	BillingCode    string
	Usage          service.Usage
	LatencyMs      int64
	// Status is "ok" on success, "error" on failure. Empty defaults to "ok".
	Status       string
	ErrorCode    string
	ErrorMessage string
}

// RecordUsageFunc records token usage for an agent after each LLM call.
// The full event carries latency, status, and attribution so callers can
// populate the usage dashboard's cost_events stream.
type RecordUsageFunc func(ctx context.Context, event UsageEvent) error

// CheckBudgetFunc checks if an agent has exceeded its spending budget.
// Returns a non-nil error if the agent is over budget.
type CheckBudgetFunc func(ctx context.Context, agentID string) error

// RecordObservationFunc records a trace observation (a service.LLMCall of
// any observation type) and returns its ID ("" when recording is off).
type RecordObservationFunc func(ctx context.Context, obs service.LLMCall) string

// GoalAncestryFunc returns the full goal chain from the given goal up to the root mission.
type GoalAncestryFunc func(ctx context.Context, goalID string) ([]service.Goal, error)

// VersionLookupFunc resolves a workflow's active version graph.
// Given a workflow ID, it returns the active version's graph (if one is set),
// or nil if no active version exists. Used by workflow_call nodes.
type VersionLookupFunc func(ctx context.Context, workflowID string) (*service.WorkflowGraph, error)

// LoopGovernor is the small surface the workflow agent_call node needs
// from the loop governor. It is satisfied by *loopgov.Governor in the
// production path and by a no-op stub in tests. The workflow package
// does not import loopgov directly, so this stays an interface here.
type LoopGovernor interface {
	// Limit windows the message history; see loopgov.Governor.Limit.
	Limit(ctx context.Context, agentID, taskID string, messages []service.Message) ([]service.Message, error)
	// LimitWithTools also reserves budget for provider tool definitions.
	LimitWithTools(ctx context.Context, agentID, taskID string, messages []service.Message, tools []service.Tool) ([]service.Message, error)
	// ClampIterations applies the platform iteration ceiling.
	ClampIterations(agentMax, taskMax int) int
	// ChatOptions returns options to pass to provider.Chat.
	ChatOptions() *service.ChatOptions
	// TruncateToolResult caps a tool result before it enters context.
	TruncateToolResult(runID, toolName, body string) (string, bool)
}

// BuiltinToolDef describes a built-in tool available to agents.
type BuiltinToolDef struct {
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	InputSchema map[string]any             `json:"input_schema"`
	Available   func(context.Context) bool `json:"-"`
}

// NewRegistry creates a new execution registry.
func NewRegistry(lookup ProviderLookup, skillLookup SkillLookup, varLookup VarLookup, varLister VarLister, nodeConfigLookup NodeConfigLookup, workflowLookup WorkflowLookup, agentLookup AgentLookup, varSave VarSaveFunc, builtinDispatcher BuiltinToolDispatcher, builtinDefs []BuiltinToolDef, userPrefLookup UserPrefLookup, chatMessageCreator ChatMessageCreatorFunc, chatSessionLookup ChatSessionLookupFunc, recordUsage RecordUsageFunc, checkBudget CheckBudgetFunc, recordObservation RecordObservationFunc, goalAncestry GoalAncestryFunc, versionLookup VersionLookupFunc, inputs map[string]any) *Registry {
	return NewRegistryWithDependencies(&Dependencies{
		ProviderLookup:        lookup,
		SkillLookup:           skillLookup,
		VarLookup:             varLookup,
		VarLister:             varLister,
		UserPrefLookup:        userPrefLookup,
		NodeConfigLookup:      nodeConfigLookup,
		WorkflowLookup:        workflowLookup,
		AgentLookup:           agentLookup,
		VarSave:               varSave,
		ChatMessageCreator:    chatMessageCreator,
		ChatSessionLookup:     chatSessionLookup,
		BuiltinToolDispatcher: builtinDispatcher,
		BuiltinToolDefs:       builtinDefs,
		RecordUsage:           recordUsage,
		CheckBudget:           checkBudget,
		RecordObservation:     recordObservation,
		GoalAncestry:          goalAncestry,
		VersionLookup:         versionLookup,
	}, inputs)
}

// NewRegistryWithDependencies creates a registry sharing deps with its engine.
func NewRegistryWithDependencies(deps *Dependencies, inputs map[string]any) *Registry {
	if deps == nil {
		deps = &Dependencies{}
	}
	if inputs == nil {
		inputs = make(map[string]any)
	}
	return &Registry{
		Dependencies: deps,
		RunInputs:    inputs,
		outputs:      make(map[string]any),
		response:     &responseSlot{},
	}
}

// NewChildEngine creates an engine inheriting every dependency from the
// engine executing this registry.
func (r *Registry) NewChildEngine() *Engine {
	if r.engine != nil {
		return r.engine.NewChild()
	}
	if r.Dependencies == nil {
		return NewEngineWithDependencies(Dependencies{})
	}
	return NewEngineWithDependencies(*r.Dependencies)
}

func (r *Registry) newBranch() *Registry {
	branch := NewRegistryWithDependencies(r.Dependencies, r.RunInputs)
	branch.engine = r.engine
	branch.response = r.response
	return branch
}

// AddError records a non-fatal execution error.
func (r *Registry) AddError(err error) {
	r.mu.Lock()
	r.errors = append(r.errors, err)
	r.mu.Unlock()
}

// Errors returns all collected errors.
func (r *Registry) Errors() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error{}, r.errors...)
}

// SetOutputs merges output data from an Output node.
func (r *Registry) SetOutputs(data map[string]any) {
	r.mu.Lock()
	for k, v := range data {
		r.outputs[k] = v
	}
	r.mu.Unlock()
}

// Outputs returns the collected final outputs.
func (r *Registry) Outputs() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]any, len(r.outputs))
	for k, v := range r.outputs {
		out[k] = v
	}
	return out
}
