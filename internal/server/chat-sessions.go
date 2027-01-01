package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"
	"github.com/rakunlabs/query"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/agentloop"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// ─── Chat Session CRUD ───

// chatSessionForRequest loads a session and enforces workspace + owner scope
// for the browser CRUD surface. Sessions are per-account: a scoped principal
// reaches only sessions it owns, while platform administrators additionally
// reach ownerless rows (bot/platform sessions and legacy data) in their
// selected workspace. Foreign and unknown sessions are deliberately
// indistinguishable (both 404) so ownership cannot be probed — the
// Playground precedent. Legacy admin-token requests carry no principal and
// keep their historical full access.
func (s *Server) chatSessionForRequest(r *http.Request, id string) (*service.ChatSession, int, string) {
	record, err := s.chatSessionStore.GetChatSession(r.Context(), id)
	if err != nil {
		slog.Error("get chat session failed", "id", id, "error", err)
		return nil, http.StatusInternalServerError, fmt.Sprintf("failed to get chat session: %v", err)
	}
	if record == nil {
		return nil, http.StatusNotFound, fmt.Sprintf("session %q not found", id)
	}
	if principal, ok := service.AccessPrincipalFromContext(r.Context()); ok {
		// Rows persisted before workspace attribution report the column
		// default; an in-memory record without one means the same thing.
		workspace := record.WorkspaceID
		if workspace == "" {
			workspace = service.DefaultWorkspaceID
		}
		if workspace != principal.WorkspaceID || (!principal.PlatformAdmin && (record.OwnerUserID == "" || record.OwnerUserID != principal.UserID)) {
			return nil, http.StatusNotFound, fmt.Sprintf("session %q not found", id)
		}
	}
	return record, 0, ""
}

// ListChatSessionsAPI handles GET /api/v1/chat/sessions.
//
// Optional query params (filter applied after store list):
//   - bot_config_id=<id>  — only sessions tied to that BotConfig
//   - platform=<key>      — only sessions for that platform (telegram, discord, …)
//
// These two filters live in the JSON config column, which the generic query
// builder cannot index on, so we extract them up-front and post-filter the
// store result. The session count per deployment is small (hundreds at most),
// so this is acceptable for now.
func (s *Server) ListChatSessionsAPI(w http.ResponseWriter, r *http.Request) {
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	rawQuery := r.URL.RawQuery
	urlVals := r.URL.Query()
	botFilter := urlVals.Get("bot_config_id")
	platformFilter := urlVals.Get("platform")

	// Strip our custom params from the raw query so query.Parse doesn't try to
	// build a SQL expression for them (there is no such column).
	if botFilter != "" || platformFilter != "" {
		urlVals.Del("bot_config_id")
		urlVals.Del("platform")
		rawQuery = urlVals.Encode()
	}

	q, err := query.Parse(rawQuery)
	if err != nil {
		httpResponse(w, fmt.Sprintf("invalid query: %v", err), http.StatusBadRequest)
		return
	}

	records, err := s.chatSessionStore.ListChatSessions(r.Context(), q)
	if err != nil {
		slog.Error("list chat sessions failed", "error", err)
		httpResponse(w, fmt.Sprintf("failed to list chat sessions: %v", err), http.StatusInternalServerError)
		return
	}

	if records == nil {
		records = &service.ListResult[service.ChatSession]{Data: []service.ChatSession{}}
	}

	if botFilter != "" || platformFilter != "" {
		filtered := records.Data[:0:0]
		for _, sess := range records.Data {
			if botFilter != "" && sess.Config.BotConfigID != botFilter {
				continue
			}
			if platformFilter != "" && sess.Config.Platform != platformFilter {
				continue
			}
			filtered = append(filtered, sess)
		}
		records.Data = filtered
		records.Meta.Total = uint64(len(filtered))
	}

	httpResponseJSON(w, records, http.StatusOK)
}

// GetChatSessionAPI handles GET /api/v1/chat/sessions/{id}.
func (s *Server) GetChatSessionAPI(w http.ResponseWriter, r *http.Request) {
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "session id is required", http.StatusBadRequest)
		return
	}

	record, status, msg := s.chatSessionForRequest(r, id)
	if record == nil {
		httpResponse(w, msg, status)
		return
	}

	httpResponseJSON(w, record, http.StatusOK)
}

// CreateChatSessionAPI handles POST /api/v1/chat/sessions.
func (s *Server) CreateChatSessionAPI(w http.ResponseWriter, r *http.Request) {
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	var req service.ChatSession
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	if req.Config.OrganizationChat {
		if req.OrganizationID == "" || req.TaskID != "" {
			httpResponse(w, "organization chat requires organization_id and no task_id", http.StatusBadRequest)
			return
		}
		ctx, err := s.bindRuntimePrincipal(r.Context(), "chat")
		if err != nil {
			httpResponse(w, fmt.Sprintf("organization chat unavailable: %v", err), http.StatusForbidden)
			return
		}
		org, err := s.chatOrganization(ctx, req.OrganizationID)
		if err != nil {
			httpResponse(w, err.Error(), http.StatusForbidden)
			return
		}
		req.AgentID = org.HeadAgentID
		req.Config = service.ChatSessionConfig{OrganizationChat: true, DisableTaskResultSync: true}
		if req.Name == "" {
			req.Name = org.Name
		}
	}
	if req.AgentID == "" {
		httpResponse(w, "agent_id is required", http.StatusBadRequest)
		return
	}

	// Validate agent exists.
	if s.agentStore != nil {
		agent, err := s.agentStore.GetAgent(r.Context(), req.AgentID)
		if err != nil {
			slog.Error("validate agent for session", "agent_id", req.AgentID, "error", err)
			httpResponse(w, fmt.Sprintf("failed to validate agent: %v", err), http.StatusInternalServerError)
			return
		}
		if agent == nil {
			httpResponse(w, fmt.Sprintf("agent %q not found", req.AgentID), http.StatusBadRequest)
			return
		}
	}

	userEmail := s.getUserEmail(r)
	req.CreatedBy = userEmail
	req.UpdatedBy = userEmail

	// Ownership is server-decided, never taken from the request body. A
	// scoped principal pins the session to its workspace and account; the
	// legacy admin-token path keeps the historical unscoped row.
	if principal, ok := service.AccessPrincipalFromContext(r.Context()); ok {
		req.WorkspaceID = principal.WorkspaceID
		req.OwnerUserID = principal.UserID
	} else {
		req.WorkspaceID = ""
		req.OwnerUserID = ""
	}

	record, err := s.chatSessionStore.CreateChatSession(r.Context(), req)
	if err != nil {
		slog.Error("create chat session failed", "error", err)
		httpResponse(w, fmt.Sprintf("failed to create chat session: %v", err), http.StatusInternalServerError)
		return
	}

	httpResponseJSON(w, record, http.StatusCreated)
}

// UpdateChatSessionAPI handles PUT /api/v1/chat/sessions/{id}.
func (s *Server) UpdateChatSessionAPI(w http.ResponseWriter, r *http.Request) {
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "session id is required", http.StatusBadRequest)
		return
	}

	var req service.ChatSession
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	existing, status, msg := s.chatSessionForRequest(r, id)
	if existing == nil {
		httpResponse(w, msg, status)
		return
	}
	if existing.Config.OrganizationChat || req.Config.OrganizationChat {
		if !existing.Config.OrganizationChat || req.AgentID != "" || req.OrganizationID != "" || req.TaskID != "" || req.Config != (service.ChatSessionConfig{}) {
			httpResponse(w, "organization chat target and task links are managed by the server; create a new session to change target", http.StatusBadRequest)
			return
		}
	}

	userEmail := s.getUserEmail(r)
	req.UpdatedBy = userEmail

	record, err := s.chatSessionStore.UpdateChatSession(r.Context(), id, req)
	if err != nil {
		slog.Error("update chat session failed", "id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to update chat session: %v", err), http.StatusInternalServerError)
		return
	}

	if record == nil {
		httpResponse(w, fmt.Sprintf("session %q not found", id), http.StatusNotFound)
		return
	}

	httpResponseJSON(w, record, http.StatusOK)
}

// DeleteChatSessionAPI handles DELETE /api/v1/chat/sessions/{id}.
func (s *Server) DeleteChatSessionAPI(w http.ResponseWriter, r *http.Request) {
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "session id is required", http.StatusBadRequest)
		return
	}

	if existing, status, msg := s.chatSessionForRequest(r, id); existing == nil {
		httpResponse(w, msg, status)
		return
	}

	if err := s.chatSessionStore.DeleteChatSession(r.Context(), id); err != nil {
		slog.Error("delete chat session failed", "id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to delete chat session: %v", err), http.StatusInternalServerError)
		return
	}

	httpResponse(w, "deleted", http.StatusOK)
}

// DeleteChatMessagesAPI handles DELETE /api/v1/chat/sessions/{id}/messages.
func (s *Server) DeleteChatMessagesAPI(w http.ResponseWriter, r *http.Request) {
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "session id is required", http.StatusBadRequest)
		return
	}

	if existing, status, msg := s.chatSessionForRequest(r, id); existing == nil {
		httpResponse(w, msg, status)
		return
	}

	if err := s.chatSessionStore.DeleteChatMessages(r.Context(), id); err != nil {
		slog.Error("delete chat messages failed", "session_id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to delete messages: %v", err), http.StatusInternalServerError)
		return
	}

	httpResponse(w, "messages cleared", http.StatusOK)
}

