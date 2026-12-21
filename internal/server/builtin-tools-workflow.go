package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// ─── Workflow Management Tool Executors ───
//
// These executors allow agents in chat sessions to create, list, get,
// update, delete, and run workflows and triggers programmatically.

// execWorkflowList lists workflows with optional search query.
// Parameters: query (string, optional), limit (int, optional), offset (int, optional)
func (s *Server) execWorkflowList(ctx context.Context, args map[string]any) (string, error) {
	if s.workflowStore == nil {
		return "", fmt.Errorf("workflow store not configured")
	}

	records, err := s.workflowStore.ListWorkflows(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("list workflows: %w", err)
	}

	if records == nil || len(records.Data) == 0 {
		return "No workflows found.", nil
	}

	// Return summary information (avoid huge graph dumps).
	type workflowSummary struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		Description   string `json:"description"`
		ActiveVersion *int   `json:"active_version,omitempty"`
		CreatedAt     string `json:"created_at"`
		UpdatedAt     string `json:"updated_at"`
		NodeCount     int    `json:"node_count"`
		EdgeCount     int    `json:"edge_count"`
	}

	summaries := make([]workflowSummary, len(records.Data))
	for i, wf := range records.Data {
		summaries[i] = workflowSummary{
			ID:            wf.ID,
			Name:          wf.Name,
			Description:   wf.Description,
			ActiveVersion: wf.ActiveVersion,
			CreatedAt:     wf.CreatedAt,
			UpdatedAt:     wf.UpdatedAt,
			NodeCount:     len(wf.Graph.Nodes),
			EdgeCount:     len(wf.Graph.Edges),
		}
	}

	data, err := json.MarshalIndent(summaries, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal workflows: %w", err)
	}

	return string(data), nil
}

// execWorkflowGet retrieves a single workflow with its full graph.
// Parameters: id (string, required)
func (s *Server) execWorkflowGet(ctx context.Context, args map[string]any) (string, error) {
	if s.workflowStore == nil {
		return "", fmt.Errorf("workflow store not configured")
	}

	return multiGet(ctx, args, "id", func(ctx context.Context, id string) (string, error) {
		wf, err := s.workflowStore.GetWorkflow(ctx, id)
		if err != nil {
			return "", fmt.Errorf("get workflow: %w", err)
		}
		if wf == nil {
			return "", fmt.Errorf("workflow %q not found", id)
		}

		data, err := json.MarshalIndent(wf, "", "  ")
		if err != nil {
			return "", fmt.Errorf("marshal workflow: %w", err)
		}

		return string(data), nil
	})
}

// execWorkflowCreate creates a new workflow.
// Parameters: name (string, required), description (string, optional), graph (object, required)
func (s *Server) execWorkflowCreate(ctx context.Context, args map[string]any) (string, error) {
	if s.workflowStore == nil {
		return "", fmt.Errorf("workflow store not configured")
	}

	name, _ := args["name"].(string)
	if name == "" {
		return "", fmt.Errorf("name is required")
	}

	description, _ := args["description"].(string)

	graphRaw, ok := args["graph"]
	if !ok {
		return "", fmt.Errorf("graph is required")
	}

	// Parse graph JSON.
	graphJSON, err := json.Marshal(graphRaw)
	if err != nil {
		return "", fmt.Errorf("invalid graph format: %w", err)
	}

	var graph service.WorkflowGraph
	if err := json.Unmarshal(graphJSON, &graph); err != nil {
		return "", fmt.Errorf("invalid graph format: %w", err)
	}
	layout, _ := args["layout"].(string)
	if _, err := prepareAgentWorkflowGraph(&graph, layout); err != nil {
		return "", err
	}

	req := service.Workflow{
		Name:        name,
		Description: description,
		Graph:       graph,
	}

	record, err := s.workflowStore.CreateWorkflow(ctx, req)
	if err != nil {
		return "", fmt.Errorf("create workflow: %w", err)
	}

	// Sync triggers: create DB trigger records for any trigger nodes in the graph.
	if s.triggerStore != nil {
		cronChanged, err := s.syncTriggers(ctx, record.ID, &record.Graph, "agent")
		if err != nil {
			// Non-fatal: workflow was created, triggers just didn't sync.
			return fmt.Sprintf("Workflow created (id: %s) but trigger sync failed: %v", record.ID, err), nil
		}
		if s.hasTriggerNodes(record.Graph) {
			record.UpdatedBy = "agent"
			if _, err = s.workflowStore.UpdateWorkflow(ctx, record.ID, *record); err != nil {
				slog.Warn("workflow_create: failed to store synced trigger IDs", "workflow_id", record.ID, "error", err)
			}
		}

		if cronChanged && s.scheduler != nil {
			if err := s.scheduler.Reload(); err != nil {
				slog.Warn("workflow_create: failed to reload scheduler", "workflow_id", record.ID, "error", err)
			}
		}
	}

	// Auto-create version snapshot.
	if s.workflowVersionStore != nil {
		ver, err := s.workflowVersionStore.CreateWorkflowVersion(ctx, service.WorkflowVersion{
			WorkflowID:  record.ID,
			Name:        record.Name,
			Description: record.Description,
			Graph:       record.Graph,
			CreatedBy:   "agent",
		})
		if err == nil && ver != nil {
			if record.ActiveVersion == nil {
				_ = s.workflowVersionStore.SetActiveVersion(ctx, record.ID, ver.Version)
			}
		}
	}

	result := map[string]any{
		"status":      "created",
		"id":          record.ID,
		"name":        record.Name,
		"description": record.Description,
		"node_count":  len(record.Graph.Nodes),
		"edge_count":  len(record.Graph.Edges),
	}

	data, _ := json.MarshalIndent(result, "", "  ")
	return string(data), nil
}

