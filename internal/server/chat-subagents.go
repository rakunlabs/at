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

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// Chats subagents (OpenCode's `subagent` tool). A Chats turn starts a child
// with POST /chats/subagents: the child is an ordinary transient agentic loop
// on the server, recorded step by step in chat_subagent_events so the reader
// can open it and watch, and so it survives a reload. The parent turn either
// waits for it (foreground) or keeps going and is told when it finishes
// (background); a turn never ends with an unreported child.
//
// The child is either the built-in `general` agent — the conversation's own
// model, skills, MCP sets and server tools, without the ability to start more
// subagents — or a workspace agent the caller may run.

const (
	chatSubagentGeneral = "general"
	// chatSubagentMaxWait bounds one status long-poll.
	chatSubagentMaxWait = 25 * time.Second
	// chatSubagentHeartbeat renews a running row and polls for Stop.
	chatSubagentHeartbeat = 5 * time.Second
	// chatSubagentMaxTimeout bounds an explicit timeout_seconds; 0 (the
	// default) means no time limit: Stop, the step budget and server
	// shutdown still end a run.
	chatSubagentMaxTimeout = 7 * 24 * time.Hour
	// chatSubagentPromptMax bounds the task text.
	chatSubagentPromptMax = 64 << 10
)

const chatSubagentGeneralPrompt = "You are a subagent started by another assistant to do one task. Work through it with the tools you have, then reply with a complete, self-contained report of what you found or did: the assistant that started you sees only your final reply, not your tool calls. Do not ask questions; if something is ambiguous, choose the most reasonable interpretation and say so in your report."

// chatSubagentRequest starts a child. Setup describes the parent
// conversation, from which the general agent is built.
type chatSubagentRequest struct {
	Agent          string            `json:"agent"`
	Description    string            `json:"description"`
	Prompt         string            `json:"prompt"`
	SessionID      string            `json:"session_id,omitempty"`
	ConversationID string            `json:"conversation_id,omitempty"`
	TraceID        string            `json:"trace_id,omitempty"`
	Model          string            `json:"model,omitempty"`
	Setup          chatSubagentSetup `json:"setup"`
	// TimeoutSeconds, set by the calling model, stops the child after that
	// long; 0 = no time limit.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// MaxSteps overrides the child's model/tool step budget (clamped to the
	// platform ceiling); 0 = the agent's own (general: the chat's).
	MaxSteps int `json:"max_steps,omitempty"`
}

type chatSubagentSetup struct {
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	MCPSets         []string `json:"mcp_sets,omitempty"`
	Skills          []string `json:"skills,omitempty"`
	BuiltinTools    []string `json:"builtin_tools,omitempty"`
	MCPCodeMode     *bool    `json:"mcp_code_mode,omitempty"`
	MaxIterations   int      `json:"max_iterations,omitempty"`
}

// liveChatSubagent is a child running on this replica.
type liveChatSubagent struct {
	cancel  context.CancelFunc
	owner   string
	updated chan struct{} // closed and replaced on every change
	mu      sync.Mutex
}

func (l *liveChatSubagent) notify() {
	l.mu.Lock()
	close(l.updated)
	l.updated = make(chan struct{})
	l.mu.Unlock()
}

func (l *liveChatSubagent) changed() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.updated
}

func (s *Server) chatSubagentStore() (service.ChatSubagentStorer, bool) {
	store, ok := s.store.(service.ChatSubagentStorer)
	return store, ok
}

func chatSubagentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrChatSubagentNotFound):
		nativeError(w, http.StatusNotFound, "subagent run not found")
	default:
		slog.Warn("chats subagent request failed", "error", err)
		nativeError(w, http.StatusServiceUnavailable, "subagent storage unavailable")
	}
}

// chatSubagentScope returns the caller's owner and workspace.
func (s *Server) chatSubagentScope(w http.ResponseWriter, r *http.Request) (service.ChatSubagentStorer, string, string, bool) {
	_, owner := s.playgroundAccess(w, r)
	if owner == "" {
		return nil, "", "", false
	}
	store, ok := s.chatSubagentStore()
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "subagents are unavailable")
		return nil, "", "", false
	}
	principal, _ := service.AccessPrincipalFromContext(r.Context())
	return store, owner, principal.WorkspaceID, true
}

