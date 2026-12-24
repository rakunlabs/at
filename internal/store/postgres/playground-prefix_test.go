package postgres

import (
	"slices"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// The unloaded prefix starts at the latest compaction summary, so a long
// compacted conversation is still sendable.
func TestPlaygroundMessagePrefixStartsAtCompaction(t *testing.T) {
	p := newTestStore(t, nil)
	c := playgroundConversation(t, p, "user-a")
	roles := make([]string, 2001)
	for i := range roles {
		roles[i] = "user"
	}
	playgroundAppend(t, p, "user-a", c.ID, roles...)
	anchor := playgroundAppend(t, p, "user-a", c.ID, "user")[0]
	all, err := p.GetPlaygroundMessagePrefix(t.Context(), "user-a", c.ID, anchor.ID)
	if err != nil || len(all) != 2001 {
		t.Fatalf("%d messages, %v", len(all), err)
	}
	if stored, err := p.GetPlaygroundMessageReferences(t.Context(), "user-a", c.ID, all); err != nil || len(stored) != 2001 {
		t.Fatalf("%d messages resolved, %v", len(stored), err)
	}
	summary, err := p.AppendPlaygroundMessages(t.Context(), "user-a", c.ID, []service.PlaygroundMessage{{Role: "assistant", Data: map[string]any{"content": "s", "compaction": true}}})
	if err != nil {
		t.Fatal(err)
	}
	next := playgroundAppend(t, p, "user-a", c.ID, "user", "user")
	ids, err := p.GetPlaygroundMessagePrefix(t.Context(), "user-a", c.ID, next[1].ID)
	if err != nil || !slices.Equal(ids, []string{summary[0].ID, next[0].ID}) {
		t.Fatalf("prefix = %v %v", ids, err)
	}
}
