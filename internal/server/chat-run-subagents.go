package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// The Chats `subagent` tool in background runs. Children are the same
// chat_subagent_runs the page starts (startChatSubagent), so the page lists,
// opens and stops them identically. Result and report texts mirror
// helper/chat-subagents.ts, which also parses them back for display.

const chatSubagentReportOpen = "<subagent-report"

func chatSubagentToolDefinition(agents []chatSubagentAgentEntry) service.Tool {
	names := make([]string, 0, len(agents))
	var catalog []string
	for _, a := range agents {
		names = append(names, a.Name)
		description := strings.Join(strings.Fields(a.Description), " ")
		if description == "" {
			description = "(no description)"
		}
		if len(description) > 300 {
			description = description[:300]
		}
		catalog = append(catalog, "- "+a.Name+": "+description)
	}
	return service.Tool{
		Name: chatRunSubagent,
		Description: strings.Join([]string{
			"Spawns an agent in a child session to work on the specified task.",
			"The output includes a session_id you can pass back later to continue that specific conversation with the subagent.",
			"New child sessions start with fresh context, so include all relevant context and instructions when you don't pass a session_id.",
			"Foreground (default) runs the subagent to completion and returns its final response.",
			"Background mode (background=true) launches it asynchronously and returns immediately; you are notified when it finishes.",
			"Use background for independent work that can run while you continue elsewhere; start several in one step to run them in parallel.",
			"",
			"Available agents:",
			strings.Join(catalog, "\n"),
		}, "\n"),
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"agent":           map[string]any{"type": "string", "enum": names, "description": "The agent to use for this task."},
				"description":     map[string]any{"type": "string", "description": "A short 3-5 word label for the task, displayed to the user"},
				"prompt":          map[string]any{"type": "string", "description": "The task for the subagent to perform"},
				"session_id":      map[string]any{"type": "string", "description": "Continue a previous subagent conversation by passing its session_id. Calls without a session_id start a new conversation."},
				"background":      map[string]any{"type": "boolean", "description": "Run the subagent in the background and return immediately. You will be notified when it completes. DO NOT sleep, poll, or proactively check on its progress."},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 0, "description": "Optional. Stop the subagent after this many seconds. Omit (or 0) for no time limit; set it only when the task must finish within a known time."},
				"max_steps":       map[string]any{"type": "integer", "minimum": 1, "description": "Optional. The subagent's budget of model/tool steps. Omit to use the default; raise it for long, many-step tasks."},
			},
			"required": []string{"agent", "description", "prompt"},
		},
	}
}

func chatRunIntArg(args map[string]any, key string) int {
	if v, ok := args[key].(float64); ok && v > 0 && v == float64(int(v)) {
		return int(v)
	}
	return 0
}

