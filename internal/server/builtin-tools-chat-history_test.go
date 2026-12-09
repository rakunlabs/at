package server

import (
	"context"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

func chatHistoryContext(t *testing.T, user, session string, change func(*service.ExecutionProvenance)) context.Context {
	t.Helper()
	p := service.ExecutionProvenance{RunID: "r1", UserID: user, WorkspaceID: "w1", Source: "chat"}
	if change != nil {
		change(&p)
	}
	ctx, err := service.BindExecution(t.Context(), p, t.TempDir(), func(context.Context, service.ExecutionProvenance, service.ExecutionAction) (service.ExecutionValidation, error) {
		return service.ExecutionValidation{Allowed: true, Policy: service.ExecutionPolicy{
			WorkspaceID: "w1", Mode: service.ExecutionRestricted, AllowedTools: []string{"chat_history_search", "chat_history_read"},
		}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return contextWithSessionID(ctx, session)
}

func TestChatHistoryTools(t *testing.T) {
	store := postgrestest.New(t, nil)
	s := &Server{store: store}
	ctx := t.Context()

	say := func(owner, id, role string, content any) {
		t.Helper()
		if _, err := store.AppendPlaygroundMessages(ctx, owner, id, []service.PlaygroundMessage{{Role: role, Data: map[string]any{"content": content}}}); err != nil {
			t.Fatal(err)
		}
	}
	create := func(owner, title string) string {
		t.Helper()
		c, err := store.CreatePlaygroundConversation(ctx, service.PlaygroundConversation{OwnerUserID: owner, Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	old := create("u1", "Kafka TLS")
	say("u1", old, "user", "How do we rotate the Kafka truststore?")
	say("u1", old, "assistant", []any{map[string]any{"type": "text", "text": "Rotate the Kafka truststore with a 100%_safe rolling restart."}})
	say("u1", old, "tool", "kafka truststore tool output")
	current := create("u1", "Today")
	say("u1", current, "user", "what did we decide about the kafka truststore?")
	foreign := create("u2", "Secret")
	say("u2", foreign, "user", "kafka truststore password is hunter2")

	ctxU1 := chatHistoryContext(t, "u1", current, nil)
	got := memoryCall(t, s, ctxU1, "chat_history_search", map[string]any{"query": "Kafka TRUSTSTORE"})
	results := got["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("results = %v", results)
	}
	for _, r := range results {
		hit := r.(map[string]any)
		if hit["conversation_id"] != old || hit["role"] == "tool" {
			t.Fatalf("hit from the wrong place: %v", hit)
		}
	}
	if first := results[0].(map[string]any); first["role"] != "assistant" || !strings.Contains(first["snippet"].(string), "truststore") {
		t.Fatalf("newest first with snippet: %v", first)
	}
	// LIKE metacharacters are literal.
	if got := memoryCall(t, s, ctxU1, "chat_history_search", map[string]any{"query": "100%_safe"}); got["count"].(float64) != 1 {
		t.Fatalf("literal match: %v", got)
	}
	if got := memoryCall(t, s, ctxU1, "chat_history_search", map[string]any{"query": "10_%safe"}); got["count"].(float64) != 0 {
		t.Fatalf("wildcards leaked: %v", got)
	}

	read := memoryCall(t, s, ctxU1, "chat_history_read", map[string]any{"conversation_id": old, "around_sequence": 2, "limit": 2})
	msgs := read["messages"].([]any)
	if read["title"] != "Kafka TLS" || len(msgs) != 2 || read["next_sequence"].(float64) != 3 {
		t.Fatalf("read = %v", read)
	}
	if text := msgs[1].(map[string]any)["text"].(string); !strings.Contains(text, "rolling restart") {
		t.Fatalf("array content text: %q", text)
	}

	// Another account's conversation is not found.
	if _, err := s.dispatchBuiltinTool(ctxU1, "chat_history_read", map[string]any{"conversation_id": foreign}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("foreign read: %v", err)
	}

	// Runs whose answers others see cannot read the account's chats.
	for name, change := range map[string]func(*service.ExecutionProvenance){
		"service binding": func(p *service.ExecutionProvenance) { p.ServiceID = "bot-1"; p.Source = "bot" },
		"agent gateway":   func(p *service.ExecutionProvenance) { p.Source = "agent-gateway" },
	} {
		if _, err := s.dispatchBuiltinTool(chatHistoryContext(t, "u1", "", change), "chat_history_search", map[string]any{"query": "kafka"}); err == nil || !strings.Contains(err.Error(), "private") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	channel := contextWithChannelRun(chatHistoryContext(t, "u1", "", nil), channelRunInfo{})
	if _, err := s.dispatchBuiltinTool(channel, "chat_history_search", map[string]any{"query": "kafka"}); err == nil || !strings.Contains(err.Error(), "channels") {
		t.Fatalf("channel: %v", err)
	}
}
