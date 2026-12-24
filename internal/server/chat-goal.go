package server

import (
	"context"
	"errors"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// A conversation's goal (/goal) in background runs: the run keeps going until
// the model marks it complete or blocked. Texts and limits mirror
// _ui/src/lib/helper/chat-goal.ts, which does the same in the page's loop.

const (
	chatGoalTool         = "goal_update"
	chatGoalTextMax      = 4000
	chatGoalDefaultSteps = 500
	chatGoalIdleMax      = 3

	chatGoalActive   = "active"
	chatGoalPaused   = "paused"
	chatGoalComplete = "complete"
	chatGoalBlocked  = "blocked"

	chatGoalReminder = "<goal-reminder>\nThe goal is not marked complete yet. Continue with the next step now. When everything it asks for is done and checked, call goal_update with status \"complete\"; if you cannot go on without the user, call it with status \"blocked\".\n</goal-reminder>"
)

// chatGoal is config.goal of a conversation.
type chatGoal struct {
	Text   string `json:"text"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

func (g *chatGoal) active() bool {
	return g != nil && g.Status == chatGoalActive && strings.TrimSpace(g.Text) != ""
}

func chatGoalPrompt(g *chatGoal) string {
	return "## Goal\n\nThe user set a goal for this conversation. Keep working until it is reached; do not stop to report progress or ask whether to continue.\n\n<goal>\n" + g.Text + "\n</goal>\n\nBefore calling goal_update with status \"complete\", check the result (run the tests, read the output, look at the file) and name the evidence in the summary. Use status \"blocked\" only when you need something from the user that you cannot find out or decide yourself."
}

func chatGoalToolDefinition() service.Tool {
	return service.Tool{
		Name:        chatGoalTool,
		Description: "Report the state of the conversation's goal. complete: everything it asks for is done and checked. blocked: you cannot continue without the user. Do not call it for progress updates.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status":  map[string]any{"type": "string", "enum": []string{chatGoalComplete, chatGoalBlocked}},
				"summary": map[string]any{"type": "string", "description": "complete: what was done and how it was checked. blocked: what you need from the user."},
			},
			"required": []string{"status", "summary"},
		},
	}
}

// refreshGoal adopts what the person changed on the page while the run works.
func (c *chatRun) refreshGoal(ctx context.Context) {
	conversation, err := c.store.GetPlaygroundConversation(ctx, c.owner, c.conversationID)
	if err != nil {
		return
	}
	c.setup.Goal = chatRunSetupFromConfig(conversation.Config).Goal
}

func (c *chatRun) setGoal(ctx context.Context, status, note string) {
	goal := *c.setup.Goal
	goal.Status, goal.Note = status, note
	c.setup.Goal = &goal
	c.saveConfig(ctx, map[string]any{"goal": goal})
	c.events.send(map[string]any{"type": "goal", "goal": goal})
}

func (c *chatRun) updateGoal(ctx context.Context, args map[string]any) (string, error) {
	status, summary := stringArg(args, "status"), strings.TrimSpace(stringArg(args, "summary"))
	if status != chatGoalComplete && status != chatGoalBlocked {
		return "", errors.New(`status must be "complete" or "blocked"`)
	}
	if summary == "" {
		return "", errors.New("summary is required")
	}
	c.refreshGoal(ctx)
	if c.setup.Goal == nil {
		return "", errors.New("the user removed the goal")
	}
	if len(summary) > chatGoalTextMax {
		summary = strings.ToValidUTF8(summary[:chatGoalTextMax], "")
	}
	c.setGoal(ctx, status, summary)
	return "Goal marked " + status + ". Now give the user your final answer.", nil
}

// continueGoal reminds the model of an unfinished goal instead of ending the
// run. Running subagents end it normally: their report starts the next run.
func (c *chatRun) continueGoal(ctx context.Context) (bool, error) {
	if !c.setup.Goal.active() {
		return false, nil
	}
	c.refreshGoal(ctx)
	if !c.setup.Goal.active() {
		return false, nil
	}
	if c.subagentStore != nil && len(c.server.openChatSubagents(ctx, c.subagentStore, c.owner, c.workspaceID, c.conversationID)) > 0 {
		return false, nil
	}
	if c.goalIdle >= chatGoalIdleMax {
		c.setGoal(ctx, chatGoalPaused, "Paused: the model stopped making progress.")
		return false, nil
	}
	c.goalIdle++
	return true, c.appendUser(ctx, chatGoalReminder)
}