// callSubagent starts a child the way the page does; foreground waits for
// its final reply, background returns at once. The run does not wait for a
// background child: its report starts a new run when it finishes
// (watchChatSubagentReports), as OpenCode notifies the session.
func (c *chatRun) callSubagent(ctx context.Context, call service.ToolCall, args map[string]any) (string, error) {
	s := c.server
	prompt := strings.TrimSpace(stringArg(args, "prompt"))
	if prompt == "" {
		return "", errors.New("prompt is required")
	}
	agent := stringArg(args, "agent")
	if agent == "" {
		agent = chatSubagentGeneral
	}
	var builtins []string
	for name, source := range c.sources {
		if source.kind == "builtin" {
			builtins = append(builtins, name)
		}
	}
	req := chatSubagentRequest{
		Agent: agent, Description: stringArg(args, "description"), Prompt: prompt,
		SessionID:      strings.TrimSpace(stringArg(args, "session_id")),
		ConversationID: c.conversationID, TraceID: c.traceID, Model: c.providerKey + "/" + c.model,
		TimeoutSeconds: chatRunIntArg(args, "timeout_seconds"), MaxSteps: chatRunIntArg(args, "max_steps"),
		Setup: chatSubagentSetup{
			ReasoningEffort: c.setup.ReasoningEffort, MCPSets: c.setup.MCPSets, Skills: c.setup.Skills,
			BuiltinTools: builtins, MCPCodeMode: c.setup.MCPCodeMode, MaxIterations: c.setup.MaxIterations,
		},
	}
	if len(req.Prompt) > chatSubagentPromptMax {
		return "", errors.New("prompt is too long")
	}
	run, err := s.startChatSubagent(contextWithSubagentProgress(ctx, nil), c.subagentStore, c.owner, c.workspaceID, req)
	if err != nil {
		if errors.Is(err, service.ErrChatSubagentNotFound) {
			return "", errors.New("session_id does not name a subagent run of yours")
		}
		return "", err
	}
	if args["background"] == true {
		c.server.watchChatSubagentReport(c.base, c.subagentStore, c.owner, c.workspaceID, c.conversationID, run.ID)
		return chatSubagentStartedResult(run), nil
	}
	final, err := c.waitSubagent(ctx, run.ID, call.ID)
	if err != nil {
		return "", err
	}
	c.noteSubagentArtifacts(final)
	if err := c.subagentStore.MarkChatSubagentRunsReported(context.WithoutCancel(ctx), c.owner, c.workspaceID, []string{run.ID}); err != nil {
		c.events.send(map[string]any{"type": "tool_progress", "tool_call_id": call.ID, "content": "could not mark the subagent reported"})
	}
	return chatSubagentForegroundResult(final), nil
}

// waitSubagent waits for one child. Stopping the run stops the child too,
// as Stop on the page does.
func (c *chatRun) waitSubagent(ctx context.Context, id, callID string) (*service.ChatSubagentRun, error) {
	activity := ""
	run, err := c.server.waitChatSubagent(ctx, c.subagentStore, c.owner, c.workspaceID, id, func(run *service.ChatSubagentRun) {
		if run.Activity != "" && run.Activity != activity {
			activity = run.Activity
			c.events.send(map[string]any{"type": "tool_progress", "tool_call_id": callID, "content": chatSubagentTitle(run.AgentName) + ": " + activity})
		}
	})
	if err != nil && ctx.Err() != nil {
		c.server.stopChatSubagent(context.WithoutCancel(ctx), c.subagentStore, c.owner, c.workspaceID, id)
	}
	return run, err
}

// claimSubagentReport takes the conversation's finished, unreported children
// (on any replica, exactly once) and builds the report the model continues
// from, listing the ones still running. "" when none finished.
func (c *chatRun) claimSubagentReport(ctx context.Context) (string, error) {
	if c.subagentStore == nil {
		return "", nil
	}
	finished, err := c.subagentStore.ClaimChatSubagentReports(context.WithoutCancel(ctx), c.owner, c.workspaceID, c.conversationID, nil)
	if err != nil || len(finished) == 0 {
		return "", err
	}
	running := c.server.openChatSubagents(ctx, c.subagentStore, c.owner, c.workspaceID, c.conversationID)
	finishedRuns := make([]*service.ChatSubagentRun, 0, len(finished))
	for i := range finished {
		c.noteSubagentArtifacts(&finished[i])
		finishedRuns = append(finishedRuns, &finished[i])
	}
	return chatSubagentBackgroundReport(finishedRuns, running), nil
}

// openChatSubagents lists the conversation's children that are still
// running and not reported.
func (s *Server) openChatSubagents(ctx context.Context, store service.ChatSubagentStorer, owner, workspaceID, conversationID string) []*service.ChatSubagentRun {
	runs, err := store.ListChatSubagentRuns(ctx, owner, workspaceID, conversationID, nil)
	if err != nil {
		return nil
	}
	var open []*service.ChatSubagentRun
	for i := range runs {
		if !runs[i].Reported && !service.ChatSubagentTerminal(runs[i].Status) {
			open = append(open, &runs[i])
		}
	}
	return open
}

