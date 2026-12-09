package service

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/rakunlabs/query"
)

// ─── Workflow Management ───

// WorkflowGraph is the full graph definition (nodes + edges) stored as JSON.
type WorkflowGraph struct {
	Nodes []WorkflowNode `json:"nodes"`
	Edges []WorkflowEdge `json:"edges"`
}

// WorkflowNode represents a single node in a workflow graph.
type WorkflowNode struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`                  // "input", "output", "llm_call", "template", "conditional", "loop", "mcp_tool", "code", "http_request"
	Position   WorkflowPos    `json:"position"`              // {x, y} for the visual editor
	Data       map[string]any `json:"data"`                  // node-type-specific configuration
	Width      *float64       `json:"width,omitempty"`       // visual width (groups, sticky notes)
	Height     *float64       `json:"height,omitempty"`      // visual height (groups, sticky notes)
	ParentID   string         `json:"parent_id,omitempty"`   // parent group node ID
	ZIndex     *int           `json:"z_index,omitempty"`     // layer ordering (groups = 0, nodes = 1)
	NodeNumber *int           `json:"node_number,omitempty"` // user-visible sequential number for logging
}

// WorkflowPos is the x/y position of a node in the visual editor.
type WorkflowPos struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// WorkflowEdge connects two nodes via their handles/ports.
type WorkflowEdge struct {
	ID           string `json:"id"`
	Source       string `json:"source"`        // source node ID
	Target       string `json:"target"`        // target node ID
	SourceHandle string `json:"source_handle"` // output port name on source
	TargetHandle string `json:"target_handle"` // input port name on target
}

// Workflow represents a saved workflow definition.
type Workflow struct {
	WorkspaceID string `json:"workspace_id"`
	// OwnerUserID is set for a personal workflow, visible only to its owner.
	// It is stamped from the authenticated account, never from a request.
	OwnerUserID string `json:"owner_user_id,omitempty"`
	// Scope is derived on reads: "personal" or "workspace".
	Scope         string        `json:"scope,omitempty"`
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	Description   string        `json:"description"`
	Graph         WorkflowGraph `json:"graph"`
	ActiveVersion *int          `json:"active_version,omitempty"`
	CreatedAt     string        `json:"created_at"`
	UpdatedAt     string        `json:"updated_at"`
	CreatedBy     string        `json:"created_by"`
	UpdatedBy     string        `json:"updated_by"`
}

// WorkflowVersion represents an immutable snapshot of a workflow at a point in time.
type WorkflowVersion struct {
	WorkspaceID string        `json:"workspace_id"`
	ID          string        `json:"id"`
	WorkflowID  string        `json:"workflow_id"`
	Version     int           `json:"version"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Graph       WorkflowGraph `json:"graph"`
	CreatedAt   string        `json:"created_at"`
	CreatedBy   string        `json:"created_by"`
}

// WorkflowStorer defines CRUD operations for workflow definitions.
type WorkflowStorer interface {
	ListWorkflows(ctx context.Context, q *query.Query) (*ListResult[Workflow], error)
	GetWorkflow(ctx context.Context, id string) (*Workflow, error)
	// GetWorkflowByName resolves a workflow by its (unique) name. Returns
	// nil, nil when no workflow matches. Used by agents to attach workflows
	// by name the same way they attach skills and MCP sets.
	GetWorkflowByName(ctx context.Context, name string) (*Workflow, error)
	CreateWorkflow(ctx context.Context, w Workflow) (*Workflow, error)
	UpdateWorkflow(ctx context.Context, id string, w Workflow) (*Workflow, error)
	DeleteWorkflow(ctx context.Context, id string) error
}

// WorkflowCopier copies workflows: a personal one into the workspace
// (publish), or any visible one under a new name (duplicate).
type WorkflowCopier interface {
	PublishWorkflowToWorkspace(ctx context.Context, id, by string) (*Workflow, error)
	DuplicateWorkflow(ctx context.Context, id, by string) (*Workflow, error)
}

// WorkflowVersionStorer defines operations for workflow version history.
type WorkflowVersionStorer interface {
	ListWorkflowVersions(ctx context.Context, workflowID string) ([]WorkflowVersion, error)
	GetWorkflowVersion(ctx context.Context, workflowID string, version int) (*WorkflowVersion, error)
	CreateWorkflowVersion(ctx context.Context, v WorkflowVersion) (*WorkflowVersion, error)
	SetActiveVersion(ctx context.Context, workflowID string, version int) error
}

// ─── Trigger Management ───