// execWorkflowUpdate updates an existing workflow.
// Parameters: id (string, required), name (string, optional), description (string, optional), graph (object, optional)
func (s *Server) execWorkflowUpdate(ctx context.Context, args map[string]any) (string, error) {
	if s.workflowStore == nil {
		return "", fmt.Errorf("workflow store not configured")
	}

	id, _ := args["id"].(string)
	if id == "" {
		return "", fmt.Errorf("id is required")
	}

	// Load existing workflow.
	existing, err := s.workflowStore.GetWorkflow(ctx, id)
	if err != nil {
		return "", fmt.Errorf("get workflow: %w", err)
	}
	if existing == nil {
		return "", fmt.Errorf("workflow %q not found", id)
	}

	// Apply updates.
	req := *existing
	if name, ok := args["name"].(string); ok && name != "" {
		req.Name = name
	}
	if description, ok := args["description"].(string); ok {
		req.Description = description
	}
	if graphRaw, ok := args["graph"]; ok {
		graphJSON, err := json.Marshal(graphRaw)
		if err != nil {
			return "", fmt.Errorf("invalid graph format: %w", err)
		}
		var graph service.WorkflowGraph
		if err := json.Unmarshal(graphJSON, &graph); err != nil {
			return "", fmt.Errorf("invalid graph format: %w", err)
		}
		layout, _ := args["layout"].(string)
		if _, err := prepareAgentWorkflowGraph(&graph, layout); err != nil {
			return "", err
		}
		req.Graph = graph
	}
	req.UpdatedBy = "agent"
	activate := true
	if value, ok := args["activate"].(bool); ok {
		activate = value
	}

	// Sync triggers.
	var cronChanged bool
	if s.triggerStore != nil {
		cronChanged, err = s.syncTriggers(ctx, id, &req.Graph, "agent")
		if err != nil {
			return "", fmt.Errorf("sync triggers: %w", err)
		}
	}

	record, err := s.workflowStore.UpdateWorkflow(ctx, id, req)
	if err != nil {
		return "", fmt.Errorf("update workflow: %w", err)
	}
	if record == nil {
		return "", fmt.Errorf("workflow %q not found", id)
	}

	// Auto-create version snapshot.
	var createdVersion *int
	activationRequired := false
	if s.workflowVersionStore != nil {
		ver, err := s.workflowVersionStore.CreateWorkflowVersion(ctx, service.WorkflowVersion{
			WorkflowID:  id,
			Name:        record.Name,
			Description: record.Description,
			Graph:       record.Graph,
			CreatedBy:   "agent",
		})
		if err == nil && ver != nil {
			createdVersion = &ver.Version
			if activate || record.ActiveVersion == nil {
				if err := s.workflowVersionStore.SetActiveVersion(ctx, id, ver.Version); err != nil {
					return "", fmt.Errorf("activate updated workflow version: %w", err)
				}
			} else if *record.ActiveVersion != ver.Version {
				activationRequired = true
			}
		}
	}

	if cronChanged && s.scheduler != nil {
		_ = s.scheduler.Reload()
	}

	result := map[string]any{
		"status":      "updated",
		"id":          record.ID,
		"name":        record.Name,
		"description": record.Description,
		"node_count":  len(record.Graph.Nodes),
		"edge_count":  len(record.Graph.Edges),
	}
	if createdVersion != nil {
		result["version"] = *createdVersion
		result["activation_required"] = activationRequired
		if !activationRequired {
			result["active_version"] = *createdVersion
		}
		if activationRequired {
			result["next_action"] = fmt.Sprintf("Call workflow_activate with id %q and version %d so these changes take effect.", id, *createdVersion)
		}
	}

	data, _ := json.MarshalIndent(result, "", "  ")
	return string(data), nil
}