// chatSubagentResumeAttempts × chatSubagentResumeRetry bounds how long a
// finished child waits for the conversation's current run to end before its
// report is left for the next turn.
const (
	chatSubagentResumeAttempts = 100
	chatSubagentResumeRetry    = 3 * time.Second
)

// watchChatSubagentReport waits for a background child of a background-run
// conversation and, when it finishes, starts a run that delivers its report
// (OpenCode resumes the session the same way). The turn that started it has
// usually ended by then; a run still answering the conversation claims the
// report itself at its next step, so this only waits for it to end. Process
// local: after a restart the report is delivered by the next turn.
func (s *Server) watchChatSubagentReport(base context.Context, store service.ChatSubagentStorer, owner, workspaceID, conversationID, id string) {
	if base == nil || store == nil || conversationID == "" {
		return
	}
	go func() {
		ctx := context.Background()
		if s.ctx != nil {
			ctx = s.ctx
		}
		if _, err := s.waitChatSubagent(ctx, store, owner, workspaceID, id, nil); err != nil {
			return
		}
		s.resumeChatForSubagents(ctx, base, store, owner, workspaceID, conversationID)
	}()
}

// resumeChatForSubagents starts a report run once nothing answers the
// conversation, while it is in background mode and reports are unclaimed.
func (s *Server) resumeChatForSubagents(ctx context.Context, base context.Context, store service.ChatSubagentStorer, owner, workspaceID, conversationID string) {
	playground, ok := s.store.(service.PlaygroundStorer)
	runs, ok2 := s.store.(service.PlaygroundRunStorer)
	if !ok || !ok2 {
		return
	}
	for attempt := 0; attempt < chatSubagentResumeAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(chatSubagentResumeRetry):
			}
		}
		pending, err := store.ListChatSubagentRuns(ctx, owner, workspaceID, conversationID, nil)
		if err != nil {
			continue
		}
		unreported := false
		for _, run := range pending {
			if !run.Reported && service.ChatSubagentTerminal(run.Status) {
				unreported = true
				break
			}
		}
		if !unreported {
			return
		}
		conversation, err := playground.GetPlaygroundConversation(ctx, owner, conversationID)
		if err != nil {
			return
		}
		if background, _ := conversation.Config["background"].(bool); !background {
			// The page answers this conversation; it reports when it is open,
			// otherwise the next turn does.
			return
		}
		if active, err := runs.GetPlaygroundRun(ctx, owner, conversationID); err != nil || (active != nil && !active.Stale) {
			continue
		}
		if s.startSubagentReportRun(base, owner, workspaceID, conversationID) {
			return
		}
	}
}

// startSubagentReportRun runs the conversation like POST …/run with trigger
// "subagent", as the person who started the turn: their identity is admitted
// again from scratch. Its events are replayable like any run's.
func (s *Server) startSubagentReportRun(base context.Context, owner, workspaceID, conversationID string) bool {
	body := `{"trigger":"` + chatRunTriggerSubagent + `"}`
	request, err := http.NewRequestWithContext(base, http.MethodPost, "/", strings.NewReader(body))
	if err != nil {
		return false
	}
	request.SetPathValue("id", conversationID)
	request.Header.Set("Content-Type", "application/json")
	request.ContentLength = int64(len(body))
	stream, _, _ := s.launchReplayStream(base, owner, workspaceID, ulid.Make().String(), conversationID, replayChatRun, func(ctx context.Context, w http.ResponseWriter) {
		s.runChatConversation(w, request.WithContext(ctx))
	})
	return stream != nil
}

func (c *chatRun) noteSubagentArtifacts(run *service.ChatSubagentRun) {
	if run == nil || len(run.Artifacts) == 0 {
		return
	}
	var artifacts []chatArtifact
	if json.Unmarshal(run.Artifacts, &artifacts) != nil {
		return
	}
	for _, a := range artifacts {
		if a.MediaID != "" && a.ContentType != "" {
			c.artifacts = append(c.artifacts, a)
		}
	}
}