// ListChatMessagesAPI handles GET /api/v1/chat/sessions/{id}/messages.
func (s *Server) ListChatMessagesAPI(w http.ResponseWriter, r *http.Request) {
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	id := r.PathValue("id")
	if id == "" {
		httpResponse(w, "session id is required", http.StatusBadRequest)
		return
	}

	if existing, status, msg := s.chatSessionForRequest(r, id); existing == nil {
		httpResponse(w, msg, status)
		return
	}

	// Optional pagination for the UI: ?limit=N returns the most recent N
	// messages (chronological order); ?before_id=<msg-id> pages older
	// history for scroll-up lazy loading. Without params the full history
	// is returned (backwards compatible).
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	beforeID := r.URL.Query().Get("before_id")
	afterID := r.URL.Query().Get("after_id")
	if beforeID != "" && afterID != "" {
		httpResponse(w, "before_id and after_id cannot be combined", http.StatusBadRequest)
		return
	}

	var (
		messages []service.ChatMessage
		err      error
	)
	if afterID != "" {
		store, ok := s.chatSessionStore.(service.ChatMessageIncrementalStorer)
		if !ok {
			httpResponse(w, "incremental message reads unavailable", http.StatusNotImplemented)
			return
		}
		if limit <= 0 || limit > 200 {
			limit = 200
		}
		messages, err = store.ListChatMessagesAfter(r.Context(), id, afterID, limit)
	} else if beforeID != "" {
		if limit <= 0 {
			limit = 50
		}
		messages, err = s.chatSessionStore.ListChatMessagesBefore(r.Context(), id, beforeID, limit)
	} else {
		messages, err = s.chatSessionStore.ListChatMessages(r.Context(), id, limit)
	}
	if errors.Is(err, service.ErrChatCursorExpired) {
		httpResponse(w, "message history changed; reload the transcript", http.StatusConflict)
		return
	}
	if err != nil {
		slog.Error("list chat messages failed", "session_id", id, "error", err)
		httpResponse(w, fmt.Sprintf("failed to list messages: %v", err), http.StatusInternalServerError)
		return
	}

	if messages == nil {
		messages = []service.ChatMessage{}
	}

	httpResponseJSON(w, messages, http.StatusOK)
}

// ─── Agentic Send Handler ───

// AgenticEvent represents an event emitted by the agentic loop.
type AgenticEvent struct {
	Type      string `json:"type"`                // "content", "user_message", "tool_call", "tool_progress", "tool_result", "tool_confirm", "done", "error"
	Content   string `json:"content,omitempty"`   // for "content" events
	Final     bool   `json:"final,omitempty"`     // for terminal "content" events
	ToolName  string `json:"tool_name,omitempty"` // for "tool_call", "tool_result", and "tool_confirm"
	ToolID    string `json:"tool_id,omitempty"`   // for "tool_call", "tool_result", and "tool_confirm"
	Result    string `json:"result,omitempty"`    // for "tool_result"
	Error     string `json:"error,omitempty"`     // for "error"
	Arguments string `json:"arguments,omitempty"` // for "tool_confirm": JSON-encoded tool arguments
}

// confirmationResult carries the human's approval decision for a tool call.
type confirmationResult struct {
	approved bool
}

// confirmationTimeout is how long the agentic loop waits for human approval
// before auto-rejecting a tool call.
const confirmationTimeout = 5 * time.Minute

// RunAgenticLoop runs the agentic loop for a chat session, calling onEvent for each event.
// This is the core loop shared by the HTTP SSE handler and bot adapters.
func (s *Server) RunAgenticLoop(ctx context.Context, sessionID, content string, onEvent func(AgenticEvent)) error {
	return s.runAgenticLoopMessage(ctx, sessionID, service.ChatMessageData{Content: content}, onEvent)
}

