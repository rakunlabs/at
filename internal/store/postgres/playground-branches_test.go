package postgres

import (
	"errors"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func playgroundSay(t *testing.T, p *Postgres, id, role, content string) {
	t.Helper()
	if _, err := p.AppendPlaygroundMessages(t.Context(), "user-a", id, []service.PlaygroundMessage{{Role: role, Data: map[string]any{"content": content}}}); err != nil {
		t.Fatal(err)
	}
}

func playgroundTranscript(t *testing.T, p *Postgres, id string) []string {
	t.Helper()
	msgs, err := p.ListPlaygroundMessages(t.Context(), "user-a", id, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(msgs))
	for i, m := range msgs {
		if m.Sequence != int64(i+1) {
			t.Fatalf("sequence %d at position %d", m.Sequence, i)
		}
		out = append(out, m.Data["content"].(string))
	}
	return out
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPlaygroundBranches(t *testing.T) {
	p := newTestStore(t, nil)
	ctx := t.Context()
	c := playgroundConversation(t, p, "user-a")

	// u1 a1 u2 a2; retry the answer to u2 (archive from 4), then edit u1.
	playgroundSay(t, p, c.ID, "user", "u1")
	playgroundSay(t, p, c.ID, "assistant", "a1")
	playgroundSay(t, p, c.ID, "user", "u2")
	playgroundSay(t, p, c.ID, "assistant", "a2")
	if err := p.ArchivePlaygroundMessages(ctx, "user-a", c.ID, 4); err != nil {
		t.Fatal(err)
	}
	playgroundSay(t, p, c.ID, "assistant", "a2'")
	if err := p.ArchivePlaygroundMessages(ctx, "user-a", c.ID, 1); err != nil {
		t.Fatal(err)
	}
	playgroundSay(t, p, c.ID, "user", "u1-edited")
	playgroundSay(t, p, c.ID, "assistant", "b1")

	branches, err := p.ListPlaygroundBranches(ctx, "user-a", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The retry branch at 4 travelled into the edit's archived tail.
	if len(branches) != 1 || branches[0].FromSequence != 1 || branches[0].MessageCount != 4 || branches[0].Preview != "u1" || branches[0].Role != "user" {
		t.Fatalf("branches = %+v", branches)
	}

	if err := p.ActivatePlaygroundBranch(ctx, "user-a", c.ID, branches[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := playgroundTranscript(t, p, c.ID); !sameStrings(got, []string{"u1", "a1", "u2", "a2'"}) {
		t.Fatalf("restored = %v", got)
	}
	branches, err = p.ListPlaygroundBranches(ctx, "user-a", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(branches) != 2 || branches[0].FromSequence != 1 || branches[0].Preview != "u1-edited" || branches[1].FromSequence != 4 || branches[1].Preview != "a2" {
		t.Fatalf("after restore = %+v", branches)
	}

	// Back to the first answer to u2; appends continue after it.
	if err := p.ActivatePlaygroundBranch(ctx, "user-a", c.ID, branches[1].ID); err != nil {
		t.Fatal(err)
	}
	playgroundSay(t, p, c.ID, "user", "u3")
	if got := playgroundTranscript(t, p, c.ID); !sameStrings(got, []string{"u1", "a1", "u2", "a2", "u3"}) {
		t.Fatalf("after switching answers = %v", got)
	}

	// Archived and foreign branches cannot be activated.
	if err := p.ActivatePlaygroundBranch(ctx, "user-a", c.ID, branches[1].ID); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("restored branch again: %v", err)
	}
	if err := p.ActivatePlaygroundBranch(ctx, "user-b", c.ID, branches[0].ID); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("foreign owner: %v", err)
	}
	if _, err := p.ListPlaygroundBranches(ctx, "user-b", c.ID); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("foreign list: %v", err)
	}

	// Clearing removes the branches of what it deletes.
	if err := p.TruncatePlaygroundMessages(ctx, "user-a", c.ID, 1); err != nil {
		t.Fatal(err)
	}
	branches, err = p.ListPlaygroundBranches(ctx, "user-a", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(branches) != 0 {
		t.Fatalf("branches after clear = %+v", branches)
	}

	// Archiving nothing is not an error and creates no branch.
	if err := p.ArchivePlaygroundMessages(ctx, "user-a", c.ID, 5); err != nil {
		t.Fatal(err)
	}
	if branches, _ := p.ListPlaygroundBranches(ctx, "user-a", c.ID); len(branches) != 0 {
		t.Fatalf("empty archive created %+v", branches)
	}
}

func TestPlaygroundBranchesRefuseDuringRun(t *testing.T) {
	p := newTestStore(t, nil)
	ctx := t.Context()
	c := playgroundConversation(t, p, "user-a")
	playgroundSay(t, p, c.ID, "user", "u1")
	playgroundSay(t, p, c.ID, "assistant", "a1")
	if err := p.AcquirePlaygroundRun(ctx, "user-a", c.ID, "run-1", "replica"); err != nil {
		t.Fatal(err)
	}
	if err := p.ArchivePlaygroundMessages(ctx, "user-a", c.ID, 2); !errors.Is(err, service.ErrPlaygroundRunBusy) {
		t.Fatalf("archive during run: %v", err)
	}
}
