package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// TestChannelAskAgent: a mentioned agent privately asks another agent of the
// channel; nothing is posted for the consultant, the consultant gets only
// the supplied text, and the answer records who was asked.
func TestChannelAskAgent(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "lead", "critic")
	outsider, err := sc.f.store.CreateAgent(sc.f.ctx, service.Agent{Name: "outsider", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=outsider"}})
	if err != nil {
		t.Fatal(err)
	}
	critic := sc.agents["critic"].ID
	// Like consult_agent, asking an agent is a delegation the workspace
	// policy must allow.
	allowChannelTools(t, sc, "task_list", "delegate:"+critic+":"+channelConsultToolName)
	sc.llm.scripts["ROLE=lead"] = []*service.LLMResponse{
		// A consultant outside the channel is refused.
		{ToolCalls: []service.ToolCall{{ID: "c0", Name: channelConsultToolName, Arguments: map[string]any{"agent_id": outsider.ID, "question": "hi"}}}},
		{ToolCalls: []service.ToolCall{{ID: "c1", Name: channelConsultToolName, Arguments: map[string]any{"agent_id": critic, "question": "Is this plan risky?", "context": "Plan: ship on Friday."}}}},
		{Content: "Shipping Friday is fine, with a rollback ready.", Finished: true},
	}
	sc.llm.scripts["ROLE=critic"] = []*service.LLMResponse{{Content: "Risky only without a rollback.", Finished: true}}

	_, runs := sc.post(t, "@lead should we ship?", "", "lead")
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	answer := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if answer.Status != service.ChannelMessagePosted || len(answer.Referenced) != 1 || answer.Referenced[0].ID != critic {
		t.Fatalf("answer: %+v", answer)
	}
	sc.llm.mu.Lock()
	defer sc.llm.mu.Unlock()
	if sc.llm.calls["ROLE=outsider"] != 0 {
		t.Fatal("an agent outside the channel was consulted")
	}
	if sc.llm.calls["ROLE=critic"] != 1 {
		t.Fatalf("critic calls: %d", sc.llm.calls["ROLE=critic"])
	}
	if len(sc.llm.tools["ROLE=critic"]) != 0 {
		t.Fatal("the consultant was given tools")
	}
	var seen []string
	for _, m := range sc.llm.last["ROLE=critic"] {
		if text, ok := m.Content.(string); ok {
			seen = append(seen, text)
		}
	}
	joined := strings.Join(seen, "\n")
	if !strings.Contains(joined, "Plan: ship on Friday.") || strings.Contains(joined, "should we ship") {
		t.Fatalf("consultant saw: %s", joined)
	}
	var leadTools []string
	for _, tool := range sc.llm.tools["ROLE=lead"] {
		leadTools = append(leadTools, tool.Name)
	}
	if !slices.Contains(leadTools, channelConsultToolName) {
		t.Fatalf("lead tools: %v", leadTools)
	}
	// The consultant posted nothing of its own.
	msgs, _ := sc.f.store.ListChannelMessages(sc.browser, sc.ch.ID, service.ChannelMessageQuery{Limit: 100})
	for _, m := range msgs {
		if m.AuthorID == critic {
			t.Fatalf("consultant posted: %+v", m)
		}
	}
}

func TestChannelAgentLocks(t *testing.T) {
	var l channelAgentLocks
	release, err := l.acquire(t.Context(), "c/a")
	if err != nil {
		t.Fatal(err)
	}
	// A second waiter honours cancellation instead of blocking forever.
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := l.acquire(ctx, "c/a"); err == nil {
		t.Fatal("acquired a held lock")
	}
	// Another key is independent.
	other, err := l.acquire(t.Context(), "c/b")
	if err != nil {
		t.Fatal(err)
	}
	other()
	got := make(chan struct{})
	go func() {
		r, err := l.acquire(t.Context(), "c/a")
		if err == nil {
			r()
		}
		close(got)
	}()
	release()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("waiter not woken after release")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.locks) != 0 {
		t.Fatalf("idle locks kept: %d", len(l.locks))
	}
}

func allowChannelTools(t *testing.T, sc *channelScenario, tools ...string) {
	t.Helper()
	admin, _ := service.AccessPrincipalFromContext(sc.f.ctx)
	ctx := service.WithAccessPrincipal(t.Context(), admin)
	policy, err := sc.f.store.GetExecutionPolicy(ctx, sc.f.workspace)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"mode": "trusted_host", "version": policy.Version, "allowed_tools": tools})
	req := httptest.NewRequest(http.MethodPut, "/execution-policy", bytes.NewReader(body)).WithContext(ctx)
	req.SetPathValue("workspace", sc.f.workspace)
	w := httptest.NewRecorder()
	sc.f.s.RuntimeExecutionPolicyAPI(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("policy: %d %s", w.Code, w.Body.String())
	}
}

// TestChannelAskAgentNeedsPolicy: without the delegation in the workspace
// policy the tool is not offered at all.
func TestChannelAskAgentNeedsPolicy(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "lead", "critic")
	sc.llm.scripts["ROLE=lead"] = []*service.LLMResponse{{Content: "ok", Finished: true}}
	_, runs := sc.post(t, "@lead hi", "", "lead")
	waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if sc.llm.offered("ROLE=lead", channelConsultToolName) {
		t.Fatal("ask_agent offered without policy permission")
	}
}