func (s *Server) runAgenticLoopMessage(ctx context.Context, sessionID string, data service.ChatMessageData, onEvent func(AgenticEvent)) error {
	var bindErr error
	ctx, bindErr = s.bindRuntimePrincipal(ctx, "chat")
	if bindErr != nil {
		return bindErr
	}
	ctx, cleanupTurn := s.registerChatTurn(ctx)
	defer cleanupTurn()
	var resultGovernor workflow.LoopGovernor
	if s.loopGov != nil {
		resultGovernor = workflow.ScopeToolResults(ctx, s.loopGov)
	}
	if err := s.persistRuntimeRun(ctx); err != nil {
		return err
	}
	transientRuntime, transient := subagentRuntimeFromContext(ctx)
	if !transient {
		if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "chats.run", ResourceID: sessionID}); err != nil {
			return err
		}
	}
	// 1. Load session.
	var session *service.ChatSession
	var err error
	if transient {
		value := transientRuntime.Session
		session = &value
	} else {
		session, err = s.chatSessionStore.GetChatSession(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("get session: %w", err)
		}
	}
	if session == nil {
		return fmt.Errorf("session %q not found", sessionID)
	}

	// Organization conversations follow the currently active head, including
	// after an administrator changes the organization roster.
	var chatOrg *service.Organization
	if session.Config.OrganizationChat {
		var err error
		chatOrg, err = s.chatOrganization(ctx, session.OrganizationID)
		if err != nil {
			return err
		}
		session.AgentID = chatOrg.HeadAgentID
	}
	// 2. Load agent config.
	if s.agentStore == nil {
		return fmt.Errorf("agent store not configured")
	}

	var agent *service.Agent
	if transient && transientRuntime.Agent != nil {
		// A synthetic subagent: its provider, skills, MCP sets and tools are
		// each admitted below exactly as a stored agent's are.
		value := *transientRuntime.Agent
		agent = &value
	} else {
		if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: session.AgentID}); err != nil {
			return err
		}
		agent, err = s.agentStore.GetAgent(ctx, session.AgentID)
		if err != nil {
			return fmt.Errorf("get agent: %w", err)
		}
		if agent == nil {
			return fmt.Errorf("agent %q not found", session.AgentID)
		}
	}
	if chatOrg != nil {
		agent = organizationChatAgent(agent, chatOrg)
	}

	// 3. Resolve provider.
	providerKey := agent.Config.Provider
	if providerKey == "" {
		return agentSetupError{"agent has no provider configured"}
	}

	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "providers.use", ResourceID: providerKey}); err != nil {
		return err
	}
	var info ProviderInfo
	var scopedProvider service.LLMProvider
	model := agent.Config.Model
	if transient && transientRuntime.Provider != nil {
		resolved, lookupErr := transientRuntime.Provider(ctx, providerKey, model)
		if lookupErr != nil {
			return agentSetupError{fmt.Sprintf("provider %q or model %q is not available: %v", providerKey, model, lookupErr)}
		}
		info, scopedProvider = resolved, resolved.provider
	} else {
		resolved, lookupErr := s.getExecutionProviderInfo(ctx, providerKey)
		if lookupErr != nil {
			return agentSetupError{fmt.Sprintf("provider %q not found", providerKey)}
		}
		info, scopedProvider = resolved, service.ScopedExecutionProvider(resolved.provider, providerKey)
	}
	if model == "" {
		model = info.defaultModel
	}

	// 4. Load message history.
	// The chat-session loop applies a recency window so long-running
	// sessions don't replay an unbounded history on every user turn.
	// Rows outside this limit are not loaded; the default governor has no
	// summarizer and cannot reconstruct history that was not supplied.
	historyLimit := 0
	if s.loopGov != nil {
		historyLimit = s.loopGov.ChatHistoryLimit()
	}
	if session.Config.HistoryLimit > 0 && (historyLimit == 0 || session.Config.HistoryLimit < historyLimit) {
		historyLimit = session.Config.HistoryLimit
	}
	var dbMessages []service.ChatMessage
	if !transient {
		dbMessages, err = s.chatSessionStore.ListChatMessages(ctx, sessionID, historyLimit)
		if err != nil {
			return fmt.Errorf("load messages: %w", err)
		}
	}

	// 4b. Sanitize message history — remove orphaned tool results that don't follow a tool call.
	// This prevents "tool call result does not follow tool call" errors from LLM providers.
	dbMessages = agentloop.SanitizeChatHistory(dbMessages)

	// 5. Persist user message. A continuation that only answers client tool
	// calls carries no new user text: the stored results already follow the
	// waiting call, so history ends with them.
	continuation := isClientToolContinuation(ctx) && agentloop.MessageText(data.Content) == "" && len(data.Attachments) == 0
	userMsg := service.ChatMessage{
		SessionID: sessionID,
		Role:      "user",
		Data:      data,
	}
	if !transient && !continuation {
		if _, err := s.chatSessionStore.CreateChatMessage(ctx, userMsg); err != nil {
			return fmt.Errorf("persist user message: %w", err)
		}
	}

	// 6. Collect tools from agent config.
	//
	// toolHandlerInfo tracks executable tools configured independently from
	// documentation skills (inline/builtin/delegate).
	type toolHandlerInfo struct {
		handler     string
		handlerType string
	}
	toolHandlers := make(map[string]toolHandlerInfo)

	var allTools []service.Tool
	if chatOrg != nil {
		allTools = append(allTools, organizationChatTools()...)
	}

	mcpTools := s.newAgentMCPTools("agentic loop", nil)
	defer mcpTools.Close()

	// Skills — LAZY (progressive disclosure).
	//
	// SkillRuntime resolves all attached SkillRefs into an in-memory catalog
	// once. The catalog is rendered into the system prompt, and a single
	// `load_skill` meta-tool is exposed. The skill's Markdown instructions
	// are not injected until the LLM activates the skill.
	var transientSkillNames []string
	if transient && transientRuntime.SkillID != "" {
		transientSkillNames = append(transientSkillNames, transientRuntime.SkillID)
	}
	skillRuntime, err := workflow.NewSkillRuntime(ctx, s.executionSkillLookup(ctx), agent.Config.Skills, transientSkillNames,
		func(name string, lookupErr error) {
			slog.Warn("agentic loop: skill lookup failed", "skill", name, "error", lookupErr)
		})
	if err != nil {
		return fmt.Errorf("agentic loop: skill runtime: %w", err)
	}
	ctx = workflow.ContextWithAgentConnections(ctx, agent.Config.Connections, skillRuntime.ConnectionOverrides(agent.Config.Skills))
	// Connect after the bindings are installed: an OAuth MCP upstream whose
	// account source is "agent" reads them while connecting.
	setNames := slices.Clone(agent.Config.MCPSets)
	if d := channelDeveloperFromContext(ctx); d != nil {
		for _, name := range d.sets {
			if !slices.Contains(setNames, name) {
				setNames = append(setNames, name)
			}
		}
	}
	mcpTools.Connect(ctx, setNames, agent.Config.MCPs)
	// Legacy handlers live in paired MCP sets after the documentation-only
	// migration. Attach those executable resources automatically so existing
	// agent skill references continue to work without restoring skill execution.
	if s.mcpSetStore != nil {
		mcpTools.AddSetTools(ctx, skillRuntime.ToolSetNames())
	}
	spaceRefs := agent.Config.DeveloperMCP
	if d := channelDeveloperFromContext(ctx); d != nil && d.mcp != nil {
		spaceRefs = d.mcp
	}
	mcpTools.addSpaceTools(ctx, spaceRefs)
	if spaceRefs == nil && channelDeveloperFromContext(ctx) != nil && agent.Config.DeveloperTools {
		mcpTools.addSpaceFeatures(ctx, nil)
	}
	mcpTools.addDeveloperTools(ctx, agent)
	allTools = append(allTools, mcpTools.DeveloperTools()...)
	// In MCP code mode the MCP tools stay out of the tool list; the model
	// reaches them through code_execute (added with the built-ins below).
	mcpCodeMode := false
	if agent.Config.MCPCodeMode && len(mcpTools.Tools()) > 0 {
		_, mcpCodeMode = s.mcpCodeModeTool(ctx)
	}
	if !mcpCodeMode {
		allTools = append(allTools, mcpTools.Tools()...)
	} else {
		direct, _ := splitMCPCodeModeTools(mcpTools.Tools())
		allTools = append(allTools, direct...)
	}
	forkedSkillPrompt := ""
	if transient && transientRuntime.SkillID != "" {
		loaded, loadErr := skillRuntime.HandleLoadSkill(map[string]any{"skill_name": transientRuntime.SkillID})
		if loadErr != nil {
			return fmt.Errorf("agentic loop: activate forked skill: %w", loadErr)
		}
		forkedSkillPrompt = loaded
	}

	// Builtin tools (from agent config).
	builtinTools := agentBuiltinTools(ctx, agent.Config.BuiltinTools, "agentic loop")
	if skillRuntime.HasFork() {
		builtinTools = append(builtinTools, forkStatusBuiltinTools(ctx, func(name string) bool {
			return slices.ContainsFunc(builtinTools, func(t service.Tool) bool { return t.Name == name })
		})...)
	}
	if mcpCodeMode && !slices.ContainsFunc(builtinTools, func(t service.Tool) bool { return t.Name == codeModeToolName }) {
		tool, _ := s.mcpCodeModeTool(ctx)
		builtinTools = append(builtinTools, tool)
	}
	for _, bt := range builtinTools {
		allTools = append(allTools, bt)
		toolHandlers[bt.Name] = toolHandlerInfo{handler: bt.Name, handlerType: "builtin"}
	}

	// 6b. Task-linked session: inject task context and delegation tools.
	var taskLinked *service.Task
	if session.TaskID != "" && s.taskStore != nil {
		taskLinked, _ = s.taskStore.GetTask(ctx, session.TaskID)
	}
	if taskLinked != nil {
		hasTool := func(name string) bool {
			for _, t := range allTools {
				if t.Name == name {
					return true
				}
			}
			return false
		}
		for _, t := range taskContextToolDefs() {
			if hasTool(t.Name) {
				continue
			}
			allTools = append(allTools, t)
			toolHandlers[t.Name] = toolHandlerInfo{
				handler:     t.Name,
				handlerType: "builtin",
			}
		}
	}

	// If this session is linked to a task in an organization, load delegation tools.
	if session.OrganizationID != "" && taskLinked != nil && s.organizationStore != nil && s.orgAgentStore != nil {
		org, orgErr := s.organizationStore.GetOrganization(ctx, session.OrganizationID)
		if orgErr == nil && org != nil {
			reports, repErr := s.getDirectReports(ctx, org.ID, session.AgentID)
			if repErr == nil {
				delegateTargets := map[string]string{}
				for _, oa := range reports {
					reportAgent, agentErr := s.agentStore.GetAgent(ctx, oa.AgentID)
					if agentErr != nil || reportAgent == nil {
						continue
					}
					toolName := uniqueDelegateToolName(reportAgent.Name, oa.AgentID, delegateTargets)
					delegateTargets[toolName] = oa.AgentID
					allTools = append(allTools, delegateToolDefinition(toolName, reportAgent, oa.Title, s.agentCapabilitySummary(ctx, reportAgent)))
					toolHandlers[toolName] = toolHandlerInfo{handler: oa.AgentID, handlerType: "delegate"}
				}
			}
		}
	}

	// 7. Build system prompt.
	systemPrompt := agent.Config.SystemPrompt
	if forkedSkillPrompt != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += forkedSkillPrompt
	}
	if catalog := skillRuntime.CatalogSystemPrompt(); catalog != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += catalog
	}
	if mcpCodeMode {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		_, hidden := splitMCPCodeModeTools(mcpTools.Tools())
		systemPrompt += mcpCodeModePrompt(hidden)
	}
	if instructions := mcpTools.InstructionsPrompt(); instructions != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += instructions
	}

	// Inject task context into system prompt if this session is task-linked.
	if taskLinked != nil {
		var taskContext strings.Builder
		taskContext.WriteString("\n\n## Current Task\n")
		if taskLinked.Identifier != "" {
			fmt.Fprintf(&taskContext, "**ID**: %s\n", taskLinked.Identifier)
		}
		fmt.Fprintf(&taskContext, "**Title**: %s\n", taskLinked.Title)
		fmt.Fprintf(&taskContext, "**Status**: %s\n", taskLinked.Status)
		if taskLinked.Description != "" {
			fmt.Fprintf(&taskContext, "\n**Description**:\n%s\n", taskLinked.Description)
		}
		if taskLinked.Result != "" {
			resultPreview := taskLinked.Result
			if len(resultPreview) > 2000 {
				resultPreview = resultPreview[:2000] + "\n...(truncated)"
			}
			fmt.Fprintf(&taskContext, "\n**Previous Result**:\n%s\n", resultPreview)
		}
		if session.Config.TaskDiscussionMode {
			taskContext.WriteString("\nThis is an interactive discussion about the task. Answer the user's current message directly using the task context and recent task conversation. Do not repeat the task ID, title, status, assignee, description, or previous result unless the user asks for those details. Do not change task status or result unless the user explicitly asks you to perform an action.")
		} else {
			taskContext.WriteString("\nYou are continuing work on this task interactively. Complete the remaining work and report your results.")
		}
		taskContext.WriteString(taskOperatingProtocolPrompt(taskLinked))
		systemPrompt += taskContext.String()
	}
	if session.Config.Platform != "" {
		systemPrompt += fmt.Sprintf("\n\n## Channel\nPlatform: %s\nUser ID: %s\nChannel ID: %s", session.Config.Platform, session.Config.PlatformUserID, session.Config.PlatformChannelID)
	}
	if prompt := channelRunPromptFromContext(ctx); prompt != "" {
		systemPrompt += "\n\n" + prompt
	}

	// NOTE: User preferences are injected into the system prompt after
	// sessionUserID is derived (below, before the agentic loop starts).

	// 8. Build messages for LLM (system message added after user pref injection below).
	var llmMessages []service.Message

	// Convert DB messages to LLM messages.
	// Consecutive role="tool" messages are grouped into a single role="user"
	// message with tool_result content blocks (Anthropic format).
	var pendingToolResults []service.ContentBlock
	flushToolResults := func() {
		if len(pendingToolResults) > 0 {
			llmMessages = append(llmMessages, service.Message{
				Role:    "user",
				Content: pendingToolResults,
			})
			pendingToolResults = nil
		}
	}
	for _, m := range dbMessages {
		if m.Role == "tool" {
			content, _ := m.Data.Content.(string)
			pendingToolResults = append(pendingToolResults, service.ContentBlock{
				Type:      "tool_result",
				ToolUseID: m.Data.ToolCallID,
				Content:   content,
			})
			continue
		}
		flushToolResults()

		msg := service.Message{
			Role:    m.Role,
			Content: chatMessageContent(m.Data),
		}

		// Reconstruct tool_use content blocks for assistant messages with tool_calls.
		if m.Role == "assistant" && m.Data.ToolCalls != nil {
			var blocks []service.ContentBlock
			if contentStr, ok := m.Data.Content.(string); ok && contentStr != "" {
				blocks = append(blocks, service.ContentBlock{Type: "text", Text: contentStr})
			}
			if tcRaw, err := json.Marshal(m.Data.ToolCalls); err == nil {
				var toolCalls []service.ToolCall
				if json.Unmarshal(tcRaw, &toolCalls) == nil {
					for _, tc := range toolCalls {
						input := tc.Arguments
						if input == nil {
							input = map[string]any{}
						}
						blocks = append(blocks, service.ContentBlock{
							Type:             "tool_use",
							ID:               tc.ID,
							Name:             tc.Name,
							Input:            input,
							ThoughtSignature: tc.ThoughtSignature,
						})
					}
				}
			}
			if len(blocks) > 0 {
				msg.Content = blocks
			}
		}

		llmMessages = append(llmMessages, msg)
	}
	flushToolResults()

	// A continued subagent session starts from its earlier run.
	if transient && len(transientRuntime.History) > 0 {
		llmMessages = append(llmMessages, agentloop.SanitizeMessages(transientRuntime.History)...)
	}

	// Add current user message.
	if !continuation {
		llmMessages = append(llmMessages, service.Message{
			Role:    "user",
			Content: chatMessageContent(data),
		})
	}

	// Strip handlers from executable tools sent to the LLM.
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
	// Tools the caller runs itself (agent gateway): offered to the model,
	// never executed here. Server tools keep their names on collision.
	clientTools := clientToolsFromContext(ctx)
	if len(clientTools) > 0 {
		taken := make(map[string]bool, len(baseLLMTools))
		for _, t := range baseLLMTools {
			taken[t.Name] = true
		}
		kept := clientTools[:0:0]
		for _, t := range clientTools {
			if !taken[t.Name] {
				baseLLMTools = append(baseLLMTools, t)
				kept = append(kept, t)
				taken[t.Name] = true
			}
		}
		clientTools = kept
	}
	// A channel run nobody called by name may stay silent: it is offered a
	// pass tool, and calling it ends the turn without an answer.
	channelMayPass := channelRunMayPass(ctx)
	if channelMayPass {
		baseLLMTools = append(baseLLMTools, channelPassTool)
	}
	channelConsult := channelConsultFromContext(ctx)
	if tool := channelConsultTool(ctx, channelConsult); tool != nil {
		baseLLMTools = append(baseLLMTools, *tool)
	}
	// Every channel run may update the channel's notes.
	channelRun, inChannel := channelRunFromContext(ctx)
	if inChannel {
		baseLLMTools = append(baseLLMTools, channelNotesTool)
	}
	// Developer Space tools in a channel run; a name another source already
	// uses keeps that source.
	channelDeveloper := channelDeveloperFromContext(ctx)
	if channelDeveloper != nil && agent.Config.DeveloperTools {
		taken := make(map[string]bool, len(baseLLMTools))
		for _, t := range baseLLMTools {
			taken[t.Name] = true
		}
		for _, t := range channelDeveloperTools() {
			if !taken[t.Name] {
				baseLLMTools = append(baseLLMTools, t)
			}
		}
		// Tools of MCP servers inside the person's space.
		if spaceRefs == nil {
			for _, t := range s.developerMCPToolList(ctx) {
				if !taken[t.Name] && !mcpTools.Owns(t.Name) {
					baseLLMTools = append(baseLLMTools, t)
				}
			}
		}
	}
	isClientTool := func(name string) bool {
		for _, t := range clientTools {
			if t.Name == name {
				return true
			}
		}
		return false
	}

	// Resolve max iterations and tool timeout.
	//
	// Iteration counter starts fresh at 0 for every RunAgenticLoop call.
	// For task-linked chat sessions, task.MaxIterations (when set) takes
	// precedence over agent.Config.MaxIterations so a complex task can have
	// its own budget without affecting the agent's other interactions.
	taskMax := 0
	if taskLinked != nil {
		taskMax = taskLinked.MaxIterations
	}
	maxIterations := s.loopGov.ClampIterations(agent.Config.MaxIterations, taskMax)

	toolTimeout := time.Duration(agent.Config.ToolTimeout) * time.Second
	if toolTimeout <= 0 {
		toolTimeout = 60 * time.Second
	}

	// Derive a user identity for per-user variable scoping (e.g. OAuth tokens).
	// For bot sessions this is "platform::platform_user_id"; for web sessions
	// it falls back to the session creator.
	principal, _, _ := service.ExecutionFromContext(ctx)
	sessionUserID := principal.UserID

	// Store session user ID and agent ID in context for builtin tool executors.
	ctx = contextWithSessionUserID(ctx, sessionUserID)
	ctx = contextWithAgentID(ctx, agent.ID)
	// If the session is linked to a task, expose its ID so that builtin
	// tools like task_create can auto-inherit parent_id / organization_id
	// from the active task instead of producing orphaned subtasks.
	if taskLinked != nil {
		ctx = contextWithTaskID(ctx, taskLinked.ID)
	}

	// Arbitrary inline handlers may read only non-secret variables. Secret values
	// resolve exclusively at approved tool boundaries such as http_request.
	baseVarLookup := nonSecretVariableLookup(ctx, s.variableStore)
	varLookup := func(key string) (string, error) {
		if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "variables.read", ResourceID: key}); err != nil {
			return "", err
		}
		if baseVarLookup == nil {
			return "", fmt.Errorf("variable store not configured")
		}
		return baseVarLookup(key)
	}
	var varLister workflow.VarLister = func() (map[string]string, error) { return s.runtimeVariableLister(ctx) }
	if index := s.memoryIndexPrompt(ctx, func(name string) bool { return toolHandlers[name].handlerType == "builtin" }); index != "" {
		systemPrompt = strings.TrimSpace(systemPrompt + "\n\n" + index)
	}
	// 9. Inject only the personal preferences exposed by the preference tools.
	if s.userPrefStore != nil && sessionUserID != "" {
		prefs, err := s.userPrefStore.ListUserPreferences(ctx, sessionUserID)
		if err == nil {
			systemPrompt = appendPersonalPreferencesPrompt(systemPrompt, prefs)
		}
	}

	// Prepend system prompt as the first message.
	if systemPrompt != "" {
		llmMessages = append([]service.Message{{
			Role:    "system",
			Content: systemPrompt,
		}}, llmMessages...)
	}
	if transient && transientRuntime.Save != nil {
		defer func() {
			history := llmMessages
			if len(history) > 0 && history[0].Role == "system" {
				history = history[1:]
			}
			transientRuntime.Save(append([]service.Message(nil), history...))
		}()
	}

	// Trace identity: one agentic-loop turn is one trace; the chat
	// session groups turns into a session.
	turnTraceID := chatTraceIDFromContext(ctx)
	if turnTraceID == "" {
		turnTraceID = ulid.Make().String()
	}
	ctx = contextWithChatTraceID(ctx, turnTraceID)
	traceTaskID := ""
	if taskLinked != nil {
		traceTaskID = taskLinked.ID
	}
	loopRunID := sessionID
	if traceTaskID != "" {
		loopRunID = traceTaskID
	}
	observationSource, usageSource, traceSessionID := "chat", "sessions", sessionID
	if run, ok := channelRunFromContext(ctx); ok {
		observationSource, usageSource, traceSessionID = "channels", "channels", run.channelID
	}
	observationContext := agentloop.ObservationContext{
		Source:          observationSource,
		TraceID:         turnTraceID,
		SessionID:       traceSessionID,
		AgentID:         session.AgentID,
		TaskID:          traceTaskID,
		RunID:           turnTraceID,
		OrganizationID:  session.OrganizationID,
		Provider:        providerKey,
		Model:           model,
		ReasoningEffort: agent.Config.ReasoningEffort,
	}
	recordObservation := s.recordObservationFunc()
	generationMetadata := subagentObservationMetadata(ctx)

	// The turn's root span: generations nest under it, and a subagent or
	// workflow launched by one of its tools joins this trace beneath the
	// tool call. It is recorded when the turn returns, with its duration.
	ctx, runSpan := agentloop.StartRun(ctx, &observationContext, agent.Name)
	runInput := agentloop.MessageText(data.Content)
	var runOutput string
	var runErr error
	emit := onEvent
	onEvent = func(ev AgenticEvent) {
		switch {
		case ev.Type == "content" && ev.Final:
			runOutput = ev.Content
		case ev.Type == "error" && runErr == nil:
			runErr = errors.New(ev.Error)
		}
		emit(ev)
	}
	runSpan.Metadata = map[string]any{"agent_id": session.AgentID, "session_id": sessionID}
	for key, value := range generationMetadata {
		runSpan.Metadata[key] = value
	}
	if recordObservation != nil {
		defer func() {
			recordObservation(context.WithoutCancel(ctx), runSpan.Finish(runInput, runOutput, runErr))
		}()
	}

	// Background subagents started during this turn are awaited before the
	// final answer: once the turn ends, a late result has nowhere to go and the
	// user is left looking at a run that never reports back.
	turnRuns := &turnBackgroundRuns{}
	ctx = contextWithTurnBackgroundRuns(ctx, turnRuns)
	subagentProgress := func(toolID string) subagentProgressFunc {
		return func(agentName, summary string) {
			onEvent(AgenticEvent{Type: "tool_progress", ToolName: agentName, ToolID: toolID, Content: summary})
		}
	}

	// 10. Agentic loop.
	// Set when the agent finalizes the linked task via the task_complete /
	// task_block builtin during this turn. The tool executor already wrote
	// the terminal status+result, so the natural-finish auto-sync must not
	// overwrite it (e.g. blocked → completed) with the closing chat text.
	terminalToolCalled := false
	answerOnly := false
	emptyReplyRetried := false
	// Messages the person adds while this turn runs ("steer") join it at the
	// next step boundary. Subagent runs have no person to steer them.
	steerKey := "session:" + sessionID
	deliverSteering := func() bool { return false }
	if !transient {
		endSteering := s.steering.Register(steerKey)
		defer func() {
			// Anything that arrived after the last step is saved, so the next
			// turn sees it instead of it being dropped.
			for _, text := range endSteering() {
				_, _ = s.chatSessionStore.CreateChatMessage(context.WithoutCancel(ctx), service.ChatMessage{SessionID: sessionID, Role: "user", Data: service.ChatMessageData{Content: text}})
			}
		}()
		deliverSteering = func() bool {
			texts := s.steering.Drain(steerKey)
			for _, text := range texts {
				if _, err := s.chatSessionStore.CreateChatMessage(ctx, service.ChatMessage{SessionID: sessionID, Role: "user", Data: service.ChatMessageData{Content: text}}); err != nil {
					slog.Warn("agentic loop: persist steering message", "error", err)
				}
				llmMessages = append(llmMessages, service.Message{Role: "user", Content: text})
				onEvent(AgenticEvent{Type: "user_message", Content: text})
			}
			return len(texts) > 0
		}
	}
	if transient && transientRuntime.Steer != nil {
		deliverSteering = func() bool {
			texts := transientRuntime.Steer()
			for _, text := range texts {
				llmMessages = append(llmMessages, service.Message{Role: "user", Content: text})
			}
			return len(texts) > 0
		}
	}
	for iteration := 0; iteration < maxIterations; iteration++ {
		if !answerOnly {
			deliverSteering()
		}
		// Skills provide instructions only; executable capabilities are
		// configured independently on the agent or MCP sets.
		llmTools := append([]service.Tool{}, baseLLMTools...)
		// Reserve the final available iteration for a user-facing answer instead
		// of spending the entire budget on tools and ending with no reply.
		if iteration > 0 && iteration == maxIterations-1 && !answerOnly {
			answerOnly = true
			llmMessages = append(llmMessages, service.Message{Role: "user", Content: "The available action steps are finished. Now reply directly to me using the results already available. Summarize what was done and any unfinished work honestly. Do not call more tools."})
		}
		if answerOnly {
			llmTools = nil
		}

		if err := ctx.Err(); err != nil {
			onEvent(AgenticEvent{Type: "error", Error: "request cancelled"})
			return nil
		}

		// Organization-linked chats share the same period budget as delegation.
		if session.OrganizationID != "" && s.organizationStore != nil {
			org, orgErr := s.organizationStore.GetOrganization(ctx, session.OrganizationID)
			if orgErr != nil {
				onEvent(AgenticEvent{Type: "error", Error: fmt.Sprintf("Organization budget check failed: %v", orgErr)})
				return nil
			}
			if org != nil {
				if budgetErr := s.checkOrganizationBudget(ctx, org); budgetErr != nil {
					onEvent(AgenticEvent{Type: "error", Error: fmt.Sprintf("Organization budget exceeded: %v", budgetErr)})
					return nil
				}
			}
		}

		// Check agent budget before making an LLM call.
		if s.agentBudgetStore != nil {
			checkBudget := s.checkBudgetFunc()
			if checkBudget != nil {
				if budgetErr := checkBudget(ctx, session.AgentID); budgetErr != nil {
					onEvent(AgenticEvent{Type: "error", Error: fmt.Sprintf("Budget exceeded: %v", budgetErr)})
					return nil
				}
			}
		}

		// Apply the loop governor to window history with rolling summary fallback.
		llmTools = s.availableLoopTools(ctx, llmTools, func(name string) bool {
			handler, ok := toolHandlers[name]
			return ok && handler.handlerType == "builtin"
		})
		resp, windowed, latencyMs, err := callChatProvider(
			ctx, s.loopGov, scopedProvider, model, session.AgentID, loopRunID, llmMessages, llmTools, agent.Config.ReasoningEffort, channelRun.stream,
		)
		if err != nil {
			// Recover from corrupted tool call history — sanitize and retry once.
			if agentloop.IsToolPairingError(err) {
				slog.Warn("agentic loop: tool call history error, sanitizing and retrying",
					"iteration", iteration, "error", err)
				llmMessages = agentloop.SanitizeMessages(llmMessages)
				resp, windowed, latencyMs, err = callChatProvider(
					ctx, s.loopGov, scopedProvider, model, session.AgentID, loopRunID, llmMessages, llmTools, agent.Config.ReasoningEffort, channelRun.stream,
				)
			}
			if err != nil {
				// Record failed call for usage dashboard.
				//
				// Use the provider KEY (the user-facing identifier configured
				// on the agent, e.g. "openai-prod" / "claude-personal") rather
				// than info.providerType (the generic API family like "openai"
				// / "anthropic"). The dashboard groups by user-facing provider.
				if recordUsage := s.recordUsageFunc(); recordUsage != nil {
					_ = recordUsage(ctx, workflow.UsageEvent{
						UserID:         session.OwnerUserID,
						Source:         usageSource,
						OrganizationID: session.OrganizationID,
						AgentID:        session.AgentID,
						TaskID:         traceTaskID,
						Model:          model,
						Provider:       providerKey,
						LatencyMs:      latencyMs,
						Status:         "error",
						ErrorCode:      classifyHTTPError(err),
						ErrorMessage:   err.Error(),
					})
				}
				if recordObservation != nil {
					recordObservation(ctx, agentloop.NewGenerationObservation(agentloop.GenerationObservationParams{
						Context: observationContext, Messages: windowed, Tools: llmTools,
						LatencyMs: latencyMs, Iteration: iteration, Err: err,
						ErrorCode: classifyHTTPError(err), Metadata: generationMetadata,
						Started: time.Now().Add(-time.Duration(latencyMs) * time.Millisecond),
					}))
				}
				slog.Error("agentic loop: chat failed", "iteration", iteration, "error", err)
				onEvent(AgenticEvent{Type: "error", Error: fmt.Sprintf("LLM error: %v", err)})
				return nil
			}
		}

		// Record token usage for cost tracking.
		// Same rule as the error path above: store the provider KEY, not the
		// generic API family.
		if recordUsage := s.recordUsageFunc(); recordUsage != nil {
			if usageErr := recordUsage(ctx, workflow.UsageEvent{
				UserID:         session.OwnerUserID,
				Source:         usageSource,
				OrganizationID: session.OrganizationID,
				AgentID:        session.AgentID,
				TaskID:         traceTaskID,
				Model:          model,
				Provider:       providerKey,
				Usage:          resp.Usage,
				LatencyMs:      latencyMs,
				Status:         "ok",
			}); usageErr != nil {
				slog.Warn("agentic loop: failed to record usage",
					"agent_id", session.AgentID, "error", usageErr)
			}
		}

		// The returned ID parents this iteration's tool observations.
		genObsID := ""
		if recordObservation != nil {
			genObsID = recordObservation(ctx, agentloop.NewGenerationObservation(agentloop.GenerationObservationParams{
				Context: observationContext, Messages: windowed, Tools: llmTools,
				Response: resp, LatencyMs: latencyMs, Iteration: iteration, Metadata: generationMetadata,
				Started: time.Now().Add(-time.Duration(latencyMs) * time.Millisecond),
			}))
		}

		// A model used by a Chats fork skill may generate image bytes directly
		// instead of writing a file through a tool. Save those bytes into that
		// run's output directory so the normal artifact collector can deliver
		// them to the parent chat. Other agent-loop callers have no sink and keep
		// their existing behaviour.
		if len(resp.InlineImages) > 0 {
			names, imageErr := saveChatInlineImages(ctx, resp.InlineImages)
			if len(names) > 0 {
				notice := "Generated image files: " + strings.Join(names, ", ")
				if strings.TrimSpace(resp.Content) == "" {
					resp.Content = notice
				} else {
					resp.Content += "\n\n" + notice
				}
			}
			if imageErr != nil {
				slog.Warn("agentic loop: failed to save generated image", "error", imageErr)
				notice := "Some generated images could not be delivered: " + imageErr.Error()
				if strings.TrimSpace(resp.Content) == "" {
					resp.Content = notice
				} else {
					resp.Content += "\n\n" + notice
				}
			}
		}

		// Emit text content. Bot adapters use Final to avoid concatenating
		// pre-tool narration with the actual answer, while SSE clients can
		// continue displaying every iteration live.
		finalResponse := len(resp.ToolCalls) == 0
		if finalResponse && len(turnRuns.unreported()) > 0 {
			// Hold the answer until background subagents report, then let the
			// model answer with their results instead of ending the turn early.
			if resp.Content != "" {
				onEvent(AgenticEvent{Type: "content", Content: resp.Content})
				_ = s.persistAssistantMessage(ctx, sessionID, resp.Content, nil)
				llmMessages = append(llmMessages, agentloop.AssistantMessage(resp))
			}
			onEvent(AgenticEvent{Type: "tool_progress", ToolName: "agent_run", Content: "waiting for background subagents to finish"})
			report, waitErr := turnRuns.waitAndReport(ctx)
			if waitErr != nil {
				onEvent(AgenticEvent{Type: "error", Error: "request cancelled"})
				return nil
			}
			llmMessages = append(llmMessages, service.Message{Role: "user", Content: report + "\nNow reply to me using these results."})
			continue
		}
		usableFinalReply := finalResponse && strings.TrimSpace(resp.Content) != ""
		if finalResponse && strings.TrimSpace(resp.Content) == "" && channelMayPass {
			// Nobody called it by name: saying nothing is a pass.
			onEvent(AgenticEvent{Type: "pass", Content: "no answer"})
			onEvent(AgenticEvent{Type: "done"})
			return nil
		}
		if finalResponse && strings.TrimSpace(resp.Content) == "" {
			if !emptyReplyRetried && iteration+1 < maxIterations {
				emptyReplyRetried, answerOnly = true, true
				llmMessages = append(llmMessages, service.Message{Role: "user", Content: "Your last response contained no text. Please answer me now in plain text using the tool results and conversation above. Do not call tools. If you could not finish, explain what is missing."})
				continue
			}
			resp.Content = "[No final reply] The model finished without returning a text answer. Tool activity is available for inspection; retry the message to request a summary."
		}
		if answerOnly && len(resp.ToolCalls) > 0 {
			resp.Content = "[Run stopped] The model requested more tools instead of a final answer after the available steps ended. Review the tool activity or continue the conversation."
			finalResponse = true
		}
		if resp.Content != "" || finalResponse {
			onEvent(AgenticEvent{Type: "content", Content: resp.Content, Final: finalResponse})
		}

		llmMessages = append(llmMessages, agentloop.AssistantMessage(resp))

		// If done (no tool calls), persist and finish.
		if finalResponse {
			if err := s.persistAssistantMessage(ctx, sessionID, resp.Content, nil); err != nil {
				onEvent(AgenticEvent{Type: "error", Error: "The answer was received but could not be saved to the session. Keep a copy before leaving this page."})
				return err
			}
			// A message arrived while the model was answering: the turn goes on.
			if !answerOnly && iteration < maxIterations-1 && deliverSteering() {
				continue
			}

			// Auto-sync: if this session is linked to a task, update the task result.
			// Skipped when task_complete / task_block already finalized the
			// task this turn — the tool-provided status+result wins.
			if taskLinked != nil && usableFinalReply && s.taskStore != nil && !session.Config.DisableTaskResultSync && !terminalToolCalled {
				newStatus := service.TaskStatusDone
				if taskLinked.ParentID != "" {
					// Sub-tasks complete as "done" to let the parent know.
					newStatus = service.TaskStatusDone
				}
				if syncErr := s.taskStore.UpdateTaskStatus(ctx, taskLinked.ID, newStatus, resp.Content); syncErr != nil {
					slog.Warn("agentic loop: failed to sync task result",
						"task_id", taskLinked.ID, "error", syncErr)
				} else {
					slog.Info("agentic loop: task result synced from chat",
						"task_id", taskLinked.ID, "status", newStatus)
				}
			}

			onEvent(AgenticEvent{Type: "done"})
			return nil
		}

		// Persist assistant message with tool calls.
		_ = s.persistAssistantMessage(ctx, sessionID, resp.Content, resp.ToolCalls)

		// Execute tool calls.
		var toolResults []service.ContentBlock
		var waitingClient []service.ToolCall
		turnCtx := ctx
		if channelMayPass {
			for _, tc := range resp.ToolCalls {
				if tc.Name == channelPassToolName {
					reason, _ := tc.Arguments["reason"].(string)
					onEvent(AgenticEvent{Type: "pass", Content: clipChannelText(reason, 200)})
					onEvent(AgenticEvent{Type: "done"})
					return nil
				}
			}
		}
		for _, tc := range resp.ToolCalls {
			ctx = turnCtx
			if isClientTool(tc.Name) {
				// Answered by the caller on the next request; the call stays
				// open in the transcript until its result arrives.
				waitingClient = append(waitingClient, tc)
				argsJSON, _ := json.Marshal(tc.Arguments)
				onEvent(AgenticEvent{Type: "client_tool_call", ToolName: tc.Name, ToolID: tc.ID, Arguments: string(argsJSON)})
				continue
			}
			// Check if this tool requires human confirmation. A channel run
			// asks the person it acts for with a card in the channel.
			approve := channelApproverFromContext(ctx)
			developerCall := channelDeveloper != nil && agent.Config.DeveloperTools && !mcpTools.Owns(tc.Name) && (isDeveloperTool(tc.Name) || (spaceRefs == nil && isDeveloperMCPTool(tc.Name)))
			if developerCall && channelDeveloper.needsApproval(tc.Name, tc.Arguments) {
				// Developer Space commands always ask in a channel, whatever
				// the agent's confirmation list says.
				ok, refusal := channelDeveloper.approve(ctx, tc.Name, tc.Arguments)
				if ctx.Err() != nil {
					onEvent(AgenticEvent{Type: "error", Error: "request cancelled"})
					return nil
				}
				if !ok {
					onEvent(AgenticEvent{Type: "tool_call", ToolName: tc.Name, ToolID: tc.ID})
					onEvent(AgenticEvent{Type: "tool_result", ToolName: tc.Name, ToolID: tc.ID, Result: refusal})
					_, block := agentloop.ToolResult(nil, "", tc, refusal)
					toolResults = append(toolResults, block)
					continue
				}
			} else if approve != nil && slices.Contains(agent.Config.ConfirmationRequiredTools, tc.Name) {
				decision := approve(ctx, tc.Name, tc.Arguments, "")
				if ctx.Err() != nil {
					onEvent(AgenticEvent{Type: "error", Error: "request cancelled"})
					return nil
				}
				if !decision.approved {
					onEvent(AgenticEvent{Type: "tool_call", ToolName: tc.Name, ToolID: tc.ID})
					onEvent(AgenticEvent{Type: "tool_result", ToolName: tc.Name, ToolID: tc.ID, Result: decision.refusal})
					_, block := agentloop.ToolResult(nil, "", tc, decision.refusal)
					toolResults = append(toolResults, block)
					continue
				}
			} else if slices.Contains(agent.Config.ConfirmationRequiredTools, tc.Name) || (!transient && mcpTools.developerNeedsApproval(tc.Name, tc.Arguments)) {
				// Serialize arguments for the UI.
				argsJSON, _ := json.Marshal(tc.Arguments)

				// Emit confirmation request to the UI.
				onEvent(AgenticEvent{
					Type:      "tool_confirm",
					ToolName:  tc.Name,
					ToolID:    tc.ID,
					Arguments: string(argsJSON),
				})

				// Wait for human approval. An agent-gateway run has nobody
				// watching AT who could approve, so it is refused at once.
				if isAgentGatewayRun(ctx) || isChannelRun(ctx) || taskWorkAgentFromContext(ctx) != nil {
					result := "Error: This tool needs confirmation, which is not available here. Do not retry it; tell the user it requires approval in AT."
					onEvent(AgenticEvent{Type: "tool_result", ToolName: tc.Name, ToolID: tc.ID, Result: result})
					_, block := agentloop.ToolResult(nil, "", tc, result)
					toolResults = append(toolResults, block)
					continue
				}
				confirmKey := sessionID + ":" + tc.ID
				ch := make(chan confirmationResult, 1)
				s.pendingConfirmations.Store(confirmKey, ch)

				var approved bool
				select {
				case res := <-ch:
					approved = res.approved
				case <-time.After(confirmationTimeout):
					slog.Warn("agentic loop: tool confirmation timed out", "tool", tc.Name, "tool_id", tc.ID)
				case <-ctx.Done():
					s.pendingConfirmations.Delete(confirmKey)
					onEvent(AgenticEvent{Type: "error", Error: "request cancelled"})
					return nil
				}
				s.pendingConfirmations.Delete(confirmKey)

				if !approved {
					slog.Info("agentic loop: tool call rejected by user", "tool", tc.Name, "tool_id", tc.ID)
					result := "Error: User rejected this tool call. Please try a different approach or ask the user for guidance."

					onEvent(AgenticEvent{Type: "tool_call", ToolName: tc.Name, ToolID: tc.ID})
					onEvent(AgenticEvent{Type: "tool_result", ToolName: tc.Name, ToolID: tc.ID, Result: result})

					_, block := agentloop.ToolResult(nil, "", tc, result)
					toolResults = append(toolResults, block)
					continue
				}
			}

			approvedDeveloper := !transient && mcpTools.ownsDeveloper(tc.Name)
			callEvent := AgenticEvent{Type: "tool_call", ToolName: tc.Name, ToolID: tc.ID}
			if transient {
				// Watchers of a subagent see what each call was asked to do.
				if args, marshalErr := json.Marshal(tc.Arguments); marshalErr == nil {
					callEvent.Arguments = string(args)
				}
			}
			onEvent(callEvent)

			toolStarted := time.Now()
			var result string
			var callErr error
			// Work started by this tool (a subagent, a workflow) nests under
			// the tool's observation in the same trace.
			toolObsID := ulid.Make().String()
			ctx, _ = service.WithTraceParent(turnCtx, observationContext.TraceID, toolObsID, observationContext.SessionID)

			if developerCall {
				// The developer tools carry their own timeouts (a clone may
				// take ten minutes, a command up to ten).
				result = s.channelDeveloperCall(ctx, channelDeveloper, tc.Name, tc.Arguments)
			} else if inChannel && tc.Name == channelNotesToolName {
				result, callErr = s.updateChannelNotes(ctx, channelRun.channelID, agent.ID, tc.Arguments)
			} else if channelConsult != nil && tc.Name == channelConsultToolName {
				result, callErr = s.consultChannelAgent(ctx, channelConsult, agent.ID, tc.Arguments, observationContext, toolObsID)
			} else if session.Config.OrganizationChat && isOrganizationChatTool(tc.Name) {
				toolCtx, cancel := context.WithTimeout(ctx, toolTimeout)
				result, callErr = s.executeOrganizationChatTool(toolCtx, session, tc.Name, tc.Arguments)
				cancel()
			} else if tc.Name == workflow.LoadSkillToolName {
				// Activate a skill. Its SystemPrompt is embedded inline in
				// the tool_result text so the LLM picks it up on the next
				// turn — preserving correct assistant→user tool-call
				// sequencing for Anthropic/OpenAI providers.
				forkRequest, forked, forkErr := skillRuntime.ForkRequest(tc.Arguments)
				if forkErr != nil {
					callErr = forkErr
				} else if forked {
					forkCtx := contextWithSubagentProgress(contextWithSubagentSkill(ctx, forkRequest.Skill.ID), subagentProgress(tc.ID))
					result, callErr = s.dispatchBuiltinTool(forkCtx, "agent_run", map[string]any{
						"agent":      forkRequest.Agent,
						"task":       forkRequest.Task,
						"context":    forkRequest.Context,
						"background": forkRequest.Background,
					})
				} else {
					result, callErr = skillRuntime.HandleLoadSkill(tc.Arguments)
				}
			} else if tc.Name == workflow.ReadSkillResourceToolName {
				result, callErr = skillRuntime.HandleReadSkillResource(tc.Arguments)
			} else if setName, ok := mcpTools.SetName(tc.Name); ok {
				// Direct MCPSet tool — no HTTP round-trip.
				callErr = workflow.AuthorizeMCPSetTool(ctx, setName, mcpTools.RemoteName(tc.Name))
				if callErr == nil {
					result, callErr = mcpTools.Call(ctx, tc.Name, tc.Arguments, toolTimeout)
				}
			} else if mcpTools.Owns(tc.Name) {
				callCtx := ctx
				if approvedDeveloper {
					// A risky command got here only past the confirmation above.
					callCtx = contextWithDeveloperApproval(ctx)
				}
				result, callErr = mcpTools.Call(callCtx, tc.Name, tc.Arguments, toolTimeout)
			} else if hi, ok := toolHandlers[tc.Name]; ok {
				if err := workflow.AuthorizeToolHandler(ctx, tc.Name, hi.handlerType, "", hi.handler); err != nil {
					_, block := agentloop.ToolResult(resultGovernor, loopRunID, tc, "Error: execution authority denied")
					toolResults = append(toolResults, block)
					continue
				}
				switch hi.handlerType {
				case "bash":
					result, callErr = workflow.ExecuteBashHandler(ctx, hi.handler, tc.Arguments, varLister, toolTimeout)
				case "builtin":
					var toolCtx context.Context
					var cancel context.CancelFunc
					switch tc.Name {
					case "agent_run":
						// A subagent is a whole agentic loop, not one tool call;
						// the per-tool deadline would cut it off mid-run. It is
						// still bounded by the turn and its own iteration budget.
						toolCtx, cancel = context.WithCancel(contextWithSubagentProgress(ctx, subagentProgress(tc.ID)))
					case codeModeToolName:
						toolCtx, cancel = context.WithTimeout(ctx, codeModeTimeout(toolTimeout))
					default:
						toolCtx, cancel = context.WithTimeout(ctx, toolTimeout)
					}
					if tc.Name == codeModeToolName {
						toolCtx = service.ContextWithCodeModeTools(toolCtx, s.codeModeProvider(mcpTools, codeModeBuiltins(allTools, func(name string) bool { return toolHandlers[name].handlerType == "builtin" }), codeModeExcludedByName(agent.Config.ConfirmationRequiredTools), toolTimeout))
					}
					result, callErr = s.dispatchBuiltinTool(service.ContextWithBuiltinToolScope(toolCtx, func(name string) bool { return toolHandlers[name].handlerType == "builtin" }), tc.Name, tc.Arguments)
					cancel()
					if callErr == nil && (tc.Name == "task_complete" || tc.Name == "task_block") {
						terminalToolCalled = true
					}
				case "delegate":
					// Delegation tool for task-linked chat sessions.
					// Creates a child task and runs org delegation synchronously.
					targetAgentID := hi.handler
					taskText, _ := tc.Arguments["task"].(string)
					if taskText == "" {
						taskText = "Delegated task"
					}
					if contextText, _ := tc.Arguments["context"].(string); strings.TrimSpace(contextText) != "" {
						taskText += "\n\n## Context from delegator\n" + strings.TrimSpace(contextText)
					}
					if taskLinked != nil && session.OrganizationID != "" {
						org, _ := s.organizationStore.GetOrganization(ctx, session.OrganizationID)
						if org != nil {
							childTask, createErr := s.createDelegationTask(ctx, org, taskLinked, targetAgentID, taskText, 1)
							if createErr != nil {
								result = fmt.Sprintf("Error creating delegation task: %v", createErr)
							} else {
								// Run delegation synchronously so the chat agent gets the result.
								delegErr := s.runOrgDelegation(ctx, org, childTask, targetAgentID, 1)
								if delegErr != nil {
									result = fmt.Sprintf("Delegation failed: %v", delegErr)
								} else {
									// Re-fetch the completed child task to get its result.
									completed, _ := s.taskStore.GetTask(ctx, childTask.ID)
									if completed != nil && completed.Result != "" {
										result = completed.Result
									} else {
										result = "Delegation completed but no result was returned."
									}
								}
							}
						} else {
							result = "Error: organization not found for delegation"
						}
					} else {
						result = "Error: delegation requires a task-linked session with an organization"
					}
				default:
					result, callErr = workflow.ExecuteJSHandlerWithOptions(hi.handler, tc.Arguments, workflow.JSHandlerOptions{
						Context:   ctx,
						VarLookup: varLookup,
					})
				}
			} else {
				callErr = fmt.Errorf("no handler for tool %q", tc.Name)
			}

			if callErr != nil {
				slog.Error("agentic loop: tool call failed", "tool", tc.Name, "error", callErr)
				result = fmt.Sprintf("Error: %v", callErr)
			} else {
				// Truncate for logging.
				logResult := result
				if len(logResult) > 500 {
					logResult = logResult[:500] + "..."
				}
				slog.Debug("agentic loop: tool call result", "tool", tc.Name, "result_length", len(result), "result", logResult)
			}
			toolMetadata := agentRunToolMetadata(tc.Name, result)

			onEvent(AgenticEvent{Type: "tool_result", ToolName: tc.Name, ToolID: tc.ID, Result: result})

			// Apply governor truncation before the result enters the
			// LLM message history. The full payload is preserved on
			// disk under the workspace root (when configured); the LLM
			// sees a marker pointing at the file.
			result, block := agentloop.ToolResult(resultGovernor, loopRunID, tc, result)

			// Observation: tool call, parented to this iteration's
			// generation. Captures the input arguments and the
			// (post-truncation) output that entered the LLM history.
			ctx = turnCtx
			if recordObservation != nil {
				toolObs := agentloop.NewToolObservation(agentloop.ToolObservationParams{
					Context: observationContext, ParentObservationID: genObsID,
					Tool: tc, Output: result, LatencyMs: time.Since(toolStarted).Milliseconds(),
					Iteration: iteration, Err: callErr, Metadata: toolMetadata, Started: toolStarted,
				})
				toolObs.ID = toolObsID
				recordObservation(ctx, toolObs)
			}

			toolResults = append(toolResults, block)
		}
		ctx = turnCtx

		// Persist tool results and continue loop.
		s.persistToolResults(ctx, sessionID, toolResults)
		if len(waitingClient) > 0 {
			// The turn pauses: results of the calls that ran are stored, and
			// the caller answers the client calls with the next request.
			onEvent(AgenticEvent{Type: "waiting"})
			return nil
		}
		llmMessages = append(llmMessages, service.Message{
			Role:    "user",
			Content: toolResults,
		})
	}

	// Persist interruption notices too, so the post-stream history reload cannot
	// replace the visible response with a transcript containing only tool calls.
	stoppedContent := "[Run stopped] The agent reached its step limit before producing a final reply. The completed tool activity is saved; continue the conversation to request a summary."
	onEvent(AgenticEvent{Type: "content", Content: stoppedContent, Final: true})
	if err := s.persistAssistantMessage(ctx, sessionID, stoppedContent, nil); err != nil {
		return err
	}
	onEvent(AgenticEvent{Type: "done"})
	return nil
}