// ChatSubagentAgentsAPI handles GET /api/v1/chats/subagents/agents: what the
// model may launch (general plus the workspace agents the caller may run).
func (s *Server) ChatSubagentAgentsAPI(w http.ResponseWriter, r *http.Request) {
	if _, _, _, ok := s.chatSubagentScope(w, r); !ok {
		return
	}
	ctx, err := s.bindRuntimePrincipal(r.Context(), "chat")
	if err != nil {
		nativeError(w, http.StatusForbidden, "runtime identity unavailable")
		return
	}
	httpResponseJSON(w, map[string]any{"agents": s.chatSubagentAgents(ctx)}, http.StatusOK)
}

type chatSubagentAgentEntry struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// chatSubagentAgents is what the model may launch: general plus the
// workspace agents the bound caller may run.
func (s *Server) chatSubagentAgents(ctx context.Context) []chatSubagentAgentEntry {
	out := []chatSubagentAgentEntry{{Name: chatSubagentGeneral, Description: "General-purpose agent for research and multi-step tasks. Uses this chat's model, skills, MCP sets and server tools in a fresh context."}}
	if s.agentStore != nil {
		list, err := s.agentStore.ListAgents(ctx, nil)
		if err == nil && list != nil {
			for _, agent := range list.Data {
				if strings.EqualFold(agent.Name, chatSubagentGeneral) || agent.Config.Provider == "" || len(agent.Config.ConfirmationRequiredTools) > 0 {
					continue
				}
				if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: agent.ID}) != nil {
					continue
				}
				out = append(out, chatSubagentAgentEntry{ID: agent.ID, Name: agent.Name, Description: agent.Config.Description})
			}
		}
	}
	if len(out) > 51 {
		out = out[:51]
	}
	return out
}

// waitChatSubagent waits until a run is final and returns it. A run on this
// replica wakes the wait at once; one elsewhere is polled.
func (s *Server) waitChatSubagent(ctx context.Context, store service.ChatSubagentStorer, owner, workspaceID, id string, onChange func(*service.ChatSubagentRun)) (*service.ChatSubagentRun, error) {
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	for {
		// Read the live handle before the row, so a change between the two
		// still wakes the select below.
		var changed <-chan struct{}
		if value, ok := s.chatSubagentsLive.Load(id); ok {
			changed = value.(*liveChatSubagent).changed()
		}
		run, err := store.GetChatSubagentRun(ctx, owner, workspaceID, id)
		if err != nil {
			return nil, err
		}
		if onChange != nil {
			onChange(run)
		}
		if service.ChatSubagentTerminal(run.Status) {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		case <-poll.C:
		}
	}
}

// stopChatSubagent requests a stop from any replica and cancels a local run.
func (s *Server) stopChatSubagent(ctx context.Context, store service.ChatSubagentStorer, owner, workspaceID, id string) {
	if err := store.RequestChatSubagentCancel(ctx, owner, workspaceID, id); err != nil {
		slog.Warn("chats subagent: stop not recorded", "run", id, "error", err)
	}
	if value, ok := s.chatSubagentsLive.Load(id); ok {
		value.(*liveChatSubagent).cancel()
	}
}

// ChatSubagentStartAPI handles POST /api/v1/chats/subagents.
func (s *Server) ChatSubagentStartAPI(w http.ResponseWriter, r *http.Request) {
	store, owner, workspaceID, ok := s.chatSubagentScope(w, r)
	if !ok {
		return
	}
	var req chatSubagentRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&req); err != nil {
		nativeError(w, http.StatusBadRequest, "invalid subagent request")
		return
	}
	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.Prompt == "" {
		nativeError(w, http.StatusBadRequest, "prompt is required")
		return
	}
	if len(req.Prompt) > chatSubagentPromptMax {
		nativeError(w, http.StatusRequestEntityTooLarge, "prompt is too long")
		return
	}
	if len(req.TraceID) > 128 || len(req.SessionID) > 128 || len(req.ConversationID) > 128 {
		nativeError(w, http.StatusBadRequest, "identifier too long")
		return
	}
	ctx, err := s.bindRuntimePrincipal(withUserUsage(r.Context(), "chats"), "chat")
	if err != nil {
		nativeError(w, http.StatusForbidden, "runtime identity unavailable")
		return
	}
	if err := s.persistRuntimeRun(ctx); err != nil {
		nativeError(w, http.StatusForbidden, "execution is not allowed in this workspace")
		return
	}
	run, err := s.startChatSubagent(ctx, store, owner, workspaceID, req)
	if err != nil {
		var refusal chatSubagentRefusal
		if errors.As(err, &refusal) {
			nativeError(w, http.StatusBadRequest, refusal.Error())
			return
		}
		if errors.Is(err, service.ErrChatSubagentNotFound) {
			nativeError(w, http.StatusBadRequest, "session_id does not name a subagent run of yours")
			return
		}
		if errors.Is(err, service.ErrExecutionDenied) || errors.Is(err, service.ErrAccessDenied) {
			nativeError(w, http.StatusForbidden, err.Error())
			return
		}
		chatSubagentError(w, err)
		return
	}
	httpResponseJSON(w, run, http.StatusOK)
}