// Trigger represents a workflow trigger (HTTP webhook or cron schedule).
// Multiple triggers can reference the same target.
type Trigger struct {
	WorkspaceID string         `json:"workspace_id"`
	ID          string         `json:"id"`
	WorkflowID  string         `json:"workflow_id,omitempty"`   // kept for backward compat (= TargetID when TargetType is "workflow")
	TargetType  string         `json:"target_type"`             // "workflow"
	TargetID    string         `json:"target_id"`               // workflow ID
	EntryNodeID string         `json:"entry_node_id,omitempty"` // optional: specific input node to start from (workflow targets only)
	Type        string         `json:"type"`                    // "http" or "cron"
	Config      map[string]any `json:"config"`                  // type-specific configuration
	Alias       string         `json:"alias,omitempty"`         // optional human-friendly alias (unique)
	Public      bool           `json:"public"`                  // if true, no auth required; if false, Bearer token required
	Enabled     bool           `json:"enabled"`
	CreatedAt   string         `json:"created_at"`
	UpdatedAt   string         `json:"updated_at"`
	CreatedBy   string         `json:"created_by"`
	UpdatedBy   string         `json:"updated_by"`

	// WebhookRoutes publishes an HTTP trigger on dedicated webhook servers.
	// On update, nil preserves the stored routes (and HideFromMain); an empty
	// list removes them.
	WebhookRoutes []WebhookRoute `json:"webhook_routes"`
	// HideFromMain makes the trigger unreachable on the main /webhooks route.
	HideFromMain bool `json:"hide_from_main"`
	// Signature enables HMAC verification. On update, nil preserves the stored
	// setting, an empty scheme removes it and a "***" secret keeps the secret.
	Signature *WebhookSignature `json:"signature,omitempty"`
}

// TriggerMethods returns the HTTP methods a webhook accepts on dedicated
// servers (config.methods), defaulting to POST.
func (t Trigger) TriggerMethods() []string {
	return WebhookMethodsFromConfig(t.Config)
}

// WebhookMethodsFromConfig reads config.methods, defaulting to POST.
func WebhookMethodsFromConfig(cfg map[string]any) []string {
	var out []string
	if raw, ok := cfg["methods"].([]any); ok {
		for _, v := range raw {
			if m, ok := v.(string); ok {
				m = strings.ToUpper(strings.TrimSpace(m))
				if webhookMethodAllowed(m) && !slices.Contains(out, m) {
					out = append(out, m)
				}
			}
		}
	}
	if len(out) == 0 {
		return []string{"POST"}
	}
	return out
}

func webhookMethodAllowed(m string) bool {
	switch m {
	case "GET", "POST", "PUT", "PATCH", "DELETE":
		return true
	}
	return false
}

const (
	// TriggerTargetWorkflow indicates the trigger executes a workflow.
	TriggerTargetWorkflow = "workflow"
	// TriggerTargetOrganization indicates a cron trigger that opens a task
	// for an organization's head agent, as if submitted through intake.
	// TargetID is the organization ID; config carries the task:
	//   task_title, task_description, max_iterations?,
	//   notify_bot_id + notify_chat_id (optional Telegram progress chat).
	TriggerTargetOrganization = "organization"
)

// TriggerStorer defines CRUD operations for workflow triggers.
type TriggerStorer interface {
	ListAllTriggers(ctx context.Context) ([]Trigger, error)
	ListTriggers(ctx context.Context, workflowID string) ([]Trigger, error)
	GetTrigger(ctx context.Context, id string) (*Trigger, error)
	GetTriggerByAlias(ctx context.Context, alias string) (*Trigger, error)
	CreateTrigger(ctx context.Context, t Trigger) (*Trigger, error)
	UpdateTrigger(ctx context.Context, id string, t Trigger) (*Trigger, error)
	DeleteTrigger(ctx context.Context, id string) error
	ListEnabledCronTriggers(ctx context.Context) ([]Trigger, error)
}

// ─── Node Configs ───

// NodeConfig represents a reusable configuration for workflow nodes (e.g. SMTP server settings for email nodes).
// The Data field is a JSON blob whose schema depends on the Type (e.g. type "email" stores host, port, username, password, from, tls).
// Sensitive fields within Data (like password) are encrypted at rest.
type NodeConfig struct {
	WorkspaceID string `json:"workspace_id"`
	ID          string `json:"id"`
	Name        string `json:"name"` // unique human-readable name (e.g. "Production SMTP")
	Type        string `json:"type"` // config type discriminator (e.g. "email", "slack", "sms")
	Data        string `json:"data"` // JSON blob with type-specific configuration
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	CreatedBy   string `json:"created_by"`
	UpdatedBy   string `json:"updated_by"`
}

// NodeConfigStorer defines CRUD operations for node configs.
type NodeConfigStorer interface {
	ListNodeConfigs(ctx context.Context, q *query.Query) (*ListResult[NodeConfig], error)
	ListNodeConfigsByType(ctx context.Context, configType string) ([]NodeConfig, error)
	GetNodeConfig(ctx context.Context, id string) (*NodeConfig, error)
	CreateNodeConfig(ctx context.Context, nc NodeConfig) (*NodeConfig, error)
	UpdateNodeConfig(ctx context.Context, id string, nc NodeConfig) (*NodeConfig, error)
	DeleteNodeConfig(ctx context.Context, id string) error
}

// WorkflowCopyBase strips a trailing " N" copy counter, so duplicating
// "report 2" continues the "report" series.
func WorkflowCopyBase(name string) string {
	i := strings.LastIndexByte(name, ' ')
	if i <= 0 {
		return name
	}
	if n, err := strconv.Atoi(name[i+1:]); err == nil && n > 0 {
		return name[:i]
	}
	return name
}

// NextWorkflowCopyName returns "<base> N" for the smallest N ≥ 2 above every
// counter already used by existing names of the series.
func NextWorkflowCopyName(name string, existing []string) string {
	base := WorkflowCopyBase(name)
	next := 2
	for _, e := range existing {
		if e == base {
			continue
		}
		rest, ok := strings.CutPrefix(e, base+" ")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(rest); err == nil && n >= next {
			next = n + 1
		}
	}
	return base + " " + strconv.Itoa(next)
}