func chatSubagentTitle(name string) string {
	if name == "" {
		name = "agent"
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

func chatSubagentStartedResult(run *service.ChatSubagentRun) string {
	return strings.Join([]string{
		fmt.Sprintf("The subagent is working in the background (session_id: %s). You will be notified automatically when it finishes.", run.ID),
		"DO NOT sleep, poll for progress, ask the subagent for status, or duplicate this subagent's work; avoid working with the same files or topics it is using.",
		"Work on non-overlapping tasks, or briefly tell the user what you launched and end your response.",
	}, "\n")
}

func chatSubagentArtifactLines(run *service.ChatSubagentRun) string {
	var artifacts []chatArtifact
	if len(run.Artifacts) > 0 {
		_ = json.Unmarshal(run.Artifacts, &artifacts)
	}
	var b strings.Builder
	if len(artifacts) > 0 {
		b.WriteString("\nDelivered files (to show one, copy its markdown into your answer; never write a server path):\n")
		lines := make([]string, 0, len(artifacts))
		for _, a := range artifacts {
			line := "- " + a.Name
			if a.Markdown != "" {
				line += ": " + a.Markdown
			}
			lines = append(lines, line)
		}
		b.WriteString(strings.Join(lines, "\n"))
	}
	if run.ArtifactsNote != "" {
		b.WriteString("\n" + run.ArtifactsNote)
	}
	return b.String()
}

func chatSubagentForegroundResult(run *service.ChatSubagentRun) string {
	switch run.Status {
	case service.ChatSubagentCompleted:
		result := run.Result
		if result == "" {
			result = "(no reply)"
		}
		return fmt.Sprintf("session_id: %s\n\n%s%s", run.ID, result, chatSubagentArtifactLines(run))
	case service.ChatSubagentCancelled:
		return fmt.Sprintf("Error: subagent cancelled (session_id: %s)", run.ID)
	}
	message := run.Error
	if message == "" {
		message = "unknown error"
	}
	return fmt.Sprintf("Error: subagent failed (session_id: %s): %s", run.ID, message)
}

var chatSubagentAttrReplacer = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;", "\n", " ")

// chatSubagentBackgroundReport is the user message that tells the model
// background children finished; the page renders it as compact lines.
func chatSubagentBackgroundReport(finished, running []*service.ChatSubagentRun) string {
	blocks := make([]string, 0, len(finished))
	for _, run := range finished {
		var body string
		switch run.Status {
		case service.ChatSubagentCompleted:
			body = run.Result
			if body == "" {
				body = "(no reply)"
			}
			body += chatSubagentArtifactLines(run)
		case service.ChatSubagentCancelled:
			body = "Cancelled before it finished."
		default:
			message := run.Error
			if message == "" {
				message = "unknown error"
			}
			body = "Error: " + message
		}
		blocks = append(blocks, fmt.Sprintf(`%s id="%s" agent="%s" status="%s" description="%s">`+"\n%s\n</subagent-report>",
			chatSubagentReportOpen, chatSubagentAttrReplacer.Replace(run.ID), chatSubagentAttrReplacer.Replace(run.AgentName),
			run.Status, chatSubagentAttrReplacer.Replace(run.Description), body))
	}
	still := ""
	if len(running) > 0 {
		lines := make([]string, 0, len(running))
		for _, run := range running {
			lines = append(lines, fmt.Sprintf("- %s (session_id: %s): %s", run.AgentName, run.ID, run.Description))
		}
		still = "\n\nBackground work still running:\n" + strings.Join(lines, "\n") + "\nYou will be notified when it finishes."
	}
	return strings.Join(blocks, "\n\n") + still + "\n\nContinue with these results."
}