type chatSubagentRefusal struct{ message string }

func (e chatSubagentRefusal) Error() string { return e.message }

// chatSubagentAgent resolves the child's agent. The general agent is built
// from the parent's setup; its provider and every attachment pass the same
// admission as a stored agent's when the loop starts.
func (s *Server) chatSubagentAgent(ctx context.Context, req chatSubagentRequest) (*service.Agent, error) {
	name := strings.TrimSpace(req.Agent)
	if name == "" || strings.EqualFold(name, chatSubagentGeneral) {
		providerKey, model, found := strings.Cut(strings.TrimSpace(req.Model), "/")
		if !found || providerKey == "" || model == "" {
			return nil, chatSubagentRefusal{"choose a model for this chat first"}
		}
		if err := service.ValidateReasoningEffort(req.Setup.ReasoningEffort); err != nil {
			return nil, chatSubagentRefusal{err.Error()}
		}
		skills := make([]service.SkillRef, 0, len(req.Setup.Skills))
		for _, skill := range limitStrings(req.Setup.Skills, 64) {
			skills = append(skills, service.SkillRef{ID: skill})
		}
		builtins := slices.DeleteFunc(limitStrings(req.Setup.BuiltinTools, 256), func(name string) bool {
			// The general agent cannot start subagents (OpenCode's rule) or
			// use the page's todo list and question prompt.
			return name == "agent_run" || name == "agent_run_status" || name == "agent_run_cancel" || name == "todo_write" || name == "todo_read"
		})
		return &service.Agent{
			ID:   "",
			Name: chatSubagentGeneral,
			Config: service.AgentConfig{
				Provider: providerKey, Model: model, ReasoningEffort: req.Setup.ReasoningEffort,
				SystemPrompt: chatSubagentGeneralPrompt, Skills: skills, MCPSets: limitStrings(req.Setup.MCPSets, 64),
				MCPCodeMode: service.ChatMCPCodeModeEnabled(req.Setup.MCPCodeMode), BuiltinTools: builtins,
				MaxIterations: service.ChatSubagentMaxIterations(req.Setup.MaxIterations),
			},
		}, nil
	}
	if s.agentStore == nil {
		return nil, chatSubagentRefusal{"agents are not configured"}
	}
	agent, err := s.resolveSubagent(ctx, name)
	if err != nil {
		return nil, chatSubagentRefusal{fmt.Sprintf("%v; available: general or a workspace agent", err)}
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: agent.ID}); err != nil {
		return nil, err
	}
	if len(agent.Config.ConfirmationRequiredTools) > 0 {
		return nil, chatSubagentRefusal{fmt.Sprintf("agent %q requires interactive tool confirmation, which subagents cannot relay", agent.Name)}
	}
	return agent, nil
}

func limitStrings(values []string, n int) []string {
	out := make([]string, 0, min(len(values), n))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" && len(value) <= 256 && !slices.Contains(out, value) {
			out = append(out, value)
		}
		if len(out) == n {
			break
		}
	}
	return out
}

