package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/rakunlabs/logi"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"

	// Blank import triggers init() registration of all built-in node types.
	_ "github.com/rakunlabs/at/internal/service/workflow/nodes"

	mrequestid "github.com/rakunlabs/ada/middleware/requestid"
)

// ─── Trigger CRUD API ───

// triggersResponse wraps a list of trigger records for JSON output.
type triggersResponse struct {
	Triggers []service.Trigger `json:"triggers"`
}

// ListAllTriggersAPI handles GET /api/v1/triggers.
// Supports optional ?type=http or ?type=cron query parameter to filter by trigger type.
func (s *Server) ListAllTriggersAPI(w http.ResponseWriter, r *http.Request) {
	if s.triggerStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	records, err := s.triggerStore.ListAllTriggers(r.Context())
	if err != nil {
		slog.Error("list all triggers failed", "error", err)
		httpResponse(w, fmt.Sprintf("failed to list triggers: %v", err), http.StatusInternalServerError)
		return
	}

	// Apply query filters.
	q := r.URL.Query()
	if filterType := q.Get("type"); filterType != "" {
		filtered := make([]service.Trigger, 0, len(records))
		for _, t := range records {
			if t.Type == filterType {
				filtered = append(filtered, t)
			}
		}
		records = filtered
	}
	if filterTargetType := q.Get("target_type"); filterTargetType != "" {
		filtered := make([]service.Trigger, 0, len(records))
		for _, t := range records {
			if t.TargetType == filterTargetType {
				filtered = append(filtered, t)
			}
		}
		records = filtered
	}
	if filterTargetID := q.Get("target_id"); filterTargetID != "" {
		filtered := make([]service.Trigger, 0, len(records))
		for _, t := range records {
			if t.TargetID == filterTargetID {
				filtered = append(filtered, t)
			}
		}
		records = filtered
	}

	if records == nil {
		records = []service.Trigger{}
	}

	views := make([]triggerView, len(records))
	for i, t := range records {
		views[i] = triggerView{Trigger: t, Schedule: s.triggerScheduleView(t)}
	}

	httpResponseJSON(w, map[string]any{"triggers": views}, http.StatusOK)
}

// triggerView adds live scheduler state to a trigger in list responses.
type triggerView struct {
	service.Trigger
	Schedule *triggerScheduleView `json:"schedule,omitempty"`
}

// triggerScheduleView reports whether this process actually fires a cron
// trigger. Enabled only says the database row is on; a trigger without a
// usable Run as identity, or with an invalid spec, is enabled but never runs.
type triggerScheduleView struct {
	// State is "scheduled", "not_scheduled" or "scheduler_inactive".
	State   string `json:"state"`
	NextRun string `json:"next_run,omitempty"`
}

func (s *Server) triggerScheduleView(t service.Trigger) *triggerScheduleView {
	if t.Type != "cron" || !t.Enabled || s.scheduler == nil {
		return nil
	}
	live := s.scheduler.ScheduleOf(t.ID)
	switch {
	case live.Scheduled:
		view := &triggerScheduleView{State: "scheduled"}
		if !live.NextRun.IsZero() {
			view.NextRun = live.NextRun.UTC().Format(time.RFC3339)
		}
		return view
	case !live.Active:
		return &triggerScheduleView{State: "scheduler_inactive"}
	default:
		return &triggerScheduleView{State: "not_scheduled"}
	}
}

