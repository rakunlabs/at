package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/gateway/wire"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/agentloop"
	"github.com/rakunlabs/at/internal/service/loopgov"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// Background runs answer a Chats conversation on the server, so the turn keeps
// going after the page is closed. The browser loop stays the default; a
// conversation opts in with config.background. Tools that live in the browser
// (local MCP servers, local providers, extensions) do not exist here and are
// never offered. Things that need the reader — the question prompt and
// Developer Space commands that need approval — end the run with the call
// left open in the transcript; the reader's answer starts the next run.

const (
	// chatRunToolTimeout bounds one tool call; agent-bound skills and
	// agent_run are whole agent loops and are bounded by the run instead.
	chatRunToolTimeout = 5 * time.Minute
	// chatRunResultMaxBytes keeps a stored tool result under the 1 MiB row cap.
	chatRunResultMaxBytes = 512 << 10
	chatRunLoadSkill      = "load_skill"
	chatRunStatus         = "agent_run_status"
	chatRunTodoWrite      = "todo_write"
	chatRunTodoRead       = "todo_read"
	chatRunQuestion       = "question"
	chatRunSubagent       = "subagent"
)

// chatRunSetup is the part of a conversation's opaque config a run reads.
type chatRunSetup struct {
	MCPSets         []string `json:"mcp_sets"`
	Skills          []string `json:"skills"`
	BuiltinTools    []string `json:"builtin_tools"`
	MCPCodeMode     *bool    `json:"mcp_code_mode"`
	FrontendTools   []string `json:"frontend_tools"`
	ReasoningEffort string   `json:"reasoning_effort"`
	// DeveloperTools offers the dev_* tools; DeveloperProject is the
	// conversation's project. DeveloperMode and DeveloperApprovals decide
	// which shell commands wait for the reader, as in the browser loop.
	DeveloperTools   bool     `json:"developer_tools"`
	DeveloperMCP     []string `json:"developer_mcp"`
	DeveloperProject string   `json:"developer_project"`
	// DeveloperSpace is the conversation's space; empty is the default one.
	DeveloperSpace string `json:"developer_space"`
	// DeveloperSpaces are further spaces the conversation attached.
	DeveloperSpaces    []string `json:"developer_spaces"`
	DeveloperMode      string   `json:"developer_mode"`
	DeveloperApprovals []string `json:"developer_approvals"`
	// MaxIterations is the conversation's step budget (same as the browser loop).
	MaxIterations int `json:"max_iterations"`
	// Goal keeps the run going until the model marks it done (chat-goal.go).
	Goal *chatGoal `json:"goal"`
}

func chatRunSetupFromConfig(config map[string]any) chatRunSetup {
	var setup chatRunSetup
	if raw, err := json.Marshal(config); err == nil {
		_ = json.Unmarshal(raw, &setup)
	}
	return setup
}

// ChatRunAPI handles POST /api/v1/chats/conversations/{id}/run. The caller has
// already saved the user message; the run answers the saved transcript.
func (s *Server) ChatRunAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	if _, ok := s.store.(service.PlaygroundRunStorer); !ok {
		nativeError(w, http.StatusServiceUnavailable, "background runs are unavailable")
		return
	}
	if _, err := store.GetPlaygroundConversation(r.Context(), owner, r.PathValue("id")); err != nil {
		playgroundError(w, err)
		return
	}
	// A foreground turn on another tab owns the conversation until it ends
	// or is taken over.
	if !s.chatPresenceGuard(w, r, owner) {
		return
	}
	// Runs are long and detached, and share the replica's replay capacity with
	// every other chat surface, so one account may not take all of it.
	principal, _ := service.AccessPrincipalFromContext(r.Context())
	if s.liveChatRuns(owner, principal.WorkspaceID) >= chatRunMaxPerOwner {
		nativeError(w, http.StatusTooManyRequests, fmt.Sprintf("at most %d background runs at a time; wait for one to finish or stop it", chatRunMaxPerOwner))
		return
	}
	if r.Header.Get("X-AT-Stream-ID") == "" {
		r.Header.Set("X-AT-Stream-ID", ulid.Make().String())
	}
	s.startReplayStream(w, r, s.runChatConversation, replayChatRun)
}