// sendChatMessageRequest is the request body for SendChatMessageAPI.
type sendChatMessageRequest struct {
	Content     string                   `json:"content"`
	Attachments []service.ChatAttachment `json:"attachments,omitempty"`
}

// SendChatMessageAPI handles POST /api/v1/chat/sessions/{id}/messages.
// It runs an agentic loop server-side and streams the response via SSE.
func (s *Server) SendChatMessageAPI(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-AT-Stream-ID") != "" {
		if existing, status, msg := s.chatSessionForRequest(r, r.PathValue("id")); existing == nil {
			httpResponse(w, msg, status)
			return
		}
		s.startChatStream(w, r, s.SendChatMessageAPI)
		return
	}
	if s.chatSessionStore == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return
	}

	sessionID := r.PathValue("id")
	if sessionID == "" {
		httpResponse(w, "session id is required", http.StatusBadRequest)
		return
	}

	var req sendChatMessageRequest
	if !decodeChatMessage(w, r, &req) {
		return
	}

	// Ownership is checked before the stream commits: after the SSE headers
	// are flushed only an in-band error event can be reported.
	if existing, status, msg := s.chatSessionForRequest(r, sessionID); existing == nil {
		httpResponse(w, msg, status)
		return
	}

	// Set SSE headers.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		httpResponse(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	var writeMu sync.Mutex
	writeSSE := func(event string, data any) {
		jsonData, _ := json.Marshal(data)
		writeMu.Lock()
		defer writeMu.Unlock()
		if event != "" {
			_, _ = fmt.Fprintf(w, "event: %s\n", event)
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", jsonData)
		flusher.Flush()
	}

	// A subagent can keep the stream silent for minutes; reverse proxies and
	// browsers drop idle connections, which looked like a turn that never ends.
	heartbeatDone := make(chan struct{})
	defer close(heartbeatDone)
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatDone:
				return
			case <-r.Context().Done():
				return
			case <-ticker.C:
				writeMu.Lock()
				_, _ = fmt.Fprint(w, ": ping\n\n")
				flusher.Flush()
				writeMu.Unlock()
			}
		}
	}()

	onEvent := func(ev AgenticEvent) {
		switch ev.Type {
		case "error":
			writeSSE("error", map[string]string{"error": ev.Error})
		case "content":
			writeSSE("", map[string]any{"type": "content", "content": ev.Content})
		case "tool_call":
			writeSSE("", map[string]any{"type": "tool_call", "tool_name": ev.ToolName, "tool_id": ev.ToolID})
		case "tool_progress":
			writeSSE("", map[string]any{"type": "tool_progress", "tool_name": ev.ToolName, "tool_id": ev.ToolID, "content": ev.Content})
		case "tool_result":
			writeSSE("", map[string]any{"type": "tool_result", "tool_name": ev.ToolName, "tool_id": ev.ToolID, "result": ev.Result})
		case "tool_confirm":
			writeSSE("", map[string]any{"type": "tool_confirm", "tool_name": ev.ToolName, "tool_id": ev.ToolID, "arguments": ev.Arguments})
		case "done":
			writeSSE("", map[string]any{"type": "done"})
		}
	}

	// A person is watching this turn: MCP servers may ask them for input.
	loopCtx := s.contextWithElicitation(r.Context(), "session:"+sessionID)
	if err := s.runAgenticLoopMessage(loopCtx, sessionID, service.ChatMessageData{Content: req.Content, Attachments: req.Attachments}, onEvent); err != nil {
		slog.Error("send message: agentic loop failed", "session_id", sessionID, "error", err)
		writeSSE("error", map[string]string{"error": err.Error()})
	}
}

