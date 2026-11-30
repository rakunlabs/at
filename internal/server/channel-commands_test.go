package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func (sc *channelScenario) command(t *testing.T, body map[string]any) (int, service.ChannelMessage, service.ChannelMessage, string) {
	t.Helper()
	w := channelRequest(t, sc.browser, sc.f.s.ChannelCommandAPI, http.MethodPost, "/", body, map[string]string{"id": sc.ch.ID})
	var out struct {
		Message service.ChannelMessage `json:"message"`
		Run     service.ChannelMessage `json:"run"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out.Message, out.Run, w.Body.String()
}

// TestChannelThreadCommands: /summarize posts the command and the agent
// answers it in the thread with summary instructions; /retry sets the last
// answer aside and has the agent answer the same question again.
func TestChannelThreadCommands(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "lead", "other")
	sc.llm.scripts["ROLE=lead"] = []*service.LLMResponse{
		{Content: "First answer.", Finished: true},
		{Content: "- Decided: ship friday.", Finished: true},
		{Content: "Better answer.", Finished: true},
	}
	root, runs := sc.post(t, "@lead when do we ship?", "", "lead")
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	first := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if first.Content != "First answer." {
		t.Fatalf("first: %+v", first)
	}

	// Unknown commands and foreign agents are refused.
	if code, _, _, _ := sc.command(t, map[string]any{"command": "dance", "thread_root_id": root.ID}); code != http.StatusBadRequest {
		t.Fatalf("unknown command: %d", code)
	}
	if code, _, _, _ := sc.command(t, map[string]any{"command": "summarize", "thread_root_id": root.ID, "agent_id": "nope"}); code != http.StatusBadRequest {
		t.Fatalf("foreign agent: %d", code)
	}

	// Summarize: the agent that answered in the thread is chosen.
	code, msg, run, body := sc.command(t, map[string]any{"command": "summarize", "thread_root_id": root.ID, "focus": "the date"})
	if code != http.StatusCreated || msg.Content != "/summarize the date" || msg.ThreadRootID != root.ID || run.AuthorID != sc.agents["lead"].ID || run.ThreadRootID != root.ID {
		t.Fatalf("summarize: %d %s", code, body)
	}
	summary := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, run.ID)
	if summary.Status != service.ChannelMessagePosted || summary.Content != "- Decided: ship friday." {
		t.Fatalf("summary: %+v", summary)
	}
	sc.llm.mu.Lock()
	prompt := ""
	for _, m := range sc.llm.last["ROLE=lead"] {
		if s, ok := m.Content.(string); ok && m.Role == "system" {
			prompt = s
		}
	}
	sc.llm.mu.Unlock()
	if !strings.Contains(prompt, "/summarize") {
		t.Fatal("summary run did not get the summarize instructions")
	}

	// Retry: the latest answer (the summary) is set aside and the command
	// message that asked for it is answered again.
	code, trigger, run, body := sc.command(t, map[string]any{"command": "retry", "thread_root_id": root.ID})
	if code != http.StatusCreated || trigger.ID != msg.ID || run.AuthorID != sc.agents["lead"].ID {
		t.Fatalf("retry: %d %s", code, body)
	}
	if old, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, summary.ID); old.DeletedAt == "" {
		t.Fatal("retried answer was not set aside")
	}
	if again := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, run.ID); again.Content != "Better answer." {
		t.Fatalf("retried answer: %+v", again)
	}

	// Several agents and nobody answered in the timeline: name one.
	if code, _, _, _ := sc.command(t, map[string]any{"command": "summarize"}); code != http.StatusBadRequest {
		t.Fatalf("ambiguous agent: %d", code)
	}
	// Nothing to retry for an agent that never answered.
	if code, _, _, _ := sc.command(t, map[string]any{"command": "retry", "thread_root_id": root.ID, "agent_id": sc.agents["other"].ID}); code != http.StatusBadRequest {
		t.Fatalf("retry without answer: %d", code)
	}
	// In a channel, answers live in threads: a timeline retry says so.
	if code, _, _, body := sc.command(t, map[string]any{"command": "retry", "agent_id": sc.agents["lead"].ID}); code != http.StatusBadRequest || !strings.Contains(body, "thread") {
		t.Fatalf("timeline retry: %d %s", code, body)
	}
	// Another member who neither asked nor owns the channel cannot retry,
	// and the answer stays.
	plain, err := sc.f.store.CreateAuthUser(t.Context(), service.AuthUser{Username: "plain-member"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.f.store.SetWorkspaceMember(sc.f.ctx, service.WorkspaceMembership{WorkspaceID: sc.f.workspace, UserID: plain.ID, Role: "member", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: plain.ID}}); err != nil {
		t.Fatal(err)
	}
	member, _, err := sc.f.store.ResolveWorkspaceAccess(t.Context(), sc.f.workspace, plain.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	w := channelRequest(t, service.WithAccessPrincipal(t.Context(), member), sc.f.s.ChannelCommandAPI, http.MethodPost, "/", map[string]any{"command": "retry", "thread_root_id": root.ID}, map[string]string{"id": sc.ch.ID})
	if w.Code != http.StatusForbidden {
		t.Fatalf("member retried someone else's answer: %d %s", w.Code, w.Body.String())
	}
	if kept, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, run.ID); kept.DeletedAt != "" {
		t.Fatal("refused retry deleted the answer")
	}
	// An archived channel refuses retry and keeps the answer.
	if _, err := sc.f.store.ArchiveChannel(sc.browser, sc.ch.ID, true); err != nil {
		t.Fatal(err)
	}
	if code, _, _, _ := sc.command(t, map[string]any{"command": "retry", "thread_root_id": root.ID}); code != http.StatusConflict {
		t.Fatalf("archived retry: %d", code)
	}
	if kept, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, run.ID); kept.DeletedAt != "" {
		t.Fatal("archived retry deleted the answer")
	}
}

func TestChannelLatestAnswer(t *testing.T) {
	conv := []service.ChannelMessage{
		{ID: "1", AuthorKind: service.ChannelMemberUser, AuthorID: "u"},
		{ID: "2", AuthorKind: service.ChannelMemberAgent, AuthorID: "a", Status: service.ChannelMessagePosted},
		{ID: "3", AuthorKind: service.ChannelMemberUser, AuthorID: "u"},
		{ID: "4", AuthorKind: service.ChannelMemberAgent, AuthorID: "a", Status: service.ChannelMessagePassed},
		{ID: "5", AuthorKind: service.ChannelMemberAgent, AuthorID: "b", Status: service.ChannelMessagePosted},
	}
	if answer := channelLatestAnswer(conv, "a"); answer == nil || answer.ID != "2" {
		t.Fatalf("got %+v", answer)
	}
	if answer := channelLatestAnswer(conv, "c"); answer != nil {
		t.Fatal("found an answer of an agent that never answered")
	}
}