// ListTriggersAPI handles GET /api/v1/workflows/:wf_id/triggers.
func (s *Server) ListTriggersAPI(w http.ResponseWriter, r *http.Request) {
	if s.triggerStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	wfID := r.PathValue("id")
	if wfID == "" {
		httpResponse(w, "workflow id is required", http.StatusBadRequest)
		return
	}

	records, err := s.triggerStore.ListTriggers(r.Context(), wfID)
	if err != nil {
		slog.Error("list triggers failed", "workflow_id", wfID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to list triggers: %v", err), http.StatusInternalServerError)
		return
	}

	if records == nil {
		records = []service.Trigger{}
	}

	httpResponseJSON(w, triggersResponse{Triggers: records}, http.StatusOK)
}

// CreateTriggerAPI handles POST /api/v1/workflows/:wf_id/triggers.
func (s *Server) CreateTriggerAPI(w http.ResponseWriter, r *http.Request) {
	if s.triggerStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	wfID := r.PathValue("id")
	if wfID == "" {
		httpResponse(w, "workflow id is required", http.StatusBadRequest)
		return
	}

	var req service.Trigger
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	if req.Type != "http" && req.Type != "cron" {
		httpResponse(w, "type must be 'http' or 'cron'", http.StatusBadRequest)
		return
	}

	if req.Type == "cron" {
		schedule, _ := req.Config["schedule"].(string)
		if schedule == "" {
			httpResponse(w, "cron trigger requires 'schedule' in config", http.StatusBadRequest)
			return
		}
	}

	userEmail := s.getUserEmail(r)

	// Validate alias uniqueness.
	if req.Alias != "" {
		existing, err := s.triggerStore.GetTriggerByAlias(r.Context(), req.Alias)
		if err != nil {
			slog.Error("check alias uniqueness failed", "alias", req.Alias, "error", err)
			httpResponse(w, "internal error", http.StatusInternalServerError)
			return
		}
		if existing != nil {
			httpResponse(w, fmt.Sprintf("alias %q is already in use", req.Alias), http.StatusConflict)
			return
		}
	}

	req.WorkflowID = wfID
	req.CreatedBy = userEmail
	req.UpdatedBy = userEmail

	record, err := s.triggerStore.CreateTrigger(r.Context(), req)
	if err != nil {
		if triggerWriteError(w, err) {
			return
		}
		slog.Error("create trigger failed", "workflow_id", wfID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to create trigger: %v", err), http.StatusInternalServerError)
		return
	}

	// If it's a cron trigger, reload the scheduler.
	if req.Type == "cron" && req.Enabled && s.scheduler != nil {
		if err := s.scheduler.Reload(); err != nil {
			slog.Error("scheduler reload failed after trigger create", "error", err)
		}
	}

	httpResponseJSON(w, record, http.StatusCreated)
}

// CreateTriggerGenericAPI handles POST /api/v1/triggers.
// Creates a trigger for any target type (workflow, etc.).
func (s *Server) CreateTriggerGenericAPI(w http.ResponseWriter, r *http.Request) {
	if s.triggerStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	var req service.Trigger
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	if req.Type != "http" && req.Type != "cron" {
		httpResponse(w, "type must be 'http' or 'cron'", http.StatusBadRequest)
		return
	}

	if req.TargetType == "" {
		httpResponse(w, "target_type is required", http.StatusBadRequest)
		return
	}
	if req.TargetID == "" {
		httpResponse(w, "target_id is required", http.StatusBadRequest)
		return
	}

	if req.Type == "cron" {
		schedule, _ := req.Config["schedule"].(string)
		if schedule == "" {
			httpResponse(w, "cron trigger requires 'schedule' in config", http.StatusBadRequest)
			return
		}
	}

	userEmail := s.getUserEmail(r)

	// Validate alias uniqueness.
	if req.Alias != "" {
		existing, err := s.triggerStore.GetTriggerByAlias(r.Context(), req.Alias)
		if err != nil {
			slog.Error("check alias uniqueness failed", "alias", req.Alias, "error", err)
			httpResponse(w, "internal error", http.StatusInternalServerError)
			return
		}
		if existing != nil {
			httpResponse(w, fmt.Sprintf("alias %q is already in use", req.Alias), http.StatusConflict)
			return
		}
	}

	// Backward compat: populate WorkflowID for workflow targets.
	if req.TargetType == service.TriggerTargetWorkflow {
		req.WorkflowID = req.TargetID
	}

	req.CreatedBy = userEmail
	req.UpdatedBy = userEmail

	record, err := s.triggerStore.CreateTrigger(r.Context(), req)
	if err != nil {
		if triggerWriteError(w, err) {
			return
		}
		slog.Error("create trigger failed", "target_type", req.TargetType, "target_id", req.TargetID, "error", err)
		httpResponse(w, fmt.Sprintf("failed to create trigger: %v", err), http.StatusInternalServerError)
		return
	}

	// If it's a cron trigger, reload the scheduler.
	if req.Type == "cron" && req.Enabled && s.scheduler != nil {
		if err := s.scheduler.Reload(); err != nil {
			slog.Error("scheduler reload failed after trigger create", "error", err)
		}
	}

	httpResponseJSON(w, record, http.StatusCreated)
}

// GetTriggerAPI handles GET /api/v1/triggers/:id.
func (s *Server) GetTriggerAPI(w http.ResponseWriter, r *http.Request) {
	if s.triggerStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "trigger id is required", http.StatusBadRequest)
		return
	}

	record, err := s.triggerStore.GetTrigger(r.Context(), id)
	if err != nil {
		slog.Error("get trigger failed", "id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to get trigger: %v", err), http.StatusInternalServerError)
		return
	}

	if record == nil {
		httpResponse(w, fmt.Sprintf("trigger %q not found", id), http.StatusNotFound)
		return
	}

	httpResponseJSON(w, record, http.StatusOK)
}