// execWorkflowActivate activates an immutable workflow version.
// Parameters: id (string, required), version (positive integer, required)
func (s *Server) execWorkflowActivate(ctx context.Context, args map[string]any) (string, error) {
	if s.workflowStore == nil || s.workflowVersionStore == nil {
		return "", fmt.Errorf("workflow version store not configured")
	}

	id, _ := args["id"].(string)
	if id == "" {
		return "", fmt.Errorf("id is required")
	}

	version, err := workflowVersionArg(args["version"])
	if err != nil {
		return "", err
	}

	ver, err := s.workflowVersionStore.GetWorkflowVersion(ctx, id, version)
	if err != nil {
		return "", fmt.Errorf("verify workflow version: %w", err)
	}
	if ver == nil {
		return "", fmt.Errorf("workflow %q version %d not found", id, version)
	}

	if err := s.workflowVersionStore.SetActiveVersion(ctx, id, version); err != nil {
		return "", fmt.Errorf("set active workflow version: %w", err)
	}

	if _, err := s.workflowStore.UpdateWorkflow(ctx, id, service.Workflow{
		Name:        ver.Name,
		Description: ver.Description,
		Graph:       ver.Graph,
		UpdatedBy:   "agent",
	}); err != nil {
		return "", fmt.Errorf("sync workflow with active version: %w", err)
	}

	if s.scheduler != nil {
		if err := s.scheduler.Reload(); err != nil {
			return "", fmt.Errorf("reload scheduler: %w", err)
		}
	}

	data, _ := json.MarshalIndent(map[string]any{
		"status":         "activated",
		"id":             id,
		"active_version": version,
	}, "", "  ")
	return string(data), nil
}

func workflowVersionArg(value any) (int, error) {
	var version int
	switch v := value.(type) {
	case int:
		version = v
	case float64:
		version = int(v)
		if float64(version) != v {
			return 0, fmt.Errorf("version must be a positive integer")
		}
	default:
		return 0, fmt.Errorf("version must be a positive integer")
	}
	if version <= 0 {
		return 0, fmt.Errorf("version must be a positive integer")
	}
	return version, nil
}

// execWorkflowDelete deletes a workflow and its associated triggers.
// Parameters: id (string, required)
func (s *Server) execWorkflowDelete(ctx context.Context, args map[string]any) (string, error) {
	if s.workflowStore == nil {
		return "", fmt.Errorf("workflow store not configured")
	}

	id, _ := args["id"].(string)
	if id == "" {
		return "", fmt.Errorf("id is required")
	}

	// Delete all triggers associated with this workflow.
	var hadCronTriggers bool
	if s.triggerStore != nil {
		triggers, err := s.triggerStore.ListTriggers(ctx, id)
		if err == nil {
			for _, t := range triggers {
				if t.Type == "cron" {
					hadCronTriggers = true
				}
				_ = s.triggerStore.DeleteTrigger(ctx, t.ID)
			}
		}
	}

	if err := s.workflowStore.DeleteWorkflow(ctx, id); err != nil {
		return "", fmt.Errorf("delete workflow: %w", err)
	}

	if hadCronTriggers && s.scheduler != nil {
		_ = s.scheduler.Reload()
	}

	return fmt.Sprintf("Workflow %q deleted successfully.", id), nil
}

// execWorkflowRun executes a workflow.
// Parameters: id (string, required), inputs (object, optional), sync (bool, optional)
func (s *Server) execWorkflowRun(ctx context.Context, args map[string]any) (string, error) {
	if s.workflowStore == nil {
		return "", fmt.Errorf("workflow store not configured")
	}

	id, _ := args["id"].(string)
	if id == "" {
		return "", fmt.Errorf("id is required")
	}

	wf, err := s.workflowStore.GetWorkflow(ctx, id)
	if err != nil {
		return "", fmt.Errorf("get workflow: %w", err)
	}
	if wf == nil {
		return "", fmt.Errorf("workflow %q not found", id)
	}

	// Use active version graph if available.
	graphToRun := wf.Graph
	if wf.ActiveVersion != nil && s.workflowVersionStore != nil {
		ver, err := s.workflowVersionStore.GetWorkflowVersion(ctx, id, *wf.ActiveVersion)
		if err == nil && ver != nil {
			graphToRun = ver.Graph
		}
	}

	inputs, err := workflowToolInputs(args["inputs"])
	if err != nil {
		return "", err
	}

	syncMode, _ := args["sync"].(bool)

	// Async runs outlive this tool call; build the engine on a context that
	// keeps the identity but not the call's cancellation, or every lazy
	// lookup (skills, providers, variables) fails with "context canceled".
	engineCtx := ctx
	if !syncMode {
		engineCtx = context.WithoutCancel(ctx)
	}
	engine := s.buildWorkflowEngine(engineCtx)

	// Find input nodes as entry points.
	var entryNodeIDs []string
	hasOutputNode := false
	for _, n := range graphToRun.Nodes {
		if n.Type == "input" {
			entryNodeIDs = append(entryNodeIDs, n.ID)
		}
		if n.Type == "output" {
			hasOutputNode = true
		}
	}

	if workflow.HasDurableWait(graphToRun, entryNodeIDs) {
		job, err := s.enqueueDurableWorkflow(ctx, id, graphToRun, inputs, entryNodeIDs, "api")
		if err != nil {
			return "", fmt.Errorf("queue durable workflow: %w", err)
		}
		data, _ := json.Marshal(map[string]any{"run_id": job.ID, "workflow_id": id, "status": "queued", "durable": true})
		return string(data), nil
	}

	if syncMode && hasOutputNode {
		result, err := engine.Run(s.withWorkflowTrace(ctx, id), graphToRun, inputs, entryNodeIDs, nil)
		if err != nil {
			return "", fmt.Errorf("workflow execution failed: %w", err)
		}

		data, _ := json.MarshalIndent(map[string]any{
			"status":  "completed",
			"outputs": result.Outputs,
		}, "", "  ")
		return string(data), nil
	}

	// Async execution: tracked like API runs, so it appears in active runs
	// (and can be stopped) and in run history.
	runID, runCtx, cleanup := s.registerRun(context.WithoutCancel(ctx), id, "tool")
	go func() {
		defer cleanup()
		history := s.startRunHistory(runCtx, runID, id, "tool", "")
		result, err := engine.Run(runCtx, graphToRun, inputs, entryNodeIDs, nil)
		history.finish(result, err)
		if err != nil {
			slog.Error("workflow_run: workflow execution failed", "workflow_id", id, "run_id", runID, "error", err)
		}
	}()

	return fmt.Sprintf("Workflow %q started asynchronously (run_id %s).", id, runID), nil
}