func (s *Server) runChatConversation(w http.ResponseWriter, r *http.Request) {
	// A shutdown waits for this handler to save and release (waitChatRuns).
	s.liveChatRunCount.Add(1)
	defer s.liveChatRunCount.Add(-1)
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	runs, _ := s.store.(service.PlaygroundRunStorer)
	conversationID := r.PathValue("id")
	var req struct {
		TraceID string `json:"trace_id"`
		// Approvals are the reader's decisions on Developer Space commands
		// the previous run left open: call ID → once | always | deny.
		Approvals map[string]string `json:"approvals"`
		// Trigger "subagent" is a run the server starts when a background
		// subagent finished while nothing answered the conversation: it only
		// delivers finished reports and ends at once when there are none.
		Trigger string `json:"trigger"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			nativeError(w, http.StatusBadRequest, "invalid run request")
			return
		}
	}
	if len(req.TraceID) > 128 {
		nativeError(w, http.StatusBadRequest, "trace_id exceeds 128 bytes")
		return
	}
	if req.Trigger != "" && req.Trigger != chatRunTriggerSubagent && req.Trigger != chatRunTriggerQueued && req.Trigger != chatRunTriggerResume {
		nativeError(w, http.StatusBadRequest, "unknown trigger")
		return
	}
	// Later runs started for this conversation's subagents reuse the caller's
	// identity, admitted again from scratch.
	base := context.WithoutCancel(r.Context())
	if len(req.Approvals) > 64 {
		nativeError(w, http.StatusBadRequest, "too many approvals")
		return
	}
	for id, decision := range req.Approvals {
		if len(id) > 128 || (decision != "once" && decision != "always" && decision != "deny") {
			nativeError(w, http.StatusBadRequest, "approvals must map call IDs to once, always or deny")
			return
		}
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
	provenance, _, _ := service.ExecutionFromContext(ctx)

	runID := ulid.Make().String()
	if err := runs.AcquirePlaygroundRun(ctx, owner, conversationID, runID, provenance.WorkspaceID); err != nil {
		playgroundError(w, err)
		return
	}
	ctx = service.ContextWithPlaygroundRun(ctx, runID)
	// The resume request is written while the run works, not only when it
	// is stopped: a process that is killed (deploy, crash, OOM) gets no
	// chance to write anything at the end. A run that ends on its own
	// clears it (resume below); one cut short leaves it for the next start.
	agents, _ := s.chatAgentStore()
	if agents != nil {
		if p, _, ok := service.ExecutionFromContext(ctx); ok && p.SessionID != "" {
			_ = agents.MarkPlaygroundRunResume(context.WithoutCancel(ctx), owner, conversationID, p.RunID)
		} else {
			_ = agents.ClearPlaygroundRunResume(context.WithoutCancel(ctx), owner, conversationID)
		}
	}
	ctx, cleanupTurn := s.registerChatTurn(ctx)
	defer cleanupTurn()
	// A stale receipt may be taken over by the next run (writes are fenced by
	// run ID), so only lost ownership or a requested cancellation stops this
	// one; a transient database error does not. A renewal that fails is
	// followed by the check, which reports why on the next poll.
	// Renewal fails only when the receipt is gone (taken over or deleted) or
	// a cancellation was requested; the check tells the two apart.
	var replaced atomic.Bool
	ctx, release := holdRunReceipt(ctx, runReceipt{
		Label: "chats:" + conversationID,
		Renew: func(ctx context.Context) error {
			// The check classifies a lost receipt; renewal only keeps it alive.
			_ = runs.HeartbeatPlaygroundRun(ctx, owner, conversationID, runID)
			return nil
		},
		Check: func(ctx context.Context) error {
			run, err := runs.GetPlaygroundRun(ctx, owner, conversationID)
			switch {
			case errors.Is(err, service.ErrPlaygroundNotFound), err == nil && (run == nil || run.ID != runID):
				replaced.Store(true)
				return service.ErrPlaygroundRunBusy
			case err != nil:
				return nil
			case run.CancelRequested:
				return service.ErrPlaygroundRunBusy
			}
			return nil
		},
		Release: func(ctx context.Context) error {
			return runs.ReleasePlaygroundRun(ctx, owner, conversationID, runID)
		},
	})
	defer release()

	events, ok := newRunEventStream(w)
	if !ok {
		return
	}
	defer events.keepAlive(ctx)()

	traceID := req.TraceID
	if traceID == "" {
		traceID = "chats-run-" + ulid.Make().String()
	}
	events.send(map[string]any{"type": "status", "run_id": runID, "trace_id": traceID})
	run := &chatRun{server: s, store: store, owner: owner, conversationID: conversationID, traceID: traceID, events: events, approvals: req.Approvals,
		base: base, trigger: req.Trigger}
	err = run.execute(ctx)
	stopped := errors.Is(ctx.Err(), context.Canceled)
	shutdown := stopped && !replaced.Load() && s.ctx != nil && s.ctx.Err() != nil
	release()
	// Only a run the shutdown cut short keeps its resume request; it
	// continues when the server starts again, as the same person
	// (chat-run-resume.go). Every other ending (an answer, a question
	// waiting for the person, Stop, an error) clears it.
	if agents != nil && !shutdown {
		_ = agents.ClearPlaygroundRunResume(context.WithoutCancel(ctx), owner, conversationID)
	}
	// A message queued after this run looked for the last time starts the
	// next run, so it is answered with the page closed. Stop and shutdown
	// leave queued messages waiting for the person.
	if !stopped {
		s.resumeChatForQueued(base, owner, provenance.WorkspaceID, conversationID)
	}
	// Tell the person when nobody watches: an answer, a question or approval
	// waiting for them, or a failure. Stop, a takeover and a shutdown (the
	// run resumes by itself) are not news.
	switch {
	case errors.Is(err, errChatRunWaiting), err == nil:
		s.notifyChatRun(run, provenance.WorkspaceID, nil)
	case stopped:
	default:
		s.notifyChatRun(run, provenance.WorkspaceID, err)
	}
	switch {
	case errors.Is(err, errChatRunWaiting):
		// The question is the saved, unanswered tool call. Nothing waits for
		// the answer: the page saves it and starts the next run.
		events.send(map[string]any{"type": "done", "waiting": true})
	case err == nil:
		events.send(map[string]any{"type": "done"})
	case stopped && replaced.Load():
		// Not a Stop: another run took the conversation over (after this
		// one stopped renewing) or it was deleted. This run may write no more.
		events.send(map[string]any{"type": "error", "error": "This run lost the conversation to another run and stopped. Completed steps are saved."})
	case shutdown:
		// Not the reader's Stop: the server is shutting down (a deploy or
		// restart). The run resumes by itself when the server is back.
		events.send(map[string]any{"type": "error", "error": "The server restarted. Completed steps are saved and the run continues by itself when the server is back."})
	case stopped:
		events.send(map[string]any{"type": "error", "error": "Stopped. Completed steps are saved.", "cancelled": true})
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		slog.Warn("chats background run hit a deadline", "conversation", conversationID)
		events.send(map[string]any{"type": "error", "error": "The run reached a time limit and stopped. Completed steps are saved; send a message to continue."})
	default:
		slog.Warn("chats background run failed", "conversation", conversationID, "error", err)
		events.send(map[string]any{"type": "error", "error": err.Error()})
	}
}

var errChatRunWaiting = errors.New("background run is waiting for an answer")

const chatRunTriggerSubagent = "subagent"

// chatRunWaitsForReader reports whether the transcript ends at tool calls
// nobody answered yet (a question or a command approval).
func chatRunWaitsForReader(history []wire.OpenAIMessage) bool {
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		switch {
		case m.Role == "tool":
			continue
		case m.Role != "assistant" || len(m.ToolCalls) == 0:
			return false
		}
		answered := map[string]bool{}
		for _, later := range history[i+1:] {
			answered[later.ToolCallID] = true
		}
		for _, call := range m.ToolCalls {
			if !answered[call.ID] {
				return true
			}
		}
		return false
	}
	return false
}

type chatRunTool struct {
	kind    string // mcp, builtin, skill, todo, question, developer
	setName string
	// readOnly is the MCP server\'s own hint; it only allows running the
	// call beside others.
	readOnly bool
}

// chatRun is one server-side answer to a conversation.
type chatRun struct {
	server         *Server
	store          service.PlaygroundStorer
	owner          string
	conversationID string
	traceID        string
	events         *runEventStream

	providerKey, model string
	history            []wire.OpenAIMessage
	tools              []service.Tool
	sources            map[string]chatRunTool
	mcp                *agentMCPTools
	backgroundRuns     []string
	reportedRuns       map[string]bool
	artifacts          []chatArtifact
	todos              any
	developerProject   string
	developerMode      string
	developerSpace     string
	developerApprovals []string
	// canvas is the conversation's artifacts, rebuilt from the transcript.
	canvas *chatArtifactState
	// subagent state: the parent setup children are built from.
	setup         chatRunSetup
	subagentStore service.ChatSubagentStorer
	workspaceID   string
	// approvals are the reader's decisions on commands left open.
	approvals map[string]string
	// base is the request context without its cancellation: background
	// children started here resume the conversation with it when they finish.
	base context.Context
	// trigger is set for a run the server started to deliver subagent reports.
	trigger string
	// For the push notice when the run ends: the conversation's title, the
	// final answer, and the calls left waiting for the person.
	title    string
	answered bool
	answer   string
	waits    []chatRunWait
	// mu guards artifacts, backgroundRuns and reportedRuns while calls of one
	// step run at the same time.
	mu sync.Mutex
	// goalIdle counts goal reminders since the last tool call.
	goalIdle int
	// window is the model's context length (0 = unknown). reported is the
	// context size the last call reported, covering history[:reportedAt].
	// overflow asks for a compaction before the next model call.
	window, reported, reportedAt int
	overflow                     bool
}

func (c *chatRun) execute(ctx context.Context) error {
	s := c.server
	conversation, err := c.store.GetPlaygroundConversation(ctx, c.owner, c.conversationID)
	if err != nil {
		return err
	}
	c.providerKey, c.model = conversation.ProviderKey, conversation.Model
	c.title = conversation.Title
	if c.providerKey == "" || c.model == "" {
		return errors.New("choose a model for this conversation first")
	}
	setup := chatRunSetupFromConfig(conversation.Config)
	c.setup = setup
	if principal, ok := service.AccessPrincipalFromContext(ctx); ok {
		c.workspaceID = principal.WorkspaceID
	}
	if provenance, _, ok := service.ExecutionFromContext(ctx); ok && provenance.WorkspaceID != "" {
		c.workspaceID = provenance.WorkspaceID
	}
	c.subagentStore, _ = s.chatSubagentStore()
	ctx = contextWithChatMediaRefs(contextWithChatTraceID(contextWithSessionID(ctx, c.conversationID), c.traceID))
	// Every dev_* call of this run works in the conversation's space.
	ctx = contextWithDeveloperSpaceSet(contextWithDeveloperSpace(ctx, setup.DeveloperSpace), setup.DeveloperSpaces)
	ctx = withDeveloperMCPSelection(ctx, setup.DeveloperMCP)

	if _, _, err := c.resolveProvider(ctx); err != nil {
		return err
	}

	stored, err := c.loadHistory(ctx)
	if err != nil {
		return err
	}
	resolver := newStoredMessageResolver(s, c.owner)
	resolver.plan(stored)
	// Newest first: when attachments exceed the budget, the oldest are left out.
	c.history = make([]wire.OpenAIMessage, len(stored))
	for i := len(stored) - 1; i >= 0; i-- {
		msg, err := resolver.message(ctx, stored[i])
		if errors.Is(err, errStoredHistoryTooLarge) {
			c.overflow = true
			c.history = c.history[i+1:]
			c.reportedAt = max(0, c.reportedAt-i-1)
			break
		}
		if err != nil {
			return fmt.Errorf("load saved message: %w", err)
		}
		c.history[i] = msg
		if tokens := storedContextTokens(stored[i]); c.reported == 0 && tokens > 0 {
			c.reported, c.reportedAt = tokens, i+1
		}
	}
	mediaKey := c.conversationID + "|" + c.providerKey + "/" + c.model
	c.history, _ = boundWireMedia(c.history, s.chatMedia.get(mediaKey))
	// A report run never answers a question or command approval the reader
	// still has to decide on; the run their answer starts reports instead.
	// A resumed run is different: a run that stopped to wait for the reader
	// ends normally and leaves no resume request, so unanswered calls here
	// are tools the restart cut off, not questions — they are closed below.
	if c.trigger != "" && c.trigger != chatRunTriggerResume && chatRunWaitsForReader(c.history) {
		return nil
	}
	c.closeInterruptedCalls(ctx)
	c.artifacts = c.pendingArtifactsFromHistory()
	c.canvas = chatArtifactsFromHistory(c.history)

	c.mcp = s.newAgentMCPTools("chats background run", nil)
	defer c.mcp.Close()
	skillPrompts := c.discoverTools(ctx, setup)
	if setup.Goal.active() {
		skillPrompts = append(skillPrompts, chatGoalPrompt(setup.Goal))
	}
	systemPrompt := strings.Join(slices.DeleteFunc(append([]string{strings.TrimSpace(conversation.SystemPrompt)}, skillPrompts...), func(v string) bool { return v == "" }), "\n\n")
	if err := c.resolveOpenApprovals(ctx); err != nil {
		return err
	}
	// Subagents that finished since the last run report first, then the
	// messages the person queued while the previous run worked.
	report, err := c.claimSubagentReport(ctx)
	if err != nil {
		return err
	}
	if report != "" {
		if err := c.appendUser(ctx, report); err != nil {
			return err
		}
	}
	queued, err := c.deliverQueuedMessages(ctx)
	if err != nil {
		return err
	}
	// A run resumed after a restart tells the model why it continues.
	resumed := false
	if c.trigger == chatRunTriggerResume {
		if err := c.appendUser(ctx, chatRunResumeNote); err != nil {
			return err
		}
		resumed = true
	}
	if report == "" && !queued && !resumed && c.trigger != "" {
		return nil
	}

	recordObservation := s.recordObservationFunc()
	observation := agentloop.ObservationContext{
		Source: "chats", TraceID: c.traceID, SessionID: c.conversationID, RunID: c.traceID,
		Provider: c.providerKey, Model: c.model, ReasoningEffort: setup.ReasoningEffort,
	}
	ctx, span := agentloop.StartRun(ctx, &observation, "Chats background run")
	span.Metadata = map[string]any{"conversation_id": c.conversationID, "background": true}
	var runOutput string
	var runErr error
	if recordObservation != nil {
		defer func() {
			recordObservation(context.WithoutCancel(ctx), span.Finish(c.lastUserText(), runOutput, runErr))
		}()
	}

	maxIterations := service.EffectiveChatMaxIterations(setup.MaxIterations)
	if setup.Goal.active() && setup.MaxIterations == 0 {
		maxIterations = chatGoalDefaultSteps
	}
	emptyRetried, compacted, aheadFailed := false, false, false
	mediaRetries := 0
	// 0 is "no step limit": the run goes on until the model answers, Stop,
	// lost ownership or shutdown.
	for iteration := 0; maxIterations == 0 || iteration < maxIterations; iteration++ {
		if err := ctx.Err(); err != nil {
			runErr = err
			return err
		}
		// Messages other chats left for this one join before the model call.
		if err := c.deliverAgentMessages(ctx); err != nil {
			runErr = err
			return err
		}
		// So do messages the person queued while this run worked.
		if _, err := c.deliverQueuedMessages(ctx); err != nil {
			runErr = err
			return err
		}
		// Re-admitted before every call, exactly like a browser completion: a
		// run can last half an hour, and revoking a member, disabling the
		// provider or narrowing the policy must stop it at the next step.
		provider, providerType, err := c.resolveProvider(ctx)
		if err != nil {
			runErr = err
			return err
		}
		ahead := !c.overflow && !compacted && !aheadFailed && c.shouldCompact()
		if c.overflow || ahead {
			switch err := c.compact(ctx, systemPrompt); {
			case err == nil:
				c.overflow, compacted = false, true
			case ahead && ctx.Err() == nil:
				// The request may still fit; the provider decides.
				aheadFailed = true
				slog.Warn("chats background run: compaction ahead of the limit failed", "conversation", c.conversationID, "error", err)
			default:
				runErr = err
				return fmt.Errorf("compact the conversation: %w", err)
			}
		}
		request := c.history
		if systemPrompt != "" {
			request = append([]wire.OpenAIMessage{{Role: "system", Content: jsonString(systemPrompt)}}, c.history...)
		}
		messages, _ := s.buildProviderMessages(providerType, request, nil)
		var partial strings.Builder
		resp, callMessages, latency, err := agentloop.CallProviderStream(ctx, nil, provider, c.model, "chats:"+c.conversationID, c.conversationID, messages, c.tools, setup.ReasoningEffort, func(delta agentloop.StreamDelta) {
			partial.WriteString(delta.Content)
			event := map[string]any{"type": "delta"}
			if delta.Content != "" {
				event["content"] = delta.Content
			}
			if delta.Reasoning != "" {
				event["reasoning"] = delta.Reasoning
			}
			c.events.send(event)
		})
		fullModel := c.providerKey + "/" + c.model
		if err != nil {
			s.noteProviderError(c.providerKey, err)
			s.recordUsageAsync(ctx, nil, fullModel, service.Usage{}, latency, "error", classifyHTTPError(err), err.Error())
		} else {
			header := resp.Header
			if streamed, ok := provider.(*chatRunStreamProvider); ok && streamed.header != nil {
				header = streamed.header
			}
			s.noteProviderResponse(c.providerKey, header)
			s.recordUsageAsync(ctx, nil, fullModel, resp.Usage, latency, "ok", "", "")
		}
		genID := ""
		if recordObservation != nil {
			genID = recordObservation(ctx, agentloop.NewGenerationObservation(agentloop.GenerationObservationParams{
				Context: observation, Messages: callMessages, Tools: c.tools, Response: resp, LatencyMs: latency,
				Iteration: iteration, Err: err, Metadata: map[string]any{"background": true},
				Started: time.Now().Add(-time.Duration(latency) * time.Millisecond),
			}))
		}
		// Fewer attachments first; compaction only when that is not enough.
		if err != nil && ctx.Err() == nil && mediaRetries < chatMediaRetries {
			if trimmed, ok := s.recoverChatMedia(mediaKey, c.history, err); ok {
				c.history = trimmed
				mediaRetries++
				continue
			}
		}
		if err != nil && ctx.Err() == nil && !compacted && (loopgov.IsContextOverflowError(err) || chatPayloadPattern.MatchString(err.Error())) {
			c.overflow = true
			continue
		}
		if err != nil {
			if text := partial.String(); text != "" {
				_ = c.appendAssistant(context.WithoutCancel(ctx), map[string]any{"content": text}, nil)
			}
			runErr = err
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("model call failed: %w", err)
		}
		// A long run may fill the context more than once.
		compacted = false
		mediaRetries = 0
		// The answer is appended next, so the report covers it too.
		if prompt := resp.Usage.TotalInputTokens(); prompt > 0 {
			c.reported, c.reportedAt = prompt+resp.Usage.CompletionTokens, len(c.history)+1
		}
		s.cacheThoughtSignatures(resp.ToolCalls)
		content := resp.Content
		if content == "" && resp.Refusal != "" {
			content = resp.Refusal
		}
		usage := map[string]any{"prompt": resp.Usage.TotalInputTokens(), "completion": resp.Usage.CompletionTokens}
		if resp.Usage.CacheReadTokens > 0 {
			usage["cache_read"] = resp.Usage.CacheReadTokens
		}
		if resp.Usage.CacheWriteTokens > 0 {
			usage["cache_write"] = resp.Usage.CacheWriteTokens
		}
		if cost, ok := s.estimateGatewayUsageCost(context.WithoutCancel(ctx), c.providerKey, c.model, fullModel, resp.Usage, callStartedAt(latency)); ok {
			usage["cost_cents"] = cost
		}

		if len(resp.ToolCalls) > 0 {
			c.goalIdle = 0
			if err := c.appendAssistant(ctx, map[string]any{"content": content, "tool_calls": wireToolCalls(resp.ToolCalls)}, usage); err != nil {
				runErr = err
				return err
			}
			if err := c.runTools(ctx, resp.ToolCalls, observation, genID, iteration); err != nil {
				if errors.Is(err, errChatRunWaiting) {
					runOutput = "waiting for the user's answer"
					// Files produced in this step stay in its saved tool
					// results; the run that continues after the answer
					// collects them (pendingArtifactsFromHistory).
					return err
				}
				runErr = err
				return err
			}
			continue
		}

		// Some models stop with nothing at all, mostly right after tool
		// results. Ask once more instead of ending without an answer.
		if strings.TrimSpace(content) == "" && !emptyRetried {
			emptyRetried = true
			continue
		}

		// Background subagents do not hold the turn open: the ones already
		// finished report now and the model continues; the others start a
		// new run when they finish (resumeChatForSubagent).
		if report, err := c.claimSubagentReport(ctx); err != nil {
			runErr = err
			return err
		} else if report != "" {
			if err := c.appendAssistant(ctx, map[string]any{"content": content}, usage); err != nil {
				runErr = err
				return err
			}
			if err := c.appendUser(ctx, report); err != nil {
				runErr = err
				return err
			}
			continue
		}

		// The model answered while background skill runs are unreported:
		// wait for them and let it answer again with what they produced.
		if pending := c.unreportedRuns(); len(pending) > 0 {
			if err := c.appendAssistant(ctx, map[string]any{"content": content}, usage); err != nil {
				runErr = err
				return err
			}
			c.events.send(map[string]any{"type": "tool_progress", "content": "waiting for background skill runs to finish"})
			report, err := c.collectSkillRuns(ctx, pending)
			if err != nil {
				runErr = err
				return err
			}
			if err := c.appendUser(ctx, "Background skill runs finished:\n\n"+report+"\n\nReply to me using these results."); err != nil {
				runErr = err
				return err
			}
			continue
		}

		data := map[string]any{"content": content}
		if len(c.artifacts) > 0 {
			data["content"] = withArtifactParts(content, c.artifacts)
			c.artifacts = nil
		}
		if err := c.appendAssistant(ctx, data, usage); err != nil {
			runErr = err
			return err
		}
		// A message the person queued while the model wrote this answer:
		// answer it in the same run instead of ending.
		if queued, err := c.deliverQueuedMessages(ctx); err != nil {
			runErr = err
			return err
		} else if queued {
			continue
		}
		if more, err := c.continueGoal(ctx); err != nil {
			runErr = err
			return err
		} else if more {
			continue
		}
		runOutput = content
		c.answered, c.answer = true, content
		return nil
	}
	if c.refreshGoal(ctx); c.setup.Goal.active() {
		c.setGoal(ctx, chatGoalPaused, fmt.Sprintf("Paused after %d steps.", maxIterations))
	}
	notice := fmt.Sprintf("Stopped after %d tool call iterations to prevent infinite loops. Raise \"Max tool steps\" in the chat workbench to allow more.", maxIterations)
	runOutput = notice
	c.answered, c.answer = true, notice
	data := map[string]any{"content": notice}
	if len(c.artifacts) > 0 {
		data["content"] = withArtifactParts(notice, c.artifacts)
		c.artifacts = nil
	}
	return c.appendAssistant(ctx, data, nil)
}

// resolveProvider admits and resolves the conversation's model the way
// /chats/completions does: the caller's workspace catalog, grants, disabled
// state and budgets. The result streams when the adapter can.
func (c *chatRun) resolveProvider(ctx context.Context) (service.LLMProvider, string, error) {
	info, err := c.server.chatProviderInfo(ctx, c.providerKey, c.model)
	if err != nil {
		return nil, "", fmt.Errorf("provider %q or model %q is not available: %w", c.providerKey, c.model, err)
	}
	if len(info.models) > 0 && !info.hasModel(c.model) {
		return nil, "", fmt.Errorf("model %q is not available for provider %q", c.model, c.providerKey)
	}
	c.window = info.modelLimits[c.model].Context
	if streamer, ok := info.provider.(service.LLMStreamProvider); ok {
		return &chatRunStreamProvider{LLMProvider: info.provider, streamer: streamer}, info.providerType, nil
	}
	return info.provider, info.providerType, nil
}

// chatRunStreamProvider lets agentloop stream through the same provider the
// browser completion endpoint resolves, without the scoped execution wrapper
// (whose provider admission is narrower than Chats'). The response headers of
// the last stream feed provider cooldown, like the gateway's.
type chatRunStreamProvider struct {
	service.LLMProvider
	streamer service.LLMStreamProvider
	header   http.Header
}

func (p *chatRunStreamProvider) StreamChat(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (<-chan service.StreamChunk, error) {
	chunks, header, err := p.streamer.ChatStream(ctx, model, messages, tools, opts)
	p.header = header
	return chunks, err
}

// ValidateReasoningEffort forwards the adapter's own check, which embedding
// the interface would otherwise hide from agentloop.
func (p *chatRunStreamProvider) ValidateReasoningEffort(effort string) error {
	if validator, ok := p.LLMProvider.(service.ReasoningEffortValidator); ok {
		return validator.ValidateReasoningEffort(effort)
	}
	return nil
}

// loadHistory reads the transcript from the latest compaction summary on,
// which is what a browser completion sends.
func (c *chatRun) loadHistory(ctx context.Context) ([]service.PlaygroundMessage, error) {
	var rows []service.PlaygroundMessage
	before, bytes := "", 0
	for {
		page, err := c.store.ListPlaygroundMessages(ctx, c.owner, c.conversationID, before, playgroundLimitMax)
		if err != nil {
			return nil, err
		}
		rows = append(page, rows...)
		for i := len(page) - 1; i >= 0; i-- {
			if compacted, _ := page[i].Data["compaction"].(bool); compacted {
				return rows[i:], nil
			}
		}
		for _, m := range page {
			size, _ := playgroundPayloadSize(m.Data)
			bytes += size
		}
		if bytes > service.PlaygroundHistoryMaxBytes/2 {
			// More than one request holds: summarize the newest part.
			c.overflow = true
			return rows, nil
		}
		if len(page) < playgroundLimitMax {
			return rows, nil
		}
		before = page[0].ID
	}
}

// closeInterruptedCalls answers tool calls an interrupted turn left open,
// which every provider rejects. Calls in the middle of the history (a new
// message was sent after the interruption) are answered in the request only;
// calls at the end of the transcript are answered in storage as well.
func (c *chatRun) closeInterruptedCalls(ctx context.Context) {
	var repaired []wire.OpenAIMessage
	var trailing []wire.OpenAIToolCall
	for i, m := range c.history {
		repaired = append(repaired, m)
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		answered := map[string]bool{}
		end := i + 1
		for ; end < len(c.history) && c.history[end].Role == "tool"; end++ {
			answered[c.history[end].ToolCallID] = true
		}
		for _, call := range m.ToolCalls {
			if answered[call.ID] {
				continue
			}
			if end == len(c.history) {
				// The reader decided on a command this call waited for: the
				// run executes or refuses it once its tools are known.
				if _, decided := c.approvals[call.ID]; decided && developerToolShell[call.Function.Name] {
					continue
				}
				trailing = append(trailing, call)
				continue
			}
			// Results must directly follow their calls, so the synthetic
			// answers go before the real ones that do exist.
			repaired = append(repaired, wire.OpenAIMessage{Role: "tool", ToolCallID: call.ID, Content: jsonString(chatRunUnfinishedResult(call.Function.Name))})
		}
	}
	c.history = repaired
	for _, call := range trailing {
		result := chatRunUnfinishedResult(call.Function.Name)
		if c.trigger == chatRunTriggerResume {
			// Cut off by the restart, not refused by the person.
			result = chatRunRestartInterruptedResult
		}
		_ = c.appendTool(ctx, call.ID, result)
	}
}

// chatRunUnfinishedResult answers a call nobody finished: an unanswered
// question or command approval, or a tool an interruption cut off.
func chatRunUnfinishedResult(name string) string {
	switch {
	case name == chatRunQuestion:
		return chatRunUnansweredQuestion
	case developerToolShell[name]:
		return chatRunUnapprovedCommand
	}
	return chatRunInterruptedResult
}

// resolveOpenApprovals runs or refuses the commands the reader decided on,
// in the order the model called them, and stores "always" grants on the
// conversation.
func (c *chatRun) resolveOpenApprovals(ctx context.Context) error {
	if len(c.approvals) == 0 || len(c.history) == 0 {
		return nil
	}
	last := -1
	for i := len(c.history) - 1; i >= 0; i-- {
		if c.history[i].Role == "assistant" && len(c.history[i].ToolCalls) > 0 {
			last = i
			break
		}
		if c.history[i].Role != "tool" {
			return nil
		}
	}
	if last < 0 {
		return nil
	}
	answered := map[string]bool{}
	for _, m := range c.history[last+1:] {
		answered[m.ToolCallID] = true
	}
	granted := false
	for _, call := range c.history[last].ToolCalls {
		decision, ok := c.approvals[call.ID]
		if !ok || answered[call.ID] || !developerToolShell[call.Function.Name] {
			continue
		}
		var args map[string]any
		_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
		if args == nil {
			args = map[string]any{}
		}
		if decision == "deny" {
			if err := c.appendTool(ctx, call.ID, "Error: the user did not allow this command. Ask what to do instead, or continue without it."); err != nil {
				return err
			}
			continue
		}
		if decision == "always" && call.Function.Name == "dev_bash" {
			command, _ := args["command"].(string)
			// Auto mode asked because this exact command is risky, so it
			// grants only itself (the page's rule).
			grant := developerApprovalFor(command)
			if c.developerMode == developerModeAuto {
				grant = strings.TrimSpace(command)
			}
			if grant != "" && !slices.Contains(c.developerApprovals, grant) {
				c.developerApprovals = append(c.developerApprovals, grant)
				granted = true
			}
		}
		c.events.send(map[string]any{"type": "tool_start", "tool_call_id": call.ID, "name": call.Function.Name})
		// Approved shell commands carry their own timeout (dev_bash's
		// argument); the generic tool bound would cut long builds short.
		toolCtx, cancel := ctx, context.CancelFunc(func() {})
		if c.sources[call.Function.Name].kind != "developer" {
			toolCtx, cancel = context.WithTimeout(ctx, chatRunToolTimeout)
		}
		result, err := c.callTool(toolCtx, service.ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: args})
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			result = "Error: " + err.Error()
		}
		if err := c.appendTool(ctx, call.ID, result); err != nil {
			return err
		}
	}
	if granted {
		c.saveConfig(ctx, map[string]any{"developer_approvals": c.developerApprovals})
	}
	return nil
}

// saveConfig merges keys into the conversation's stored config, as the page
// does when the reader changes them. A failure only loses the convenience.
func (c *chatRun) saveConfig(ctx context.Context, values map[string]any) {
	bg := context.WithoutCancel(ctx)
	conversation, err := c.store.GetPlaygroundConversation(bg, c.owner, c.conversationID)
	if err != nil {
		slog.Warn("chats background run: config not saved", "conversation", c.conversationID, "error", err)
		return
	}
	config := map[string]any{}
	for k, v := range conversation.Config {
		config[k] = v
	}
	for k, v := range values {
		config[k] = v
	}
	if _, err := c.store.PatchPlaygroundConversation(bg, c.owner, c.conversationID, map[string]any{"config": config}); err != nil {
		slog.Warn("chats background run: config not saved", "conversation", c.conversationID, "error", err)
	}
}

func (c *chatRun) saveDeveloperProject(ctx context.Context) {
	c.saveConfig(ctx, map[string]any{"developer_project": c.developerProject})
}

const chatRunUnapprovedCommand = "The user did not approve this command and wrote a new message instead. It did not run."

const (
	chatRunInterruptedResult  = "Interrupted by the user before this tool finished. It may or may not have taken effect; check before repeating it."
	chatRunUnansweredQuestion = "The user did not answer this question and wrote a new message instead."
)

func (c *chatRun) lastUserText() string {
	for i := len(c.history) - 1; i >= 0; i-- {
		if c.history[i].Role == "user" {
			return extractChatRunText(c.history[i].Content)
		}
	}
	return ""
}

func extractChatRunText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func jsonString(v string) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

func wireToolCalls(calls []service.ToolCall) []map[string]any {
	out := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		args, _ := json.Marshal(call.Arguments)
		if call.Arguments == nil {
			args = []byte("{}")
		}
		entry := map[string]any{"id": call.ID, "type": "function", "function": map[string]any{"name": call.Name, "arguments": string(args)}}
		if call.ThoughtSignature != "" {
			entry["thought_signature"] = call.ThoughtSignature
		}
		out = append(out, entry)
	}
	return out
}

func (c *chatRun) save(ctx context.Context, role string, data map[string]any) error {
	size, err := playgroundPayloadSize(data)
	if err != nil {
		return err
	}
	// Escaping can more than double a result that was cut by its raw length.
	for role == "tool" && size > playgroundPayloadMaxBytes {
		text, _ := data["content"].(string)
		if len(text) < 1024 {
			break
		}
		data["content"] = strings.ToValidUTF8(text[:len(text)/2], "") + "\n… [result truncated; ask for a narrower result]"
		if size, err = playgroundPayloadSize(data); err != nil {
			return err
		}
	}
	if size > playgroundPayloadMaxBytes {
		return fmt.Errorf("a %s message exceeds the 1 MiB history limit", role)
	}
	stored, err := c.store.AppendPlaygroundMessages(ctx, c.owner, c.conversationID, []service.PlaygroundMessage{{
		ClientID: ulid.Make().String(), Role: role, ProviderKey: c.providerKey, Model: c.model, Data: data,
	}})
	if err != nil {
		return fmt.Errorf("save %s message: %w", role, err)
	}
	withRole := make(map[string]any, len(data)+1)
	for k, v := range data {
		withRole[k] = v
	}
	withRole["role"] = role
	var msg wire.OpenAIMessage
	if raw, err := json.Marshal(withRole); err != nil || json.Unmarshal(raw, &msg) != nil {
		return fmt.Errorf("encode %s message", role)
	}
	c.history = append(c.history, msg)
	for _, row := range stored {
		c.events.send(map[string]any{"type": "message", "message": row})
	}
	return nil
}

func (c *chatRun) appendAssistant(ctx context.Context, data map[string]any, usage map[string]any) error {
	if usage != nil {
		data["at_usage"] = usage
	}
	return c.save(ctx, "assistant", data)
}

func (c *chatRun) appendUser(ctx context.Context, text string) error {
	return c.save(ctx, "user", map[string]any{"content": text})
}

func (c *chatRun) appendTool(ctx context.Context, callID, result string) error {
	if !utf8.ValidString(result) {
		result = strings.ToValidUTF8(result, "")
	}
	if len(result) > chatRunResultMaxBytes {
		cut := chatRunResultMaxBytes
		for cut > 0 && !utf8.RuneStart(result[cut]) {
			cut--
		}
		result = result[:cut] + "\n… [result truncated at 512 KiB; ask for a narrower result]"
	}
	return c.save(ctx, "tool", map[string]any{"content": result, "tool_call_id": callID})
}

// withArtifactParts attaches delivered files to the final answer the way the
// browser loop does, so they render and persist identically.
func withArtifactParts(content string, artifacts []chatArtifact) []any {
	parts := []any{}
	if content != "" {
		parts = append(parts, map[string]any{"type": "text", "text": content})
	}
	for _, a := range artifacts {
		if slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, a.ContentType) {
			parts = append(parts, map[string]any{"type": "image", "media_id": a.MediaID, "name": a.Name, "bytes": a.SizeBytes})
			continue
		}
		parts = append(parts, map[string]any{"type": "file", "media_id": a.MediaID, "name": a.Name, "bytes": a.SizeBytes, "mime_type": a.ContentType})
	}
	return parts
}

// discoverTools mirrors the browser's discovery order: MCP sets, skills,
// built-ins, then the supported browser helpers. Earlier sources keep a name.
func (c *chatRun) discoverTools(ctx context.Context, setup chatRunSetup) []string {
	s := c.server
	c.sources = map[string]chatRunTool{}
	add := func(tool service.Tool, source chatRunTool) {
		if _, taken := c.sources[tool.Name]; taken {
			return
		}
		c.sources[tool.Name] = source
		c.tools = append(c.tools, service.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}

	c.mcp.Connect(ctx, setup.MCPSets, nil)
	var prompts []string
	if instructions := c.mcp.InstructionsPrompt(); instructions != "" {
		prompts = append(prompts, instructions)
	}
	_, codeModeAllowed := s.mcpCodeModeTool(ctx)
	mcpCodeMode := service.ChatMCPCodeModeEnabled(setup.MCPCodeMode) && codeModeAllowed && len(c.mcp.Tools()) > 0
	if mcpCodeMode {
		// MCP tools stay callable from code_execute but out of the tool list.
		direct, hidden := splitMCPCodeModeTools(c.mcp.Tools())
		prompts = append(prompts, mcpCodeModePrompt(hidden))
		tool, _ := s.mcpCodeModeTool(ctx)
		add(tool, chatRunTool{kind: "builtin"})
		for _, tool := range direct {
			setName, _ := c.mcp.SetName(tool.Name)
			add(tool, chatRunTool{kind: "mcp", setName: setName, readOnly: tool.ReadOnlyHint()})
		}
	} else {
		for _, tool := range c.mcp.Tools() {
			setName, _ := c.mcp.SetName(tool.Name)
			add(tool, chatRunTool{kind: "mcp", setName: setName, readOnly: tool.ReadOnlyHint()})
		}
	}

	var forkSkills []*service.Skill
	if lookup := s.executionSkillLookup(ctx); lookup != nil {
		for _, name := range setup.Skills {
			skill, err := lookup(name)
			if err != nil || skill == nil {
				slog.Warn("chats background run: skill unavailable", "skill", name, "error", err)
				continue
			}
			if skill.Context == "fork" && strings.TrimSpace(skill.Agent) != "" {
				forkSkills = append(forkSkills, skill)
				continue
			}
			if skill.SystemPrompt != "" {
				prompts = append(prompts, skill.SystemPrompt)
			}
		}
	}
	if len(forkSkills) > 0 {
		names := make([]string, 0, len(forkSkills))
		var catalog strings.Builder
		for _, skill := range forkSkills {
			names = append(names, skill.Name)
			description := skill.Description
			if description == "" {
				description = "(no description)"
			}
			fmt.Fprintf(&catalog, "- `%s` — %s\n  Runs in an isolated context using its own agent; pass a self-contained `task` and choose `run_mode` (`foreground` when the result is needed now, `background` for independent concurrent work).\n", skill.Name, description)
		}
		prompts = append(prompts, fmt.Sprintf("## Available Skills\n\n%s\nCall `%s` with the skill name to use one; do not attempt its work yourself. Background runs return a run_id; call `%s` with it to wait for the result.", catalog.String(), chatRunLoadSkill, chatRunStatus))
		add(service.Tool{
			Name:        chatRunLoadSkill,
			Description: "Activate an attached skill. A catalog entry marked isolated runs through its configured subagent and requires a self-contained task.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"skill_name": map[string]any{"type": "string", "enum": names, "description": "The name of the skill to load. Must match one of the catalog entries listed in your system prompt."},
					"task":       map[string]any{"type": "string", "description": "Task for an isolated skill. Required when the selected skill has context: fork."},
					"context":    map[string]any{"type": "string", "description": "Optional background and constraints for the isolated skill run."},
					"run_mode":   map[string]any{"type": "string", "enum": []string{"foreground", "background"}, "description": "Execution mode for an isolated skill. Use background for independent concurrent work. Defaults to foreground."},
				},
				"required": []string{"skill_name"},
			},
		}, chatRunTool{kind: "skill"})
		add(service.Tool{
			Name:        chatRunStatus,
			Description: "Wait for a background skill run to finish and return its final result.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"run_id": map[string]any{"type": "string"}}, "required": []string{"run_id"}},
		}, chatRunTool{kind: "skill"})
	}

	for _, name := range setup.BuiltinTools {
		// The browser offers its own visible todo list instead of these.
		if name == chatRunTodoWrite || name == chatRunTodoRead {
			continue
		}
		for _, tool := range agentBuiltinTools(ctx, []string{name}, "chats background run") {
			add(tool, chatRunTool{kind: "builtin"})
		}
	}

	if index := s.memoryIndexPrompt(ctx, func(name string) bool { return c.sources[name].kind == "builtin" }); index != "" {
		prompts = append(prompts, index)
	}

	// Developer Space tools. Shell commands the conversation's mode does not
	// allow on its own wait for the reader: the run ends with the call open
	// and the reader's decision starts the next run.
	c.developerProject = setup.DeveloperProject
	c.developerSpace = setup.DeveloperSpace
	c.developerMode = parseDeveloperMode(setup.DeveloperMode)
	c.developerApprovals = setup.DeveloperApprovals
	if setup.DeveloperTools || len(setup.DeveloperMCP) > 0 {
		if enabled, _ := s.isFeatureEnabled(ctx, service.FeatureDeveloperSpaces); enabled {
			for _, tool := range s.developerMCPToolList(ctx) {
				add(tool, chatRunTool{kind: "developer"})
			}
			if setup.DeveloperTools {
				for _, tool := range developerToolDefs {
					add(tool, chatRunTool{kind: "developer"})
				}
				prompts = append(prompts, developerToolsPromptFor(setup.DeveloperProject, s.developerSpaceLabel(ctx), true))
				if in := s.readDeveloperInstructions(ctx, setup.DeveloperProject); in != nil {
					prompts = append(prompts, developerInstructionsPrompt(in))
				}
				if _, ok := s.chatAgentStore(); ok {
					for _, tool := range chatAgentToolDefs {
						add(tool, chatRunTool{kind: "agent"})
					}
					prompts = append(prompts, chatAgentsPrompt())
				}
			}
		}
	}

	for _, name := range setup.FrontendTools {
		switch name {
		case chatRunTodoWrite:
			add(service.Tool{
				Name:        chatRunTodoWrite,
				Description: "Create or update the visible todo list for this chat. Replaces the entire list with the provided items. Each item has content (description), status (pending/in_progress/completed/cancelled), and priority (high/medium/low).",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{"todos": map[string]any{
						"type": "array", "description": "The updated todo list",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"content":  map[string]any{"type": "string", "description": "Brief description of the task"},
								"status":   map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed", "cancelled"}, "description": "Current status"},
								"priority": map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}, "description": "Priority level"},
							},
							"required": []string{"content", "status", "priority"},
						},
					}},
					"required": []string{"todos"},
				},
			}, chatRunTool{kind: "todo"})
		case chatRunTodoRead:
			add(service.Tool{
				Name:        chatRunTodoRead,
				Description: "Read the visible todo list for this chat. Returns all items with their content, status, and priority.",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			}, chatRunTool{kind: "todo"})
		case chatRunQuestion:
			add(service.Tool{
				Name:        chatRunQuestion,
				Description: "Ask the user a question with predefined options. Pauses execution until the user responds; the user may answer much later. Use for gathering preferences, clarifying requirements, or getting decisions.",
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"question": map[string]any{"type": "string", "description": "The question to ask the user"},
						"header":   map[string]any{"type": "string", "description": "Short label for the question (max 30 chars)"},
						"options": map[string]any{
							"type": "array", "description": "Available choices",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"label":       map[string]any{"type": "string", "description": "Display text (1-5 words)"},
									"description": map[string]any{"type": "string", "description": "Explanation of choice"},
								},
								"required": []string{"label"},
							},
						},
						"multiple": map[string]any{"type": "boolean", "description": "Allow selecting multiple choices"},
						"custom":   map[string]any{"type": "boolean", "description": "Allow typing a custom answer (default true)"},
					},
					"required": []string{"question", "options"},
				},
			}, chatRunTool{kind: "question"})
		case chatArtifactCreate, chatArtifactUpdate, chatArtifactRead:
			for _, tool := range chatArtifactTools() {
				if tool.Name == name {
					add(tool, chatRunTool{kind: "artifact"})
				}
			}
		case chatRunSubagent:
			if c.subagentStore != nil {
				add(chatSubagentToolDefinition(s.chatSubagentAgents(ctx)), chatRunTool{kind: "subagent"})
			}
		}
	}
	if setup.Goal.active() {
		add(chatGoalToolDefinition(), chatRunTool{kind: "goal"})
	}
	c.todos = c.latestTodos()
	if prompt := parallelToolsPrompt(c.tools); prompt != "" {
		prompts = append(prompts, prompt)
	}
	return prompts
}

// developerMCPChanged follows dev_add_mcp and dev_remove_mcp: the
// conversation's selection is stored and the next model call sees the space's
// current MCP tools. Such a call always runs alone, so nothing else reads the
// tool list meanwhile; earlier model calls keep their own slice.
func (c *chatRun) developerMCPChanged(ctx context.Context, result developerToolResult) {
	if c.setup.DeveloperMCP != nil {
		c.setup.DeveloperMCP = updateDeveloperMCPSelection(c.setup.DeveloperMCP, result)
		c.saveConfig(ctx, map[string]any{"developer_mcp": c.setup.DeveloperMCP})
	}
	isMCP := func(name string) bool { return isDeveloperMCPTool(name) && c.sources[name].kind == "developer" }
	tools := make([]service.Tool, 0, len(c.tools))
	sources := make(map[string]chatRunTool, len(c.sources))
	for name, source := range c.sources {
		if !isMCP(name) {
			sources[name] = source
		}
	}
	for _, tool := range c.tools {
		if !isMCP(tool.Name) {
			tools = append(tools, tool)
		}
	}
	for _, tool := range c.server.developerMCPToolList(withDeveloperMCPSelection(ctx, c.setup.DeveloperMCP)) {
		if _, taken := sources[tool.Name]; taken {
			continue
		}
		sources[tool.Name] = chatRunTool{kind: "developer"}
		tools = append(tools, service.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	c.tools, c.sources = tools, sources
}

// latestTodos rebuilds the list from the last todo_write in the loaded
// history, as the page does, so todo_read agrees with what the reader sees.
func (c *chatRun) latestTodos() any {
	for i := len(c.history) - 1; i >= 0; i-- {
		calls := c.history[i].ToolCalls
		for j := len(calls) - 1; j >= 0; j-- {
			if calls[j].Function.Name != chatRunTodoWrite {
				continue
			}
			var args struct {
				Todos []any `json:"todos"`
			}
			if json.Unmarshal([]byte(calls[j].Function.Arguments), &args) == nil && args.Todos != nil {
				return args.Todos
			}
		}
	}
	return []any{}
}

// runTools executes one step's calls. Neighbouring independent calls run at
// the same time (chatToolBatchSize); results are saved in call order.
func (c *chatRun) runTools(ctx context.Context, calls []service.ToolCall, observation agentloop.ObservationContext, genID string, iteration int) error {
	waiting := false
	for i := 0; i < len(calls); {
		call := calls[i]
		// A question stays an unanswered call in the transcript; the rest of
		// the step still runs, so the answer is the only thing left to add.
		// A shell command the conversation's mode does not allow on its own
		// waits the same way: the reader decides, and the next run executes
		// or refuses it (resolveOpenApprovals).
		if c.waitsForReader(call) {
			question := c.sources[call.Name].kind == "question"
			if question {
				c.events.send(map[string]any{"type": "question", "tool_call_id": call.ID})
			} else {
				c.events.send(map[string]any{"type": "approval", "tool_call_id": call.ID, "name": call.Name})
			}
			c.waits = append(c.waits, chatRunWaitFor(call, question))
			waiting = true
			i++
			continue
		}
		if err := ctx.Err(); err != nil {
			c.closeCalls(ctx, calls[i:])
			return err
		}
		size := chatToolBatchSize(calls[i:], c.sources, c.waitsForReader)
		if err := c.runToolBatch(ctx, calls[i:i+size], observation, genID, iteration); err != nil {
			if ctx.Err() != nil {
				c.closeCalls(ctx, calls[i+size:])
				return ctx.Err()
			}
			return err
		}
		i += size
	}
	if waiting {
		return errChatRunWaiting
	}
	return nil
}

func (c *chatRun) waitsForReader(call service.ToolCall) bool {
	switch c.sources[call.Name].kind {
	case "question":
		return true
	case "developer":
		return developerCallNeedsApproval(call.Name, call.Arguments, c.developerApprovals, c.developerMode)
	}
	return false
}

// closeCalls answers calls an interrupted step will never run, so the
// transcript stays valid for the next turn.
func (c *chatRun) closeCalls(ctx context.Context, calls []service.ToolCall) {
	for _, call := range calls {
		_ = c.appendTool(context.WithoutCancel(ctx), call.ID, chatRunInterruptedResult)
	}
}

// runToolBatch runs the calls at the same time and saves each result as soon
// as the ones before it are saved. When the run is stopped, finished results
// are kept and the others are closed as interrupted. It returns only after
// every call has ended.
func (c *chatRun) runToolBatch(ctx context.Context, calls []service.ToolCall, observation agentloop.ObservationContext, genID string, iteration int) error {
	type outcome struct {
		result      string
		interrupted bool
	}
	batchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make([]chan outcome, len(calls))
	for i, call := range calls {
		results[i] = make(chan outcome, 1)
		go func() {
			// A panicking tool must not take the server down.
			defer func() {
				if r := recover(); r != nil {
					slog.Error("chats background run: tool panicked", "tool", call.Name, "panic", r)
					results[i] <- outcome{result: "Error: the tool failed unexpectedly"}
				}
			}()
			result, err := c.runTool(batchCtx, call, observation, genID, iteration)
			results[i] <- outcome{result: result, interrupted: err != nil}
		}()
	}
	var saveErr error
	for i, call := range calls {
		out := <-results[i]
		if saveErr != nil {
			continue
		}
		if out.interrupted {
			out.result = chatRunInterruptedResult
		} else {
			c.noteArtifacts(out.result)
		}
		saveCtx := ctx
		if ctx.Err() != nil {
			saveCtx = context.WithoutCancel(ctx)
		}
		if err := c.appendTool(saveCtx, call.ID, out.result); err != nil {
			saveErr = err
			cancel()
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return saveErr
}

// runTool runs one call and records it. A tool failure is a result the model
// reads; the error is set only when the run was stopped.
func (c *chatRun) runTool(ctx context.Context, call service.ToolCall, observation agentloop.ObservationContext, genID string, iteration int) (string, error) {
	c.events.send(map[string]any{"type": "tool_start", "tool_call_id": call.ID, "name": call.Name})
	started := time.Now()
	toolObsID := ulid.Make().String()
	toolCtx, _ := service.WithTraceParent(ctx, observation.TraceID, toolObsID, observation.SessionID)
	toolCtx = contextWithSubagentProgress(toolCtx, func(agentName, summary string) {
		c.events.send(map[string]any{"type": "tool_progress", "tool_call_id": call.ID, "content": agentName + ": " + summary})
	})
	result, err := c.callTool(toolCtx, call)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		result = "Error: " + err.Error()
	}
	if recordObservation := c.server.recordObservationFunc(); recordObservation != nil {
		obs := agentloop.NewToolObservation(agentloop.ToolObservationParams{
			Context: observation, ParentObservationID: genID, Tool: call, Output: result,
			LatencyMs: time.Since(started).Milliseconds(), Iteration: iteration, Err: err,
			Metadata: agentRunToolMetadata(call.Name, result), Started: started,
		})
		obs.ID = toolObsID
		recordObservation(ctx, obs)
	}
	if result == "" {
		result = "Tool executed successfully (no output)"
	}
	return result, nil
}

func (c *chatRun) callTool(ctx context.Context, call service.ToolCall) (string, error) {
	s := c.server
	source, ok := c.sources[call.Name]
	if !ok {
		return "", fmt.Errorf("tool %q is not available in a background run", call.Name)
	}
	args := call.Arguments
	if args == nil {
		args = map[string]any{}
	}
	switch source.kind {
	case "mcp":
		if source.setName != "" {
			if err := workflow.AuthorizeMCPSetTool(ctx, source.setName, c.mcp.RemoteName(call.Name)); err != nil {
				return "", err
			}
			return c.mcp.Call(ctx, call.Name, args, chatRunToolTimeout)
		}
		toolCtx, cancel := context.WithTimeout(ctx, chatRunToolTimeout)
		defer cancel()
		return c.mcp.Call(toolCtx, call.Name, args, 0)
	case "builtin":
		toolCtx, cancel := ctx, context.CancelFunc(func() {})
		if call.Name == codeModeToolName {
			toolCtx, cancel = context.WithTimeout(ctx, codeModeTimeout(chatRunToolTimeout))
		} else if call.Name != "agent_run" {
			toolCtx, cancel = context.WithTimeout(ctx, chatRunToolTimeout)
		}
		defer cancel()
		if call.Name == codeModeToolName {
			provider := s.codeModeProvider(c.mcp, codeModeBuiltins(c.tools, func(name string) bool { return c.sources[name].kind == "builtin" }), codeModeExcludedByName(), chatRunToolTimeout)
			if c.sources["dev_read_file"].kind == "developer" || slices.ContainsFunc(c.tools, func(t service.Tool) bool { return isDeveloperMCPTool(t.Name) && c.sources[t.Name].kind == "developer" }) {
				exec := s.executeDeveloperTool
				if s.channelDeveloperExec != nil {
					exec = s.channelDeveloperExec
				}
				provider = withDeveloperCodeMode(provider, &codeModeDeveloper{MCPOnly: !c.setup.DeveloperTools, MCP: c.setup.DeveloperMCP, Project: c.developerProject, Space: c.developerSpace, Spaces: c.setup.DeveloperSpaces, Mode: c.developerMode, Approvals: c.developerApprovals}, exec, s.developerMCPToolList)
			}
			toolCtx = service.ContextWithCodeModeTools(toolCtx, provider)
		}
		return s.dispatchBuiltinTool(service.ContextWithBuiltinToolScope(toolCtx, func(name string) bool { return c.sources[name].kind == "builtin" }), call.Name, args)
	case "skill":
		if call.Name == chatRunStatus {
			id := strings.TrimSpace(stringArg(args, "run_id"))
			if id == "" {
				return "", errors.New("run_id is required")
			}
			return c.collectSkillRuns(ctx, []string{id})
		}
		background := stringArg(args, "run_mode") == "background"
		resp := s.runChatSkill(ctx, chatSkillRunRequest{
			Skill: stringArg(args, "skill_name"), Task: stringArg(args, "task"), Context: stringArg(args, "context"),
			Background: background, TraceID: c.traceID,
		})
		if resp.Error != "" {
			return resp.Result, errors.New(resp.Error)
		}
		if background {
			var started struct {
				RunID string `json:"run_id"`
			}
			if json.Unmarshal([]byte(resp.Result), &started) == nil && started.RunID != "" {
				c.mu.Lock()
				c.backgroundRuns = append(c.backgroundRuns, started.RunID)
				c.mu.Unlock()
			}
		}
		return resp.Result, nil
	case "developer":
		run := s.executeDeveloperTool
		if s.channelDeveloperExec != nil {
			run = s.channelDeveloperExec
		}
		// dev_add_mcp may have changed the selection since the run started.
		ctx = withDeveloperMCPSelection(ctx, c.setup.DeveloperMCP)
		result, err := run(ctx, call.Name, args, c.developerProject)
		if err != nil {
			return "", err
		}
		if result.MCPAdded != "" || result.MCPRemoved != "" {
			c.developerMCPChanged(ctx, result)
		}
		// A clone makes that project the conversation's, as on the page.
		if call.Name == "dev_clone" && result.Error == "" && result.Space == "" && result.Project != "" && result.Project != c.developerProject {
			c.developerProject = result.Project
			c.saveDeveloperProject(ctx)
		}
		return developerResultStoredText(result), nil
	case "goal":
		return c.updateGoal(ctx, args)
	case "artifact":
		return c.canvas.apply(call.Name, args), nil
	case "agent":
		return s.execChatAgentTool(ctx, c.owner, c.conversationID, c.developerProject, call.Name, args)
	case "subagent":
		return c.callSubagent(ctx, call, args)
	case "todo":
		if call.Name == chatRunTodoRead {
			data, _ := json.Marshal(map[string]any{"todos": c.todos})
			return string(data), nil
		}
		todos, ok := args["todos"].([]any)
		if !ok {
			return "", errors.New("todos must be an array")
		}
		c.todos = todos
		data, _ := json.Marshal(map[string]any{"success": true, "count": len(todos)})
		return string(data), nil
	}
	return "", fmt.Errorf("tool %q has no handler", call.Name)
}

// pendingArtifactsFromHistory recovers files delivered by tool results of
// the turn this run continues — after a question was answered, the turn's
// earlier steps already ran in a previous run. It scans back to the turn's
// start (the last user message or final answer) and collects from there.
// A turn that ended with a final answer already attached its own files.
func (c *chatRun) pendingArtifactsFromHistory() []chatArtifact {
	if n := len(c.history); n == 0 || c.history[n-1].Role != "tool" {
		return nil
	}
	start := 0
	for i := len(c.history) - 1; i >= 0; i-- {
		m := c.history[i]
		if m.Role == "user" || (m.Role == "assistant" && len(m.ToolCalls) == 0) {
			start = i + 1
			break
		}
	}
	saved := c.artifacts
	c.artifacts = nil
	for _, m := range c.history[start:] {
		if m.Role == "tool" {
			c.noteArtifacts(extractChatRunText(m.Content))
		}
	}
	found := c.artifacts
	c.artifacts = saved
	return found
}

func (c *chatRun) addArtifacts(artifacts ...chatArtifact) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.artifacts = append(c.artifacts, artifacts...)
}

func (c *chatRun) noteArtifacts(result string) {
	var parsed struct {
		Artifacts []chatArtifact `json:"artifacts"`
	}
	if json.Unmarshal([]byte(result), &parsed) != nil {
		return
	}
	for _, a := range parsed.Artifacts {
		if a.MediaID != "" && a.ContentType != "" {
			c.addArtifacts(a)
		}
	}
}

func (c *chatRun) unreportedRuns() []string {
	var out []string
	for _, id := range c.backgroundRuns {
		if !c.reportedRuns[id] {
			out = append(out, id)
		}
	}
	return out
}

// collectSkillRuns waits for background skill runs and renders their results
// in the browser loop's format.
func (c *chatRun) collectSkillRuns(ctx context.Context, ids []string) (string, error) {
	var out []string
	for _, id := range ids {
		run, err := c.server.backgroundSubagentForContext(ctx, id)
		if err != nil {
			return "", err
		}
		select {
		case <-run.done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		c.mu.Lock()
		if c.reportedRuns == nil {
			c.reportedRuns = map[string]bool{}
		}
		c.reportedRuns[id] = true
		c.mu.Unlock()
		run.mu.Lock()
		c.addArtifacts(run.Artifacts...)
		text := run.Result
		if run.Error != "" {
			text = "Error: " + run.Error
		}
		if text == "" {
			text = "(no result)"
		}
		var files strings.Builder
		if len(run.Artifacts) > 0 {
			files.WriteString("\nDelivered files (to show one, copy its markdown into your answer; never write a server path):\n")
			for _, a := range run.Artifacts {
				files.WriteString("- " + a.Name)
				if a.Markdown != "" {
					files.WriteString(": " + a.Markdown)
				}
				files.WriteString("\n")
			}
		}
		if run.ArtifactsNote != "" {
			files.WriteString("\n" + run.ArtifactsNote)
		}
		out = append(out, fmt.Sprintf("## %s (%s) — %s\n%s%s", run.AgentName, run.ID, run.Status, text, files.String()))
		run.mu.Unlock()
	}
	return strings.Join(out, "\n\n"), nil
}

// ChatRunStatusAPI handles GET /api/v1/chats/conversations/{id}/run: whether a
// run holds the conversation, and the live replay ID when it runs here.
func (s *Server) ChatRunStatusAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	runs, ok := s.store.(service.PlaygroundRunStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "background runs are unavailable")
		return
	}
	id := r.PathValue("id")
	run, err := runs.GetPlaygroundRun(r.Context(), owner, id)
	if err != nil {
		playgroundError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"run": run, "stream_id": s.activeReplayStream(chatRunStreams(r, owner, id))}, http.StatusOK)
}

// chatRunMaxPerOwner bounds one account's concurrent background runs per replica.
const chatRunMaxPerOwner = 4

func (s *Server) liveChatRuns(owner, workspace string) int {
	s.chatStreams.mu.Lock()
	defer s.chatStreams.mu.Unlock()
	live := 0
	for _, stream := range s.chatStreams.streams {
		stream.mu.Lock()
		if stream.kind == replayChatRun && !stream.done && stream.owner == owner && stream.workspace == workspace {
			live++
		}
		stream.mu.Unlock()
	}
	return live
}

func chatRunStreams(r *http.Request, owner, conversationID string) replayStreamMatch {
	principal, _ := service.AccessPrincipalFromContext(r.Context())
	return replayStreamMatch{kind: replayChatRun, session: conversationID, owner: owner, workspace: principal.WorkspaceID}
}

// CancelChatRunAPI handles DELETE /api/v1/chats/conversations/{id}/run. The
// owning replica stops at its next check; a local run stops at once.
func (s *Server) CancelChatRunAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	runs, ok := s.store.(service.PlaygroundRunStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "background runs are unavailable")
		return
	}
	id := r.PathValue("id")
	runID := r.URL.Query().Get("run_id")
	if len(runID) > 128 {
		nativeError(w, http.StatusBadRequest, "invalid run_id")
		return
	}
	if err := runs.CancelPlaygroundRun(r.Context(), owner, id, runID); err != nil {
		playgroundError(w, err)
		return
	}
	// A run on this replica stops at once; one elsewhere at its next check.
	if runID == "" {
		s.cancelReplayStreams(chatRunStreams(r, owner, id))
	} else if run, err := runs.GetPlaygroundRun(r.Context(), owner, id); err == nil && run != nil && run.ID == runID {
		s.cancelReplayStreams(chatRunStreams(r, owner, id))
	}
	w.WriteHeader(http.StatusNoContent)
}

// ChatRunStreamAPI handles GET/DELETE
// /api/v1/chats/conversations/{id}/streams/{stream}.
func (s *Server) ChatRunStreamAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	if r.Method == http.MethodDelete {
		s.CancelChatRunAPI(w, r)
		return
	}
	s.replayRunStream(w, r, chatRunStreams(r, owner, r.PathValue("id")))
}