func (s *Server) startChatSubagent(ctx context.Context, store service.ChatSubagentStorer, owner, workspaceID string, req chatSubagentRequest) (*service.ChatSubagentRun, error) {
	var history []service.Message
	var continues *service.ChatSubagentRun
	if req.SessionID != "" {
		previous, err := store.GetChatSubagentRun(ctx, owner, workspaceID, req.SessionID)
		if err != nil {
			return nil, err
		}
		if !service.ChatSubagentTerminal(previous.Status) {
			return nil, chatSubagentRefusal{fmt.Sprintf("subagent %s is still running; wait for it before continuing it", previous.ID)}
		}
		if len(previous.History) > 0 {
			if err := json.Unmarshal(previous.History, &history); err != nil {
				return nil, fmt.Errorf("decode subagent history: %w", err)
			}
		}
		continues = previous
		if strings.TrimSpace(req.Agent) == "" {
			req.Agent = previous.AgentName
			if previous.AgentID != "" {
				req.Agent = previous.AgentID
			}
		}
	}
	agent, err := s.chatSubagentAgent(ctx, req)
	if err != nil {
		return nil, err
	}
	if continues != nil && continues.AgentID != agent.ID {
		return nil, chatSubagentRefusal{fmt.Sprintf("subagent %s belongs to another agent", continues.ID)}
	}
	if req.TimeoutSeconds < 0 || time.Duration(req.TimeoutSeconds)*time.Second > chatSubagentMaxTimeout {
		return nil, chatSubagentRefusal{fmt.Sprintf("timeout_seconds must be between 0 (no limit) and %d", int(chatSubagentMaxTimeout.Seconds()))}
	}
	if req.MaxSteps < 0 {
		return nil, chatSubagentRefusal{"max_steps must not be negative"}
	}
	if req.MaxSteps > 0 {
		// A copy: the stored agent is not changed. Its admission was
		// checked above, so the loop runs the copy as given.
		copied := *agent
		copied.Config.MaxIterations = req.MaxSteps
		agent = &copied
	}
	// The same installation setting as background agent_run
	// (Settings → Execution).
	maxLive := service.DefaultMaxBackgroundSubagentsPerOwner
	if s.agentRuntimeSettingsStore != nil {
		if settings, err := s.agentRuntimeSettingsStore.GetAgentRuntimeSettings(ctx); err == nil && settings != nil {
			maxLive = settings.MaxBackgroundSubagentsPerOwner
		}
	}
	if s.liveChatSubagents(owner) >= maxLive {
		return nil, chatSubagentRefusal{fmt.Sprintf("at most %d subagents may run at once (Settings → Execution); wait for one to finish", maxLive)}
	}

	description := strings.TrimSpace(req.Description)
	if description == "" {
		description = service.ClipChatSubagentText(strings.Join(strings.Fields(req.Prompt), " "), 60)
	}
	model := agent.Config.Provider + "/" + agent.Config.Model
	record := service.ChatSubagentRun{
		ID: "sub_" + ulid.Make().String(), WorkspaceID: workspaceID, OwnerUserID: owner, ConversationID: req.ConversationID,
		AgentID: agent.ID, AgentName: agent.Name, Description: service.ClipChatSubagentText(description, 200),
		Task: service.ClipChatSubagentText(req.Prompt, chatSubagentPromptMax), Model: model,
		TraceID: ulid.Make().String(), ParentTraceID: req.TraceID,
	}
	if continues != nil {
		record.ContinuesRunID = continues.ID
	}
	created, err := store.CreateChatSubagentRun(ctx, record)
	if err != nil {
		return nil, err
	}

	// The child outlives the request: detached from its cancellation, bound
	// to server shutdown, the reader's Stop and, when the caller set one, a
	// timeout.
	timeout := time.Duration(req.TimeoutSeconds) * time.Second
	var runCtx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), timeout)
	} else {
		runCtx, cancel = context.WithCancel(context.WithoutCancel(ctx))
	}
	var stopServer func() bool
	if s.ctx != nil {
		stopServer = context.AfterFunc(s.ctx, cancel)
	}
	live := &liveChatSubagent{cancel: cancel, owner: owner, updated: make(chan struct{})}
	s.chatSubagentsLive.Store(created.ID, live)

	go func() {
		defer func() {
			cancel()
			if stopServer != nil {
				stopServer()
			}
			s.chatSubagentsLive.Delete(created.ID)
			live.notify()
		}()
		s.runChatSubagent(runCtx, store, live, created, agent, req.MaxSteps > 0, req.Prompt, history, timeout)
	}()
	return created, nil
}

func (s *Server) liveChatSubagents(owner string) int {
	n := 0
	s.chatSubagentsLive.Range(func(_, value any) bool {
		if live, ok := value.(*liveChatSubagent); ok && live.owner == owner {
			n++
		}
		return true
	})
	return n
}