// execTriggerList lists triggers, optionally filtered by workflow ID and/or scope.
func (s *Server) execTriggerList(ctx context.Context, args map[string]any) (string, error) {
	if s.triggerStore == nil {
		return "", fmt.Errorf("trigger store not configured")
	}

	workflowID, _ := args["workflow_id"].(string)
	scope, _ := args["scope"].(string)

	var triggers []service.Trigger
	var err error
	if workflowID != "" {
		triggers, err = s.triggerStore.ListTriggers(ctx, workflowID)
	} else {
		triggers, err = s.triggerStore.ListAllTriggers(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("list triggers: %w", err)
	}

	// Filter by scope if provided (user-level isolation)
	if scope != "" {
		var filtered []service.Trigger
		for _, t := range triggers {
			if t.CreatedBy == scope {
				filtered = append(filtered, t)
			} else if cfg, ok := t.Config["scope"].(string); ok && cfg == scope {
				filtered = append(filtered, t)
			}
		}
		triggers = filtered
	}

	if len(triggers) == 0 {
		return "No triggers found.", nil
	}

	data, err := json.MarshalIndent(triggers, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal triggers: %w", err)
	}

	return string(data), nil
}

// execTriggerCreate creates a new cron or HTTP trigger.
func (s *Server) execTriggerCreate(ctx context.Context, args map[string]any) (string, error) {
	if s.triggerStore == nil {
		return "", fmt.Errorf("trigger store not configured")
	}

	workflowID, _ := args["workflow_id"].(string)
	organizationID, _ := args["organization_id"].(string)
	triggerType, _ := args["type"].(string)
	if triggerType == "" || (workflowID == "") == (organizationID == "") {
		return "", fmt.Errorf("type and exactly one of workflow_id or organization_id are required")
	}
	if organizationID != "" && triggerType != "cron" {
		return "", fmt.Errorf("organization schedules must be cron triggers")
	}

	config := make(map[string]any)
	if triggerType == "cron" {
		schedule, _ := args["schedule"].(string)
		if schedule == "" {
			return "", fmt.Errorf("schedule is required for cron triggers (e.g., '0 6 * * *')")
		}
		config["schedule"] = schedule
		if tz, ok := args["timezone"].(string); ok && tz != "" {
			config["timezone"] = tz
		}
	}
	if payload, ok := args["payload"].(map[string]any); ok {
		config["payload"] = payload
	}
	applyScheduledTaskArgs(config, args)

	enabled := true
	if e, ok := args["enabled"].(bool); ok {
		enabled = e
	}

	// Store scope (user identity) in config for per-user isolation
	if scope, ok := args["scope"].(string); ok && scope != "" {
		config["scope"] = scope
	}

	trigger := service.Trigger{
		WorkflowID: workflowID,
		TargetType: service.TriggerTargetWorkflow,
		TargetID:   workflowID,
		Type:       triggerType,
		Config:     config,
		Enabled:    enabled,
	}
	if organizationID != "" {
		trigger.WorkflowID = ""
		trigger.TargetType = service.TriggerTargetOrganization
		trigger.TargetID = organizationID
	}
	if err := s.validateScheduledTaskTrigger(ctx, trigger); err != nil {
		return "", err
	}

	if alias, ok := args["alias"].(string); ok && alias != "" {
		trigger.Alias = alias
	}
	if entryNodeID, ok := args["entry_node_id"].(string); ok && entryNodeID != "" {
		trigger.EntryNodeID = entryNodeID
	}
	// Tag with creator scope for filtering
	if scope, ok := config["scope"].(string); ok {
		trigger.CreatedBy = scope
	}

	record, err := s.triggerStore.CreateTrigger(ctx, trigger)
	if err != nil {
		return "", fmt.Errorf("create trigger: %w", err)
	}
	if record.Type == "cron" && record.Enabled && s.scheduler != nil {
		if err := s.scheduler.Reload(); err != nil {
			slog.Error("scheduler reload failed after trigger_create", "error", err)
		}
	}

	return withBindingRequired(record, "trigger", record.ID,
		"This trigger does not run until a person approves which account it runs as. The user is shown an approval prompt; tell them to approve it there (or on the Cron schedules / Webhooks page).")
}

// withBindingRequired reports a new unattended subject (trigger, bot, gateway
// MCP server) together with the fact that it cannot run until a person
// approves its execution identity. Chat surfaces render binding_required as an
// approval card; the approval itself is the person's own authenticated
// request, never something a tool can do.
func withBindingRequired(record any, kind, subjectID, note string) (string, error) {
	raw, err := json.Marshal(record)
	if err != nil {
		return "", fmt.Errorf("marshal %s: %w", kind, err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("marshal %s: %w", kind, err)
	}
	out["binding_required"] = map[string]any{"kind": kind, "subject_id": subjectID, "note": note}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal %s: %w", kind, err)
	}
	return string(data), nil
}

// applyScheduledTaskArgs copies the organization-schedule task fields from
// tool arguments into a trigger config. Absent arguments leave it unchanged.
func applyScheduledTaskArgs(config map[string]any, args map[string]any) {
	for _, key := range []string{"task_title", "task_description", "notify_bot_id", "notify_chat_id"} {
		if v, ok := args[key].(string); ok {
			config[key] = v
		}
	}
	if v, ok := args["notify_chat_id"].(float64); ok {
		config["notify_chat_id"] = strconv.FormatInt(int64(v), 10)
	}
	if v, ok := args["max_iterations"].(float64); ok {
		config["max_iterations"] = v
	}
}

// execTriggerGet gets a trigger by ID.
func (s *Server) execTriggerGet(ctx context.Context, args map[string]any) (string, error) {
	if s.triggerStore == nil {
		return "", fmt.Errorf("trigger store not configured")
	}

	return multiGet(ctx, args, "id", func(ctx context.Context, id string) (string, error) {
		trigger, err := s.triggerStore.GetTrigger(ctx, id)
		if err != nil {
			return "", fmt.Errorf("get trigger: %w", err)
		}
		if trigger == nil {
			return "", fmt.Errorf("trigger %q not found", id)
		}

		data, _ := json.MarshalIndent(trigger, "", "  ")
		return string(data), nil
	})
}

// execTriggerUpdate updates a trigger.
func (s *Server) execTriggerUpdate(ctx context.Context, args map[string]any) (string, error) {
	if s.triggerStore == nil {
		return "", fmt.Errorf("trigger store not configured")
	}

	id, _ := args["id"].(string)
	if id == "" {
		return "", fmt.Errorf("id is required")
	}

	existing, err := s.triggerStore.GetTrigger(ctx, id)
	if err != nil || existing == nil {
		return "", fmt.Errorf("trigger %q not found", id)
	}

	if schedule, ok := args["schedule"].(string); ok && schedule != "" {
		if existing.Config == nil {
			existing.Config = make(map[string]any)
		}
		existing.Config["schedule"] = schedule
	}
	if tz, ok := args["timezone"].(string); ok && tz != "" {
		if existing.Config == nil {
			existing.Config = make(map[string]any)
		}
		existing.Config["timezone"] = tz
	}
	if payload, ok := args["payload"].(map[string]any); ok {
		if existing.Config == nil {
			existing.Config = make(map[string]any)
		}
		existing.Config["payload"] = payload
	}
	if enabled, ok := args["enabled"].(bool); ok {
		existing.Enabled = enabled
	}
	if existing.Config == nil {
		existing.Config = make(map[string]any)
	}
	applyScheduledTaskArgs(existing.Config, args)
	if err := s.validateScheduledTaskTrigger(ctx, *existing); err != nil {
		return "", err
	}

	updated, err := s.triggerStore.UpdateTrigger(ctx, id, *existing)
	if err != nil {
		return "", fmt.Errorf("update trigger: %w", err)
	}
	if updated != nil && updated.Type == "cron" && s.scheduler != nil {
		if err := s.scheduler.Reload(); err != nil {
			slog.Error("scheduler reload failed after trigger_update", "error", err)
		}
	}

	data, _ := json.MarshalIndent(updated, "", "  ")
	return string(data), nil
}

// execTriggerDelete deletes a trigger.
func (s *Server) execTriggerDelete(ctx context.Context, args map[string]any) (string, error) {
	if s.triggerStore == nil {
		return "", fmt.Errorf("trigger store not configured")
	}

	id, _ := args["id"].(string)
	if id == "" {
		return "", fmt.Errorf("id is required")
	}

	if err := s.triggerStore.DeleteTrigger(ctx, id); err != nil {
		return "", fmt.Errorf("delete trigger: %w", err)
	}

	return fmt.Sprintf("Trigger %q deleted.", id), nil
}

// buildWorkflowEngine creates a workflow engine with all the server's
// lookup functions wired in. This is a helper shared by workflow execution
// tools and the chat_reply node.
func (s *Server) buildWorkflowEngine(ctx context.Context) *workflow.Engine {
	providerLookup := func(key string) (service.LLMProvider, string, error) {
		info, err := s.getExecutionProviderInfo(ctx, key)
		if err != nil {
			return nil, "", err
		}
		return info.provider, info.defaultModel, nil
	}

	skillLookup := workflow.SkillLookup(s.storeSkillLookup(ctx))

	var varLookup workflow.VarLookup
	var varLister workflow.VarLister
	if s.variableStore != nil {
		varLookup = nonSecretVariableLookup(ctx, s.variableStore)
		varLister = func() (map[string]string, error) { return s.runtimeVariableLister(ctx) }
	}

	var nodeConfigLookup workflow.NodeConfigLookup
	if s.nodeConfigStore != nil {
		nodeConfigLookup = func(id string) (*service.NodeConfig, error) {
			return s.nodeConfigStore.GetNodeConfig(ctx, id)
		}
	}

	var workflowLookup workflow.WorkflowLookup
	if s.workflowStore != nil {
		workflowLookup = func(ctx context.Context, id string) (*service.Workflow, error) {
			return s.workflowStore.GetWorkflow(ctx, id)
		}
	}

	var agentLookup workflow.AgentLookup
	if s.agentStore != nil {
		agentLookup = func(ctx context.Context, id string) (*service.Agent, error) {
			return s.agentStore.GetAgent(ctx, id)
		}
	}

	return workflow.NewEngineWithDependencies(workflow.Dependencies{
		ProviderLookup:        providerLookup,
		ScopedProviderLookup:  s.runtimeProviderLookup,
		SkillLookup:           skillLookup,
		MCPSetToolLister:      s.listExecutionMCPSetTools,
		SpaceMCPTools:         s.spaceMCPToolset,
		MCPSetToolCaller:      s.callExecutionMCPSetTool,
		VarLookup:             varLookup,
		VarLister:             varLister,
		ScopedVarLister:       s.runtimeVariableLister,
		NodeConfigLookup:      nodeConfigLookup,
		WorkflowLookup:        workflowLookup,
		WorkflowByNameLookup:  s.workflowByNameLookupFunc(),
		WorkflowExecutor:      s.workflowExecutorFunc(),
		AgentLookup:           agentLookup,
		ConnectionLookup:      s.connectionLookupFunc(),
		VarSave:               s.varSaveFunc(),
		BuiltinToolDispatcher: s.dispatchBuiltinTool,
		AgentRunner:           s.workflowAgentRunner,
		BuiltinToolDefs:       s.builtinToolDefsForWorkflow(),
		ChatMessageCreator:    s.chatMessageCreatorFunc(),
		ChatSessionLookup:     s.chatSessionLookupFunc(),
		RecordUsage:           s.recordUsageFunc(),
		CheckBudget:           s.checkBudgetFunc(),
		RecordObservation:     s.recordObservationFunc(),
		GoalAncestry:          s.goalAncestryFunc(),
		VersionLookup:         s.versionLookupFunc(),
		LoopGov:               s.loopGov,
	})
}

// workflowByNameLookupFunc returns a WorkflowByNameLookupFunc used by
// agent_call nodes to resolve workflows attached to an agent via
// AgentConfig.Workflows. Returns nil when no workflow store is configured.
func (s *Server) workflowByNameLookupFunc() workflow.WorkflowByNameLookupFunc {
	if s.workflowStore == nil {
		return nil
	}
	return func(ctx context.Context, name string) (*service.Workflow, error) {
		return s.workflowStore.GetWorkflowByName(ctx, name)
	}
}

// workflowExecutorFunc returns a WorkflowExecutorFunc used by agent_call
// nodes to dispatch `wf_<name>` tool calls via the server's workflow engine.
func (s *Server) workflowExecutorFunc() workflow.WorkflowExecutorFunc {
	return func(ctx context.Context, wf *service.Workflow, args map[string]any) (string, error) {
		return s.executeWorkflowTool(ctx, wf, args)
	}
}

// chatMessageCreatorFunc returns a ChatMessageCreatorFunc that creates messages
// in chat sessions. Returns nil if the chat session store is not configured.
func (s *Server) chatMessageCreatorFunc() workflow.ChatMessageCreatorFunc {
	if s.chatSessionStore == nil {
		return nil
	}
	return func(ctx context.Context, sessionID, role, content string) error {
		_, err := s.chatSessionStore.CreateChatMessage(ctx, service.ChatMessage{
			SessionID: sessionID,
			Role:      role,
			Data: service.ChatMessageData{
				Content: content,
			},
		})
		if err != nil {
			return err
		}
		return s.deliverChatReplyToPlatform(ctx, sessionID, content)
	}
}

// chatSessionLookupFunc returns a ChatSessionLookupFunc that resolves chat
// sessions by ID. Returns nil if the chat session store is not configured.
func (s *Server) chatSessionLookupFunc() workflow.ChatSessionLookupFunc {
	if s.chatSessionStore == nil {
		return nil
	}
	return func(ctx context.Context, id string) (*service.ChatSession, error) {
		return s.chatSessionStore.GetChatSession(ctx, id)
	}
}

// ─── Workflow-as-MCP-Tool Helpers ───

var reNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

// workflowToolName converts a workflow name into a valid MCP tool name.
// Example: "My Data Pipeline" → "wf_my_data_pipeline"
func workflowToolName(wf *service.Workflow) string {
	name := strings.ToLower(strings.TrimSpace(wf.Name))
	name = reNonAlnum.ReplaceAllString(name, "_")
	name = strings.Trim(name, "_")
	if name == "" {
		name = wf.ID
	}
	return "wf_" + name
}

// workflowToolDef builds a service.Tool definition from a workflow.
// It lists available entry points (input node labels) in the description
// so the caller knows which entries are available.
func workflowToolDef(wf *service.Workflow) service.Tool {
	desc := wf.Description
	if desc == "" {
		desc = "Run workflow: " + wf.Name
	}

	// Collect input node labels for the description.
	graph := wf.Graph
	var entryLabels []string
	var entryContracts []string
	for _, n := range graph.Nodes {
		if n.Type == "input" {
			label, _ := n.Data["label"].(string)
			if label == "" {
				label = n.ID
			}
			entryLabels = append(entryLabels, label)
			if fields := workflowInputFieldNames(n.Data["fields"]); len(fields) > 0 {
				entryContracts = append(entryContracts, fmt.Sprintf("%s(%s)", label, strings.Join(fields, ", ")))
			}
		}
	}
	if len(entryLabels) > 0 {
		desc += " | Available entries: " + strings.Join(entryLabels, ", ")
	}
	if len(entryContracts) > 0 {
		desc += " | Entry input keys: " + strings.Join(entryContracts, "; ")
	}

	return service.Tool{
		Name:        workflowToolName(wf),
		Description: desc,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"entry": map[string]any{
					"type":        "string",
					"description": "Name of the input node to enter (the label of the input node). If omitted, all input nodes are triggered.",
				},
				"inputs": map[string]any{
					"type":        "object",
					"description": "Key-value inputs to pass to the selected entry. Pass a native object, not a JSON string and not a data/input wrapper.",
				},
			},
		},
	}
}

