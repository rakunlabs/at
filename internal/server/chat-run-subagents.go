package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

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
// its final reply, background returns at once and is reported later.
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
		c.turnSubagents = append(c.turnSubagents, run.ID)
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

// awaitSubagentReport waits for the next background child of this run to
// finish and builds the report the model continues from.
func (c *chatRun) awaitSubagentReport(ctx context.Context) (string, error) {
	c.events.send(map[string]any{"type": "tool_progress", "content": "waiting for background subagents to finish"})
	type outcome struct {
		run *service.ChatSubagentRun
		err error
	}
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan outcome, len(c.turnSubagents))
	for _, id := range c.turnSubagents {
		go func(id string) {
			run, err := c.server.waitChatSubagent(waitCtx, c.subagentStore, c.owner, c.workspaceID, id, nil)
			results <- outcome{run, err}
		}(id)
	}
	var first outcome
	select {
	case first = <-results:
	case <-ctx.Done():
		for _, id := range c.turnSubagents {
			c.server.stopChatSubagent(context.WithoutCancel(ctx), c.subagentStore, c.owner, c.workspaceID, id)
		}
		return "", ctx.Err()
	}
	if first.err != nil {
		return "", first.err
	}
	cancel()
	// Others that are already final join the same report.
	finished := []*service.ChatSubagentRun{first.run}
	var running []*service.ChatSubagentRun
	for _, id := range c.turnSubagents {
		if id == first.run.ID {
			continue
		}
		run, err := c.subagentStore.GetChatSubagentRun(ctx, c.owner, c.workspaceID, id)
		if err != nil {
			return "", err
		}
		if service.ChatSubagentTerminal(run.Status) {
			finished = append(finished, run)
		} else {
			running = append(running, run)
		}
	}
	ids := make([]string, 0, len(finished))
	for _, run := range finished {
		ids = append(ids, run.ID)
		c.noteSubagentArtifacts(run)
	}
	c.turnSubagents = c.turnSubagents[:0]
	for _, run := range running {
		c.turnSubagents = append(c.turnSubagents, run.ID)
	}
	_ = c.subagentStore.MarkChatSubagentRunsReported(context.WithoutCancel(ctx), c.owner, c.workspaceID, ids)
	return chatSubagentBackgroundReport(finished, running), nil
}

// adoptOpenSubagents picks up background children of the turn this run
// continues (after a question or a command approval ended the previous run),
// so their reports still reach the model.
func (c *chatRun) adoptOpenSubagents(ctx context.Context) {
	if c.subagentStore == nil || len(c.history) == 0 || c.history[len(c.history)-1].Role != "tool" {
		return
	}
	runs, err := c.subagentStore.ListChatSubagentRuns(ctx, c.owner, c.workspaceID, c.conversationID, nil)
	if err != nil {
		return
	}
	for _, run := range runs {
		if !run.Reported {
			c.turnSubagents = append(c.turnSubagents, run.ID)
		}
	}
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