// runChatSubagent executes one child and records its steps and outcome.
func (s *Server) runChatSubagent(ctx context.Context, store service.ChatSubagentStorer, live *liveChatSubagent, run *service.ChatSubagentRun, agent *service.Agent, adjusted bool, prompt string, history []service.Message, timeout time.Duration) {
	bg := context.WithoutCancel(ctx)
	running := service.ChatSubagentRunning
	if err := store.UpdateChatSubagentRun(bg, run.OwnerUserID, run.WorkspaceID, run.ID, service.ChatSubagentUpdate{Status: &running, Started: true}); err != nil {
		slog.Warn("chats subagent: start not recorded", "run", run.ID, "error", err)
	}
	live.notify()

	// Stop requests can arrive on any replica; the heartbeat sees them.
	var cancelled bool
	var cancelMu sync.Mutex
	heartbeatDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(chatSubagentHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatDone:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if stop, err := store.HeartbeatChatSubagentRun(bg, run.ID); err == nil && stop {
					cancelMu.Lock()
					cancelled = true
					cancelMu.Unlock()
					live.cancel()
					return
				}
			}
		}
	}()

	record := func(kind, activity string, data map[string]any) {
		if _, err := store.AppendChatSubagentEvent(bg, run.ID, kind, activity, data); err != nil {
			slog.Warn("chats subagent: step not recorded", "run", run.ID, "error", err)
		}
		live.notify()
	}

	task := prompt
	loopCtx := ctx
	workDir, workRel, err := chatRunWorkDir(ctx)
	var collect func(context.Context) chatArtifactCollection
	if err == nil {
		loopCtx, task = withChatRunWorkDir(loopCtx, task, workDir, workRel)
		collect = func(ctx context.Context) chatArtifactCollection { return s.collectChatArtifacts(ctx, workDir) }
	}
	loopCtx = contextWithChatMediaRefs(loopCtx)
	// Everything spent under this run counts as its spending.
	loopCtx = contextWithUsageMeter(loopCtx, func(ctx context.Context, usage service.Usage, costCents float64, priced bool) {
		spent := service.ChatSubagentUsage{ModelCalls: 1, InputTokens: int64(usage.TotalInputTokens()), OutputTokens: int64(usage.CompletionTokens), CostCents: costCents}
		if !priced {
			spent.UnpricedCalls, spent.CostCents = 1, 0
		}
		if err := store.AddChatSubagentUsage(ctx, run.ID, spent); err != nil {
			slog.Warn("chats subagent: spending not recorded", "run", run.ID, "error", err)
		}
	})

	var final, runError string
	var saved []service.Message
	sessionID := "subagent_" + run.ID
	runtime := subagentRuntimeContext{
		Depth:         1,
		TraceID:       run.TraceID,
		ParentTraceID: run.ParentTraceID,
		Session: service.ChatSession{
			ID: sessionID, WorkspaceID: run.WorkspaceID, OwnerUserID: run.OwnerUserID, AgentID: agent.ID, Name: "Subagent: " + agent.Name,
		},
		History: history,
		Save:    func(messages []service.Message) { saved = messages },
	}
	if adjusted {
		// A stored agent with a caller-set step budget runs as the copy.
		runtime.Agent = agent
	}
	if agent.ID == "" {
		runtime.Agent = agent
		// The general agent cannot start more subagents.
		runtime.Depth = maxSubagentDepth
		// It runs on the chat's model, resolved the way a Chats completion
		// resolves it (workspace catalog, grants, disabled state, budgets).
		runtime.Provider = func(ctx context.Context, key, model string) (ProviderInfo, error) {
			return s.chatProviderInfo(ctx, key, model)
		}
	}
	childCtx := contextWithChatTraceID(contextWithSubagentRuntime(loopCtx, runtime), run.TraceID)
	loopErr := s.RunAgenticLoop(childCtx, sessionID, task, func(event AgenticEvent) {
		switch event.Type {
		case "content":
			if event.Final {
				final = event.Content
			}
			if strings.TrimSpace(event.Content) != "" {
				record("text", "writing", map[string]any{"text": service.ClipChatSubagentText(event.Content, service.ChatSubagentEventMaxBytes), "final": event.Final})
			}
		case "tool_call":
			data := map[string]any{"id": event.ToolID, "name": event.ToolName}
			if event.Arguments != "" {
				data["arguments"] = service.ClipChatSubagentText(event.Arguments, service.ChatSubagentEventMaxBytes)
			}
			record("tool_call", chatSubagentActivity(event.ToolName, event.Arguments), data)
		case "tool_result":
			record("tool_result", "", map[string]any{"id": event.ToolID, "name": event.ToolName, "result": service.ClipChatSubagentText(event.Result, service.ChatSubagentEventMaxBytes)})
		case "tool_progress":
			if event.Content != "" {
				record("progress", "", map[string]any{"id": event.ToolID, "text": service.ClipChatSubagentText(event.Content, 2000)})
			}
		case "error":
			runError = event.Error
			record("error", "error", map[string]any{"error": service.ClipChatSubagentText(event.Error, 4000)})
		}
	})
	close(heartbeatDone)

	var collected chatArtifactCollection
	if collect != nil {
		collected = collect(bg)
	}
	update := service.ChatSubagentUpdate{Completed: true}
	cancelMu.Lock()
	wasCancelled := cancelled
	cancelMu.Unlock()
	status := service.ChatSubagentCompleted
	switch {
	case wasCancelled || errors.Is(ctx.Err(), context.Canceled):
		status = service.ChatSubagentCancelled
		message := "Stopped before it finished."
		update.Error = &message
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		status = service.ChatSubagentFailed
		message := fmt.Sprintf("Stopped after its %s timeout.", timeout)
		update.Error = &message
	case loopErr != nil:
		status = service.ChatSubagentFailed
		message := loopErr.Error()
		update.Error = &message
	case runError != "":
		status = service.ChatSubagentFailed
		update.Error = &runError
	case strings.TrimSpace(final) == "":
		status = service.ChatSubagentFailed
		message := "The subagent finished without a final reply."
		update.Error = &message
	}
	result := collected.rewriteText(final)
	update.Status, update.Result = &status, &result
	if len(collected.Artifacts) > 0 {
		if encoded, err := json.Marshal(collected.Artifacts); err == nil {
			update.Artifacts = encoded
		}
	}
	if collected.Note != "" {
		update.ArtifactsNote = &collected.Note
	}
	if saved != nil {
		if encoded, err := json.Marshal(saved); err == nil && len(encoded) <= 4<<20 {
			update.History = encoded
		}
	}
	if err := store.UpdateChatSubagentRun(bg, run.OwnerUserID, run.WorkspaceID, run.ID, update); err != nil {
		slog.Warn("chats subagent: outcome not recorded", "run", run.ID, "error", err)
	}
}