func workflowInputFieldNames(value any) []string {
	fields, ok := value.([]any)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(fields))
	for _, field := range fields {
		fieldMap, ok := field.(map[string]any)
		if !ok {
			continue
		}
		name, _ := fieldMap["name"].(string)
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// activeWorkflowToolDef builds the advertised tool from the same graph version
// executeWorkflowTool will run. This prevents draft entries from being exposed
// while an older active version is still pinned.
func (s *Server) activeWorkflowToolDef(ctx context.Context, wf *service.Workflow) service.Tool {
	if wf.ActiveVersion == nil || s.workflowVersionStore == nil {
		return workflowToolDef(wf)
	}
	ver, err := s.workflowVersionStore.GetWorkflowVersion(ctx, wf.ID, *wf.ActiveVersion)
	if err != nil || ver == nil {
		return workflowToolDef(wf)
	}
	active := *wf
	active.Graph = ver.Graph
	return workflowToolDef(&active)
}

// executeWorkflowTool runs a workflow synchronously and returns the JSON result.
// If args contains an "entry" field, only the matching input node is used as
// the entry point. Otherwise all input nodes are triggered.
func (s *Server) executeWorkflowTool(ctx context.Context, wf *service.Workflow, args map[string]any) (string, error) {
	if wf == nil {
		return "", service.ErrExecutionDenied
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "workflows.run", ResourceID: wf.ID}); err != nil {
		return "", err
	}
	graphToRun := wf.Graph
	if wf.ActiveVersion != nil && s.workflowVersionStore != nil {
		ver, err := s.workflowVersionStore.GetWorkflowVersion(ctx, wf.ID, *wf.ActiveVersion)
		if err == nil && ver != nil {
			graphToRun = ver.Graph
		}
	}

	inputs, _ := args["inputs"].(map[string]any)
	if inputs == nil {
		inputs = make(map[string]any)
	}

	engine := s.buildWorkflowEngine(ctx)

	// Resolve entry node IDs.
	entryName, _ := args["entry"].(string)
	var entryNodeIDs []string

	if entryName != "" {
		// Find the input node matching the requested entry by label or ID.
		for _, n := range graphToRun.Nodes {
			if n.Type != "input" {
				continue
			}
			label, _ := n.Data["label"].(string)
			if strings.EqualFold(label, entryName) || n.ID == entryName {
				entryNodeIDs = append(entryNodeIDs, n.ID)
				break
			}
		}
		if len(entryNodeIDs) == 0 {
			return "", fmt.Errorf("input node %q not found in workflow %q", entryName, wf.Name)
		}
	} else {
		// Default: all input nodes.
		for _, n := range graphToRun.Nodes {
			if n.Type == "input" {
				entryNodeIDs = append(entryNodeIDs, n.ID)
			}
		}
	}

	result, err := engine.Run(workflow.ContextWithWorkflowTrace(ctx, wf.ID, wf.Name), graphToRun, inputs, entryNodeIDs, nil)
	if err != nil {
		return "", fmt.Errorf("workflow execution failed: %w", err)
	}

	// The caller already knows its own inputs — echoing them back (exec /
	// script nodes pass their inputs through to downstream ports) only
	// bloats the LLM message history. Strip verbatim input echoes before
	// the result string is fed back to the agent.
	stripWorkflowInputEcho(result.Outputs, inputs)

	response := map[string]any{
		"status":  "completed",
		"outputs": result.Outputs,
	}
	if failure := workflowOutputFailure(result.Outputs); failure != "" {
		response["status"] = "failed"
		response["error"] = failure
	}

	// Compact JSON: this string enters the agent's message history and is
	// re-shipped on every subsequent iteration — indentation is pure cost.
	data, _ := json.Marshal(response)
	return string(data), nil
}