// ─── Tool Confirmation ───

// confirmToolCallRequest is the request body for ConfirmToolCallAPI.
type confirmToolCallRequest struct {
	ToolID   string `json:"tool_id"`
	Approved bool   `json:"approved"`
}

// ConfirmToolCallAPI handles POST /api/v1/chat/sessions/{id}/confirm.
// It receives the user's approval or rejection for a pending tool call.
func (s *Server) ConfirmToolCallAPI(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		httpResponse(w, "session id is required", http.StatusBadRequest)
		return
	}

	// Only the session's owner (or an administrator) may answer a pending
	// tool confirmation — otherwise any admitted account could approve
	// another account's dangerous tool call by guessing IDs.
	if s.chatSessionStore != nil {
		if existing, status, msg := s.chatSessionForRequest(r, sessionID); existing == nil {
			httpResponse(w, msg, status)
			return
		}
	}

	var req confirmToolCallRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	if req.ToolID == "" {
		httpResponse(w, "tool_id is required", http.StatusBadRequest)
		return
	}

	confirmKey := sessionID + ":" + req.ToolID
	chVal, ok := s.pendingConfirmations.LoadAndDelete(confirmKey)
	if !ok {
		httpResponse(w, "no pending confirmation for this tool call", http.StatusNotFound)
		return
	}

	ch, ok := chVal.(chan confirmationResult)
	if !ok {
		httpResponse(w, "internal error: invalid confirmation channel", http.StatusInternalServerError)
		return
	}

	ch <- confirmationResult{approved: req.Approved}

	httpResponseJSON(w, map[string]string{"status": "ok"}, http.StatusOK)
}