// ChatSubagentListAPI handles GET /api/v1/chats/subagents?conversation_id=
// or ?ids=a,b (runs of an unsaved chat).
func (s *Server) ChatSubagentListAPI(w http.ResponseWriter, r *http.Request) {
	store, owner, workspaceID, ok := s.chatSubagentScope(w, r)
	if !ok {
		return
	}
	var ids []string
	if raw := r.URL.Query().Get("ids"); raw != "" {
		ids = limitStrings(strings.Split(raw, ","), 200)
	}
	runs, err := store.ListChatSubagentRuns(r.Context(), owner, workspaceID, r.URL.Query().Get("conversation_id"), ids)
	if err != nil {
		chatSubagentError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"runs": runs}, http.StatusOK)
}

// ChatSubagentGetAPI handles GET /api/v1/chats/subagents/{id}?wait=&after=.
// With wait it long-polls until the run changes (a new step or a new status)
// past `after` steps, or until it is terminal.
func (s *Server) ChatSubagentGetAPI(w http.ResponseWriter, r *http.Request) {
	store, owner, workspaceID, ok := s.chatSubagentScope(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	run, err := store.GetChatSubagentRun(r.Context(), owner, workspaceID, id)
	if err != nil {
		chatSubagentError(w, err)
		return
	}
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	waitTerminal := r.URL.Query().Get("until") == "done"
	if seconds, _ := time.ParseDuration(r.URL.Query().Get("wait") + "s"); seconds > 0 && !service.ChatSubagentTerminal(run.Status) && (waitTerminal || run.EventCount <= after) {
		if seconds > chatSubagentMaxWait {
			seconds = chatSubagentMaxWait
		}
		deadline := time.NewTimer(seconds)
		defer deadline.Stop()
		poll := time.NewTicker(2 * time.Second)
		defer poll.Stop()
	wait:
		for {
			var changed <-chan struct{}
			if value, ok := s.chatSubagentsLive.Load(id); ok {
				changed = value.(*liveChatSubagent).changed()
			}
			select {
			case <-r.Context().Done():
				return
			case <-deadline.C:
				break wait
			case <-changed:
			case <-poll.C: // a run on another replica
			}
			run, err = store.GetChatSubagentRun(r.Context(), owner, workspaceID, id)
			if err != nil {
				chatSubagentError(w, err)
				return
			}
			if service.ChatSubagentTerminal(run.Status) || (!waitTerminal && run.EventCount > after) {
				break
			}
		}
	}
	events, err := store.ListChatSubagentEvents(r.Context(), owner, workspaceID, id, after, 500)
	if err != nil {
		chatSubagentError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"run": run, "events": events}, http.StatusOK)
}

