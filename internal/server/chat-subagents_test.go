package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func chatSubagentCall(s *Server, token, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/at/api/v1/chats/subagents"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-AT-Workspace-ID", service.DefaultWorkspaceID)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.server.ServeHTTP(w, r)
	return w
}

type chatSubagentView struct {
	Run    service.ChatSubagentRun     `json:"run"`
	Events []service.ChatSubagentEvent `json:"events"`
}

func waitChatSubagent(t *testing.T, s *Server, token, id string) chatSubagentView {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		w := chatSubagentCall(s, token, "GET", "/"+id+"?wait=5&until=done", "")
		if w.Code != 200 {
			t.Fatalf("status: %d %s", w.Code, w.Body)
		}
		var view chatSubagentView
		if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
			t.Fatal(err)
		}
		if service.ChatSubagentTerminal(view.Run.Status) {
			return view
		}
	}
	t.Fatal("subagent did not finish")
	return chatSubagentView{}
}

func TestChatSubagentGeneralRunsAndRecordsSteps(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{{ID: "call-1", Name: "current_time", Arguments: map[string]any{"timezone": "UTC"}}}, FinishReason: "tool_calls", Usage: service.Usage{PromptTokens: 1000, CacheReadTokens: 500, CompletionTokens: 100}},
		{Content: "The time is known.", FinishReason: "stop", Finished: true, Usage: service.Usage{PromptTokens: 2000, CompletionTokens: 50}},
		{Content: "Continued with context.", FinishReason: "stop", Finished: true},
	}}
	s, tokens, c := chatRunFixture(t, p)

	if w := chatSubagentCall(s, tokens[0], "POST", "", `{"agent":"general","description":"check time","prompt":"what time is it","conversation_id":"`+c.ID+`","model":"runprov/model","setup":{"builtin_tools":["current_time","agent_run"]}}`); w.Code != 200 {
		t.Fatalf("missing model accepted or start failed: %d %s", w.Code, w.Body)
	} else {
		var run service.ChatSubagentRun
		if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil {
			t.Fatal(err)
		}
		if run.AgentName != "general" || run.ConversationID != c.ID || run.Model != "runprov/model" {
			t.Fatalf("started: %+v", run)
		}
		view := waitChatSubagent(t, s, tokens[0], run.ID)
		if view.Run.Status != service.ChatSubagentCompleted || view.Run.Result != "The time is known." {
			t.Fatalf("outcome: %+v", view.Run)
		}
		// Both calls are on the run; without a price the cost is unknown, not zero.
		if got, want := view.Run.ChatSubagentUsage, (service.ChatSubagentUsage{ModelCalls: 2, UnpricedCalls: 2, InputTokens: 3500, OutputTokens: 150}); got != want {
			t.Fatalf("usage: %+v", got)
		}
		kinds := []string{}
		for _, e := range view.Events {
			kinds = append(kinds, e.Kind)
		}
		if strings.Join(kinds, ",") != "tool_call,tool_result,text" {
			t.Fatalf("steps: %v", kinds)
		}
		if args, _ := view.Events[0].Data["arguments"].(string); !strings.Contains(args, "UTC") {
			t.Fatalf("call arguments not recorded: %+v", view.Events[0])
		}
		// The general agent cannot start subagents of its own.
		for _, tool := range p.tools[0] {
			if tool.Name == "agent_run" {
				t.Fatal("general subagent was offered agent_run")
			}
		}
		if !strings.Contains(p.requests[0][0].Content.(string), "subagent") {
			t.Fatalf("general system prompt missing: %+v", p.requests[0][0])
		}

		// Another account cannot see it.
		if w := chatSubagentCall(s, tokens[1], "GET", "/"+run.ID, ""); w.Code != 404 {
			t.Fatalf("foreign read: %d %s", w.Code, w.Body)
		}
		if w := chatSubagentCall(s, tokens[1], "DELETE", "/"+run.ID, ""); w.Code != 404 {
			t.Fatalf("foreign cancel: %d %s", w.Code, w.Body)
		}

		// Listed with its conversation.
		w := chatSubagentCall(s, tokens[0], "GET", "?conversation_id="+c.ID, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), run.ID) {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}

		// Its report is claimed once; another account claims nothing.
		if w := chatSubagentCall(s, tokens[1], "POST", "/claim", `{"conversation_id":"`+c.ID+`"}`); w.Code != 200 || strings.Contains(w.Body.String(), run.ID) {
			t.Fatalf("foreign claim: %d %s", w.Code, w.Body)
		}
		if w := chatSubagentCall(s, tokens[0], "POST", "/claim", `{"conversation_id":"`+c.ID+`"}`); w.Code != 200 || !strings.Contains(w.Body.String(), run.ID) {
			t.Fatalf("claim: %d %s", w.Code, w.Body)
		}
		if w := chatSubagentCall(s, tokens[0], "POST", "/claim", `{"conversation_id":"`+c.ID+`"}`); w.Code != 200 || strings.Contains(w.Body.String(), run.ID) {
			t.Fatalf("claimed twice: %d %s", w.Code, w.Body)
		}

		// Continuing it replays its transcript.
		w = chatSubagentCall(s, tokens[0], "POST", "", `{"prompt":"and now?","session_id":"`+run.ID+`","model":"runprov/model"}`)
		if w.Code != 200 {
			t.Fatalf("continue: %d %s", w.Code, w.Body)
		}
		var next service.ChatSubagentRun
		_ = json.Unmarshal(w.Body.Bytes(), &next)
		if next.ContinuesRunID != run.ID {
			t.Fatalf("continuation not linked: %+v", next)
		}
		view = waitChatSubagent(t, s, tokens[0], next.ID)
		if view.Run.Result != "Continued with context." {
			t.Fatalf("continued outcome: %+v", view.Run)
		}
		last := p.requests[len(p.requests)-1]
		joined, _ := json.Marshal(last)
		if !strings.Contains(string(joined), "what time is it") || !strings.Contains(string(joined), "The time is known.") {
			t.Fatalf("continuation lost history: %s", joined)
		}
	}

	if w := chatSubagentCall(s, tokens[0], "POST", "", `{"prompt":"x"}`); w.Code != 400 {
		t.Fatalf("general without a model: %d %s", w.Code, w.Body)
	}
	if w := chatSubagentCall(s, tokens[0], "POST", "", `{"agent":"no-such-agent","prompt":"x","model":"runprov/model"}`); w.Code != 400 {
		t.Fatalf("unknown agent: %d %s", w.Code, w.Body)
	}
	if w := chatSubagentCall(s, tokens[0], "GET", "/agents", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"general"`) {
		t.Fatalf("agents: %d %s", w.Code, w.Body)
	}
}

func TestChatSubagentStop(t *testing.T) {
	p := &chatRunProvider{gate: make(chan struct{}), entered: make(chan struct{})}
	s, tokens, _ := chatRunFixture(t, p)
	w := chatSubagentCall(s, tokens[0], "POST", "", `{"prompt":"wait","model":"runprov/model"}`)
	if w.Code != 200 {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	var run service.ChatSubagentRun
	_ = json.Unmarshal(w.Body.Bytes(), &run)
	select {
	case <-p.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("model was not called")
	}
	if w := chatSubagentCall(s, tokens[0], "DELETE", "/"+run.ID, ""); w.Code != http.StatusNoContent {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	view := waitChatSubagent(t, s, tokens[0], run.ID)
	if view.Run.Status != service.ChatSubagentCancelled {
		t.Fatalf("stopped run: %+v", view.Run)
	}
}

func TestChatSubagentCallerLimits(t *testing.T) {
	p := &chatRunProvider{gate: make(chan struct{}), entered: make(chan struct{})}
	s, tokens, _ := chatRunFixture(t, p)
	for _, body := range []string{
		`{"prompt":"x","model":"runprov/model","timeout_seconds":-1}`,
		`{"prompt":"x","model":"runprov/model","timeout_seconds":999999999}`,
		`{"prompt":"x","model":"runprov/model","max_steps":-2}`,
	} {
		if w := chatSubagentCall(s, tokens[0], "POST", "", body); w.Code != 400 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	// A caller-set timeout stops the child.
	w := chatSubagentCall(s, tokens[0], "POST", "", `{"prompt":"wait","model":"runprov/model","timeout_seconds":1,"max_steps":3}`)
	if w.Code != 200 {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	var run service.ChatSubagentRun
	_ = json.Unmarshal(w.Body.Bytes(), &run)
	view := waitChatSubagent(t, s, tokens[0], run.ID)
	if view.Run.Status != service.ChatSubagentFailed || !strings.Contains(view.Run.Error, "timeout") {
		t.Fatalf("timed out run: %+v", view.Run)
	}
}