// ─── Helpers ───

func (s *Server) persistAssistantMessage(ctx context.Context, sessionID, content string, toolCalls []service.ToolCall) error {
	if _, transient := subagentRuntimeFromContext(ctx); transient {
		return nil
	}
	if s.chatSessionStore == nil {
		return fmt.Errorf("chat session store unavailable")
	}

	msg := service.ChatMessage{
		SessionID: sessionID,
		Role:      "assistant",
		Data: service.ChatMessageData{
			Content: content,
		},
	}
	if len(toolCalls) > 0 {
		msg.Data.ToolCalls = toolCalls
	}

	if _, err := s.chatSessionStore.CreateChatMessage(ctx, msg); err != nil {
		slog.Error("persist assistant message failed", "error", err)
		return fmt.Errorf("persist assistant message: %w", err)
	}
	return nil
}

func (s *Server) persistToolResults(ctx context.Context, sessionID string, results []service.ContentBlock) {
	if _, transient := subagentRuntimeFromContext(ctx); transient {
		return
	}
	if s.chatSessionStore == nil {
		return
	}

	var msgs []service.ChatMessage
	for _, r := range results {
		// The chat transcript is text, so a structured tool result is flattened
		// here. The structure still reaches the provider — this is the persisted
		// rendering, not the payload.
		content := r.ContentText()
		// Sanitize: remove non-UTF8 bytes that break PostgreSQL
		if !utf8.ValidString(content) {
			content = strings.ToValidUTF8(content, "")
		}
		// Truncate very large tool results (e.g., binary file dumps) to prevent DB bloat
		if original := len(content); original > 50000 {
			content = content[:50000] + "\n... [truncated, " + fmt.Sprintf("%d", original) + " bytes total]"
		}
		msgs = append(msgs, service.ChatMessage{
			SessionID: sessionID,
			Role:      "tool",
			Data: service.ChatMessageData{
				Content:    content,
				ToolCallID: r.ToolUseID,
			},
		})
	}

	if len(msgs) > 0 {
		if err := s.chatSessionStore.CreateChatMessages(ctx, msgs); err != nil {
			slog.Error("persist tool results failed", "error", err)
		}
	}
}

// agentSetupError reports an agent that cannot run as configured (no or an
// unknown provider). Its message names the fix and no internals, so surfaces
// that hide raw errors (channels) may show it.
type agentSetupError struct{ msg string }

func (e agentSetupError) Error() string { return e.msg }
