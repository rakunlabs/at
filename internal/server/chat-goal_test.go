package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func chatGoalFixture(t *testing.T, responses ...*service.LLMResponse) (*chatRunProvider, string, chatGoal) {
	t.Helper()
	p := &chatRunProvider{responses: responses}
	s, tokens, c := chatRunFixture(t, p)
	if w := playgroundRequest(s, tokens[0], "PATCH", "/"+c.ID, `{"config":{"background":true,"goal":{"text":"Ship it","status":"active"}}}`); w.Code != 200 {
		t.Fatalf("config: %d %s", w.Code, w.Body)
	}
	body := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, nil).Body.String()
	var stored service.PlaygroundConversation
	if err := json.Unmarshal(playgroundRequest(s, tokens[0], "GET", "/"+c.ID, "").Body.Bytes(), &stored); err != nil {
		t.Fatal(err)
	}
	return p, body, *chatRunSetupFromConfig(stored.Config).Goal
}

func TestChatGoalRunsUntilComplete(t *testing.T) {
	p, body, goal := chatGoalFixture(t,
		&service.LLMResponse{Content: "Half way", FinishReason: "stop", Finished: true},
		&service.LLMResponse{ToolCalls: []service.ToolCall{{ID: "g", Name: chatGoalTool, Arguments: map[string]any{"status": "complete", "summary": "tests pass"}}}, FinishReason: "tool_calls"},
		&service.LLMResponse{Content: "All done", FinishReason: "stop", Finished: true},
	)
	if len(p.requests) != 3 || goal.Status != chatGoalComplete || goal.Note != "tests pass" {
		t.Fatalf("%d calls, goal %+v: %s", len(p.requests), goal, body)
	}
	first, _ := json.Marshal(p.requests[0])
	second, _ := json.Marshal(p.requests[1])
	if !strings.Contains(string(first), "Ship it") || !strings.Contains(string(second), "goal-reminder") {
		t.Fatalf("goal missing from the requests: %s", second)
	}
}

func TestChatGoalPausesWithoutProgress(t *testing.T) {
	talk := &service.LLMResponse{Content: "Thinking", FinishReason: "stop", Finished: true}
	p, _, goal := chatGoalFixture(t, talk, talk, talk, talk, talk, talk)
	if len(p.requests) != chatGoalIdleMax+1 || goal.Status != chatGoalPaused {
		t.Fatalf("%d calls, goal %+v", len(p.requests), goal)
	}
}