// ChatSubagentCancelAPI handles DELETE /api/v1/chats/subagents/{id}.
func (s *Server) ChatSubagentCancelAPI(w http.ResponseWriter, r *http.Request) {
	store, owner, workspaceID, ok := s.chatSubagentScope(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := store.RequestChatSubagentCancel(r.Context(), owner, workspaceID, id); err != nil {
		chatSubagentError(w, err)
		return
	}
	if value, ok := s.chatSubagentsLive.Load(id); ok {
		value.(*liveChatSubagent).cancel()
	}
	w.WriteHeader(http.StatusNoContent)
}

// ChatSubagentReportedAPI handles POST /api/v1/chats/subagents/reported
// ({ids}): the parent conversation has received these runs' reports.
func (s *Server) ChatSubagentReportedAPI(w http.ResponseWriter, r *http.Request) {
	store, owner, workspaceID, ok := s.chatSubagentScope(w, r)
	if !ok {
		return
	}
	var req struct {
		IDs            []string `json:"ids"`
		ConversationID string   `json:"conversation_id,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		nativeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	ids := limitStrings(req.IDs, 200)
	if err := store.MarkChatSubagentRunsReported(r.Context(), owner, workspaceID, ids); err != nil {
		chatSubagentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ChatSubagentClaimAPI handles POST /api/v1/chats/subagents/claim
// ({conversation_id} or {ids}): marks the finished, unreported runs reported
// and returns them, so a report reaches the conversation exactly once
// whichever page or run asks first.
func (s *Server) ChatSubagentClaimAPI(w http.ResponseWriter, r *http.Request) {
	store, owner, workspaceID, ok := s.chatSubagentScope(w, r)
	if !ok {
		return
	}
	var req struct {
		IDs            []string `json:"ids"`
		ConversationID string   `json:"conversation_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || len(req.ConversationID) > 128 {
		nativeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	runs, err := store.ClaimChatSubagentReports(r.Context(), owner, workspaceID, req.ConversationID, limitStrings(req.IDs, 200))
	if err != nil {
		chatSubagentError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"runs": runs}, http.StatusOK)
}

// ChatSubagentLinkAPI handles POST /api/v1/chats/subagents/link
// ({conversation_id, ids}): runs started before the chat was saved.
func (s *Server) ChatSubagentLinkAPI(w http.ResponseWriter, r *http.Request) {
	store, owner, workspaceID, ok := s.chatSubagentScope(w, r)
	if !ok {
		return
	}
	var req struct {
		ConversationID string   `json:"conversation_id"`
		IDs            []string `json:"ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.ConversationID == "" {
		nativeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	if err := store.LinkChatSubagentRuns(r.Context(), owner, workspaceID, req.ConversationID, limitStrings(req.IDs, 200)); err != nil {
		if errors.Is(err, service.ErrPlaygroundNotFound) {
			playgroundError(w, err)
			return
		}
		chatSubagentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// startChatSubagentSweeper fails runs a stopped replica left running.
func (s *Server) startChatSubagentSweeper(ctx context.Context) {
	store, ok := s.chatSubagentStore()
	if !ok {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if n, err := store.FailStaleChatSubagentRuns(ctx, service.ChatSubagentStaleAfterSeconds); err != nil {
				if ctx.Err() == nil {
					slog.Warn("chats subagent sweep failed", "error", err)
				}
			} else if n > 0 {
				slog.Info("chats subagent sweep marked interrupted runs failed", "count", n)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// chatSubagentActivity is the one-line "what is it doing" of a tool call:
// the tool and its most telling argument.
func chatSubagentActivity(name, arguments string) string {
	var args map[string]any
	_ = json.Unmarshal([]byte(arguments), &args)
	for _, key := range []string{"path", "file_path", "command", "query", "url", "pattern", "name", "task", "prompt"} {
		if value, ok := args[key].(string); ok && strings.TrimSpace(value) != "" {
			return name + " " + strings.Join(strings.Fields(service.ClipChatSubagentText(value, 200)), " ")
		}
	}
	return name
}