// stripWorkflowInputEcho removes verbatim echoes of the caller's inputs from
// collected workflow outputs. Exec and script nodes merge their inputs into
// their output data, so a wf_* tool result would otherwise repeat the entire
// tool input (e.g. a full scenes/countdown/polish payload) under
// outputs.<handle>.data. Only exact matches of the original inputs map are
// removed; derived or partial data is kept untouched.
func stripWorkflowInputEcho(outputs map[string]any, inputs map[string]any) {
	if len(outputs) == 0 || len(inputs) == 0 {
		return
	}
	// Outputs nest as outputs[<handle>] or outputs[<label>][<handle>]
	// depending on graph shape; the echo sits one level below as "data".
	stripInputEchoRec(outputs, inputs, 3)
}

func stripInputEchoRec(m map[string]any, inputs map[string]any, depth int) {
	for k, v := range m {
		if reflect.DeepEqual(v, inputs) {
			delete(m, k)
			continue
		}
		if sub, ok := v.(map[string]any); ok && depth > 1 {
			stripInputEchoRec(sub, inputs, depth-1)
		}
	}
}

func workflowToolInputs(value any) (map[string]any, error) {
	switch value := value.(type) {
	case nil:
		return make(map[string]any), nil
	case map[string]any:
		return value, nil
	case string:
		if strings.TrimSpace(value) == "" {
			return make(map[string]any), nil
		}
		var inputs map[string]any
		if err := json.Unmarshal([]byte(value), &inputs); err != nil {
			return nil, fmt.Errorf("workflow inputs must be an object or a JSON-encoded object: %w", err)
		}
		if inputs == nil {
			return nil, fmt.Errorf("workflow inputs must decode to an object")
		}
		return inputs, nil
	default:
		return nil, fmt.Errorf("workflow inputs must be an object, got %T", value)
	}
}