// UpdateTriggerAPI handles PUT /api/v1/triggers/:id.
func (s *Server) UpdateTriggerAPI(w http.ResponseWriter, r *http.Request) {
	if s.triggerStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "trigger id is required", http.StatusBadRequest)
		return
	}

	var req service.Trigger
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	if req.Type != "" && req.Type != "http" && req.Type != "cron" {
		httpResponse(w, "type must be 'http' or 'cron'", http.StatusBadRequest)
		return
	}

	userEmail := s.getUserEmail(r)

	if err := s.validateScheduledTaskTrigger(r.Context(), req); err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Validate alias uniqueness (if alias is being set/changed).
	if req.Alias != "" {
		existing, err := s.triggerStore.GetTriggerByAlias(r.Context(), req.Alias)
		if err != nil {
			slog.Error("check alias uniqueness failed", "alias", req.Alias, "error", err)
			httpResponse(w, "internal error", http.StatusInternalServerError)
			return
		}
		if existing != nil && existing.ID != id {
			httpResponse(w, fmt.Sprintf("alias %q is already in use", req.Alias), http.StatusConflict)
			return
		}
	}

	req.UpdatedBy = userEmail
	record, err := s.triggerStore.UpdateTrigger(r.Context(), id, req)
	if err != nil {
		if triggerWriteError(w, err) {
			return
		}
		slog.Error("update trigger failed", "id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to update trigger: %v", err), http.StatusInternalServerError)
		return
	}

	if record == nil {
		httpResponse(w, fmt.Sprintf("trigger %q not found", id), http.StatusNotFound)
		return
	}

	// Reload scheduler — the trigger's type, schedule, or enabled status may have changed.
	if s.scheduler != nil {
		if err := s.scheduler.Reload(); err != nil {
			slog.Error("scheduler reload failed after trigger update", "error", err)
		}
	}

	httpResponseJSON(w, record, http.StatusOK)
}

// DeleteTriggerAPI handles DELETE /api/v1/triggers/:id.
func (s *Server) DeleteTriggerAPI(w http.ResponseWriter, r *http.Request) {
	if s.triggerStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "trigger id is required", http.StatusBadRequest)
		return
	}

	// Check if the trigger exists and is a cron trigger (for scheduler reload).
	existing, _ := s.triggerStore.GetTrigger(r.Context(), id)

	if err := s.triggerStore.DeleteTrigger(r.Context(), id); err != nil {
		slog.Error("delete trigger failed", "id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to delete trigger: %v", err), http.StatusInternalServerError)
		return
	}

	// Reload scheduler if we deleted a cron trigger.
	if existing != nil && existing.Type == "cron" && s.scheduler != nil {
		if err := s.scheduler.Reload(); err != nil {
			slog.Error("scheduler reload failed after trigger delete", "error", err)
		}
	}

	httpResponse(w, "deleted", http.StatusOK)
}