func workflowOutputFailure(value any) string {
	switch value := value.(type) {
	case map[string]any:
		if message, ok := value["error"].(string); ok && strings.TrimSpace(message) != "" {
			return message
		}
		if status, ok := value["status"].(string); ok && (strings.EqualFold(status, "error") || strings.EqualFold(status, "failed")) {
			return "workflow output reported status " + status
		}
		if code, ok := workflowExitCode(value["exit_code"]); ok && code != 0 {
			return fmt.Sprintf("workflow command exited with code %d", code)
		}
		for _, field := range []string{"stdout", "result"} {
			text, ok := value[field].(string)
			if !ok || !json.Valid([]byte(strings.TrimSpace(text))) {
				continue
			}
			var nested any
			if err := json.Unmarshal([]byte(text), &nested); err == nil {
				if failure := workflowOutputFailure(nested); failure != "" {
					return failure
				}
			}
		}
		for _, nested := range value {
			if failure := workflowOutputFailure(nested); failure != "" {
				return failure
			}
		}
	case []any:
		for _, nested := range value {
			if failure := workflowOutputFailure(nested); failure != "" {
				return failure
			}
		}
	}

	return ""
}

func workflowExitCode(value any) (int64, bool) {
	switch value := value.(type) {
	case int:
		return int64(value), true
	case int64:
		return value, true
	case float64:
		return int64(value), true
	case json.Number:
		code, err := value.Int64()
		return code, err == nil
	default:
		return 0, false
	}
}