// triggerWriteError maps webhook routing validation failures to client errors.
func triggerWriteError(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, service.ErrWebhookRouteConflict):
		httpResponse(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrAccessResourceNotFound):
		httpResponse(w, "workflow, entry node or webhook server not found (the server may not be open to this workspace)", http.StatusNotFound)
	case errors.Is(err, service.ErrWorkspaceConflict):
		httpResponse(w, strings.TrimPrefix(err.Error(), service.ErrWorkspaceConflict.Error()+": "), http.StatusBadRequest)
	default:
		return false
	}
	return true
}

// ─── Webhook Handler ───

// WebhookAPI handles POST /webhooks/:trigger_id_or_alias on the main server.
// Triggers hidden from the main route (published only on dedicated webhook
// servers) answer 404 here exactly like unknown ones.
func (s *Server) WebhookAPI(w http.ResponseWriter, r *http.Request) {
	routes, ok := s.store.(service.WebhookServerStorer)
	if s.triggerStore == nil || s.workflowStore == nil || !ok {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	idOrAlias := r.PathValue("id")
	if idOrAlias == "" {
		httpResponse(w, "trigger id or alias is required", http.StatusBadRequest)
		return
	}

	match, err := routes.ResolveMainWebhookRoute(r.Context(), idOrAlias)
	if err != nil {
		slog.Error("webhook: resolve route failed", "id_or_alias", idOrAlias, "error", err)
		httpResponse(w, "internal error", http.StatusInternalServerError)
		return
	}
	if match == nil || match.HideFromMain {
		httpResponse(w, "webhook not found", http.StatusNotFound)
		return
	}
	s.serveWebhook(w, r, match, nil)
}

// serveWebhook runs a resolved webhook for the main route (srv == nil) or a
// dedicated webhook server. It verifies the trigger, the optional signature
// and token, resumes the trigger's execution identity and starts the workflow.
// By default runs asynchronously (202); ?sync=true waits for the first output.
func (s *Server) serveWebhook(w http.ResponseWriter, r *http.Request, match *service.WebhookRouteMatch, srv *service.WebhookServer) {
	started := time.Now()
	rec := &webhookStatusWriter{ResponseWriter: w}
	w = rec
	delivery := service.WebhookDelivery{
		WorkspaceID: match.WorkspaceID, TriggerID: match.TriggerID, WorkflowID: match.WorkflowID,
		Method: r.Method, Path: r.URL.Path, ClientIP: s.webhookClientIP(r),
	}
	if srv != nil {
		delivery.ServerID = srv.ID
	}
	defer func() {
		delivery.Status = rec.statusCode()
		delivery.DurationMS = time.Since(started).Milliseconds()
		if delivery.Status >= 400 && delivery.Error == "" {
			delivery.Error = rec.message()
		}
		s.recordWebhookDelivery(delivery)
	}()

	if match.Type != "http" {
		httpResponse(w, "trigger is not an HTTP trigger", http.StatusBadRequest)
		return
	}

	if !match.Enabled {
		httpResponse(w, "trigger is disabled", http.StatusForbidden)
		return
	}

	// Buffer the request body before returning the response, since r.Body
	// will be closed once the handler returns. The bound protects the process:
	// a webhook payload is held in memory for the workflow.
	limit := int64(service.WebhookMaxBodyBytesCeiling)
	if srv != nil {
		limit = srv.EffectiveMaxBodyBytes()
	}
	bodyBytes, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			httpResponse(w, fmt.Sprintf("request body exceeds %d bytes", limit), http.StatusRequestEntityTooLarge)
			return
		}
		slog.Error("webhook: read body failed", "trigger_id", match.TriggerID, "error", err)
		httpResponse(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	delivery.BodyBytes = int64(len(bodyBytes))

	// The signature is checked before anything else about the caller: it is
	// the trigger's own proof of origin and needs no token.
	if match.Signature != nil {
		if err := verifyWebhookSignature(*match.Signature, r.Header, bodyBytes, time.Now()); err != nil {
			delivery.Error = err.Error()
			httpResponse(w, "invalid webhook signature", http.StatusUnauthorized)
			return
		}
	}

	// Enforce authentication for non-public triggers.
	if !match.Public {
		auth, reason := s.authenticateRequest(r)
		if auth == nil {
			httpResponse(w, "unauthorized: "+reason, http.StatusUnauthorized)
			return
		}

		if auth.token != nil {
			// A gateway token belongs to one workspace and must not start
			// another workspace's workflows.
			if auth.token.WorkspaceID != "" && auth.token.WorkspaceID != match.WorkspaceID {
				httpResponse(w, "token does not have access to this webhook", http.StatusForbidden)
				return
			}
			// Check webhook scoping: if the token restricts webhooks,
			// verify this trigger's ID or alias is in the allowed list.
			webhookMode := service.ResolveAccessMode(auth.token.AllowedWebhooksMode, auth.token.AllowedWebhooks)
			if webhookMode == service.AccessModeNone {
				httpResponse(w, "token does not have access to any webhooks", http.StatusForbidden)
				return
			}
			if webhookMode == service.AccessModeList {
				allowed := false
				for _, w := range auth.token.AllowedWebhooks {
					if w == match.TriggerID || (match.Alias != "" && w == match.Alias) {
						allowed = true
						break
					}
				}
				if !allowed {
					httpResponse(w, "token does not have access to this webhook", http.StatusForbidden)
					return
				}
			}
		}
	}

	bound, bindErr := s.ResumeRuntimeSubject(r.Context(), "trigger", match.TriggerID, nil)
	if bindErr == nil {
		bindErr = service.CheckExecution(bound, service.ExecutionAction{Kind: "resource", Name: "triggers.use", ResourceID: match.TriggerID})
	}
	if bindErr == nil {
		bindErr = service.CheckExecution(bound, service.ExecutionAction{Kind: "resource", Name: "workflows.run", ResourceID: match.WorkflowID})
	}
	if bindErr != nil {
		httpResponse(w, "trigger execution identity unavailable", http.StatusForbidden)
		return
	}
	r = r.WithContext(bound)

	// Re-read the trigger under its own execution identity, which scopes the
	// lookup to the trigger's workspace.
	trigger, err := s.triggerStore.GetTrigger(r.Context(), match.TriggerID)
	if err != nil {
		slog.Error("webhook: get trigger failed", "trigger_id", match.TriggerID, "error", err)
		httpResponse(w, "internal error", http.StatusInternalServerError)
		return
	}
	if trigger == nil || trigger.WorkflowID != match.WorkflowID {
		httpResponse(w, "webhook not found", http.StatusNotFound)
		return
	}

	// Load the workflow.
	wf, err := s.workflowStore.GetWorkflow(r.Context(), trigger.WorkflowID)
	if err != nil {
		slog.Error("webhook: get workflow failed",
			"trigger_id", trigger.ID,
			"workflow_id", trigger.WorkflowID,
			"error", err)
		httpResponse(w, "internal error", http.StatusInternalServerError)
		return
	}

	if wf == nil {
		httpResponse(w, "associated workflow not found", http.StatusNotFound)
		return
	}

	// Use the active version's graph if available.
	graphToRun := wf.Graph
	if wf.ActiveVersion != nil && s.workflowVersionStore != nil {
		ver, err := s.workflowVersionStore.GetWorkflowVersion(r.Context(), trigger.WorkflowID, *wf.ActiveVersion)
		if err != nil {
			slog.Error("webhook: get active version failed",
				"trigger_id", trigger.ID,
				"workflow_id", trigger.WorkflowID,
				"version", *wf.ActiveVersion,
				"error", err)
			// Fall back to wf.Graph on error.
		} else if ver != nil {
			graphToRun = ver.Graph
		}
	}

	// Build structured input data from the HTTP request.
	inputs := map[string]any{
		"method":       r.Method,
		"path":         r.URL.Path,
		"trigger_type": "http",
		"trigger_id":   trigger.ID,
		"triggered_at": time.Now().UTC().Format(time.RFC3339),
	}
	if srv != nil {
		inputs["webhook_server"] = map[string]any{"id": srv.ID, "name": srv.Name}
	}

	// Query parameters (first value per key).
	query := make(map[string]string, len(r.URL.Query()))
	for k, v := range r.URL.Query() {
		if len(v) > 0 {
			query[k] = v[0]
		}
	}
	inputs["query"] = query

	// Request headers (first value per key).
	headers := make(map[string]string, len(r.Header))
	for k := range r.Header {
		headers[k] = r.Header.Get(k)
	}
	inputs["headers"] = headers

	// File content (multipart uploads, PDFs, images) is stored in the run
	// workspace and handed on as file references next to the raw body. A
	// trigger identity without file access keeps the previous behaviour.
	if uploads, err := storeWebhookUploads(r.Context(), r.Header, bodyBytes); err != nil {
		slog.Warn("webhook: store uploaded files failed", "trigger_id", trigger.ID, "error", err)
		inputs["upload_error"] = err.Error()
	} else {
		for k, v := range uploads {
			inputs[k] = v
		}
	}

	// Pass buffered body as an io.ReadCloser so downstream BodyWrapper works.
	inputs["body"] = io.NopCloser(bytes.NewReader(bodyBytes))

	syncMode := r.URL.Query().Get("sync") == "true"

	// Both sync and async modes run the engine in a goroutine that outlives
	// the HTTP request. Use context.Background() so the request context
	// cancellation does not kill background graph execution.
	parentCtx := context.WithoutCancel(r.Context())

	// Enrich context with workflow metadata for structured logging.
	requestID := r.Header.Get(mrequestid.HeaderXRequestID)
	parentCtx = logi.WithContext(parentCtx, slog.With(
		slog.String("workflow_id", trigger.WorkflowID),
		slog.String("workflow_name", wf.Name),
		slog.String("request_id", requestID),
		slog.String("user", s.getUserEmail(r)),
	))

	// Register the run and get a cancellable context.
	runID, ctx, cleanup := s.registerRun(parentCtx, trigger.WorkflowID, "webhook")

	// Build a provider lookup function for the engine.
	providerLookup := func(key string) (service.LLMProvider, string, error) {
		info, err := s.getExecutionProviderInfo(ctx, key)
		if err != nil {
			return nil, "", err
		}
		return info.provider, info.defaultModel, nil
	}

	// Build a skill lookup function for agent_call nodes.
	skillLookup := workflow.SkillLookup(s.storeSkillLookup(ctx))

	// Build a variable lookup function for getVar() in Goja JS.
	var varLookup workflow.VarLookup
	var varLister workflow.VarLister
	if s.variableStore != nil {
		varLookup = nonSecretVariableLookup(ctx, s.variableStore)
		varLister = nonSecretVariableLister(ctx, s.variableStore)
	}

	// Build a node config lookup function for nodes that reference external configs.
	var nodeConfigLookup workflow.NodeConfigLookup
	if s.nodeConfigStore != nil {
		nodeConfigLookup = func(id string) (*service.NodeConfig, error) {
			return s.nodeConfigStore.GetNodeConfig(ctx, id)
		}
	}

	// Build a workflow lookup function for workflow_call nodes.
	var workflowLookup workflow.WorkflowLookup
	if s.workflowStore != nil {
		workflowLookup = func(ctx context.Context, id string) (*service.Workflow, error) {
			return s.workflowStore.GetWorkflow(ctx, id)
		}
	}

	// Build an agent lookup function for agent_call nodes.
	var agentLookup workflow.AgentLookup
	if s.agentStore != nil {
		agentLookup = func(ctx context.Context, id string) (*service.Agent, error) {
			return s.agentStore.GetAgent(ctx, id)
		}
	}

	engine := workflow.NewEngineWithDependencies(workflow.Dependencies{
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

	// Determine entry node(s) for this trigger.
	var entryNodeIDs []string
	hasOutputNode := false
	if trigger.EntryNodeID != "" {
		// Trigger specifies a particular input node to start from.
		entryNodeIDs = []string{trigger.EntryNodeID}
	} else {
		// Fallback: use all input nodes (same as manual run).
		for _, n := range graphToRun.Nodes {
			if n.Type == "input" {
				entryNodeIDs = append(entryNodeIDs, n.ID)
			}
		}
	}
	for _, n := range graphToRun.Nodes {
		if n.Type == "output" {
			hasOutputNode = true
		}
	}
	if workflow.HasDurableWait(graphToRun, entryNodeIDs) {
		// Live readers cannot be checkpointed. Durable webhook payloads have a
		// text body and an optional parsed JSON body, both explicit wire values.
		inputs["body"] = string(bodyBytes)
		var bodyJSON any
		if json.Unmarshal(bodyBytes, &bodyJSON) == nil {
			inputs["body_json"] = bodyJSON
		}
		job, err := s.enqueueDurableWorkflow(ctx, wf.ID, graphToRun, inputs, entryNodeIDs, "webhook")
		cleanup()
		if job != nil {
			delivery.RunID = job.ID
		}
		if err != nil {
			httpResponse(w, err.Error(), http.StatusBadRequest)
			return
		}
		httpResponseJSON(w, map[string]any{"run_id": job.ID, "workflow_id": wf.ID, "status": "queued", "durable": true}, http.StatusAccepted)
		return
	}

	delivery.RunID = runID
	if syncMode && hasOutputNode {
		// Synchronous with output node: run the engine in a goroutine and
		// wait for the first output node to fire. The rest of the graph
		// continues in the background.
		outputCh := make(chan workflow.EarlyOutput, 1)

		go func() {
			defer cleanup()

			logi.Ctx(ctx).Info("webhook: workflow started",
				"trigger_id", trigger.ID,
				"workflow_id", trigger.WorkflowID,
				"run_id", runID)
			history := s.startRunHistory(ctx, runID, trigger.WorkflowID, "webhook", trigger.ID)
			result, err := engine.Run(ctx, graphToRun, inputs, entryNodeIDs, outputCh)
			history.finish(result, err)
			if err != nil {
				logi.Ctx(ctx).Error("webhook: workflow execution failed",
					"trigger_id", trigger.ID,
					"workflow_id", trigger.WorkflowID,
					"run_id", runID,
					"error", err)
				return
			}

			logi.Ctx(ctx).Info("webhook: workflow completed",
				"trigger_id", trigger.ID,
				"workflow_id", trigger.WorkflowID,
				"run_id", runID,
				"output_keys", mapKeys(result.Outputs))
		}()

		early := <-outputCh
		if early.Err != nil {
			logi.Ctx(ctx).Error("webhook: workflow execution failed",
				"trigger_id", trigger.ID,
				"workflow_id", trigger.WorkflowID,
				"run_id", runID,
				"error", early.Err)
			httpResponse(w, fmt.Sprintf("workflow execution failed: %v", early.Err), http.StatusInternalServerError)
			return
		}

		writeWorkflowSyncResponse(w, runWorkflowResponse{
			RunID:      runID,
			WorkflowID: trigger.WorkflowID,
			Status:     "completed",
			Outputs:    early.Outputs,
		}, early.Response)
	} else {
		// Asynchronous (or sync without output node): run in goroutine,
		// return immediately. Nothing to wait for.
		go func() {
			defer cleanup()

			logi.Ctx(ctx).Info("webhook: workflow started",
				"trigger_id", trigger.ID,
				"workflow_id", trigger.WorkflowID,
				"run_id", runID)
			history := s.startRunHistory(ctx, runID, trigger.WorkflowID, "webhook", trigger.ID)
			result, err := engine.Run(ctx, graphToRun, inputs, entryNodeIDs, nil)
			history.finish(result, err)
			if err != nil {
				logi.Ctx(ctx).Error("webhook: workflow execution failed",
					"trigger_id", trigger.ID,
					"workflow_id", trigger.WorkflowID,
					"run_id", runID,
					"error", err)
				return
			}

			logi.Ctx(ctx).Info("webhook: workflow completed",
				"trigger_id", trigger.ID,
				"workflow_id", trigger.WorkflowID,
				"run_id", runID,
				"output_keys", mapKeys(result.Outputs))
		}()

		httpResponseJSON(w, runWorkflowResponse{
			RunID:      runID,
			WorkflowID: trigger.WorkflowID,
			Status:     "running",
		}, http.StatusAccepted)
	}
}
