package postgres

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func TestPlaygroundActivity(t *testing.T) {
	p := newTestStore(t, nil)
	ctx := t.Context()
	c := playgroundConversation(t, p, "user-a")

	activity, err := p.GetPlaygroundActivity(ctx, "user-a")
	if err != nil || len(activity.Running) != 0 || len(activity.Unread) != 0 {
		t.Fatalf("idle: %+v %v", activity, err)
	}
	if err := p.AcquirePlaygroundRun(ctx, "user-a", c.ID, "run-1", "ws"); err != nil {
		t.Fatal(err)
	}
	if activity, _ = p.GetPlaygroundActivity(ctx, "user-a"); len(activity.Running) != 1 || activity.Running[0] != c.ID {
		t.Fatalf("running: %+v", activity)
	}
	if other, _ := p.GetPlaygroundActivity(ctx, "user-b"); len(other.Running) != 0 {
		t.Fatalf("another owner sees the run: %+v", other)
	}
	if err := p.ReleasePlaygroundRun(ctx, "user-a", c.ID, "run-1"); err != nil {
		t.Fatal(err)
	}
	if activity, _ = p.GetPlaygroundActivity(ctx, "user-a"); len(activity.Running) != 0 || len(activity.Unread) != 1 {
		t.Fatalf("finished run must be unread: %+v", activity)
	}
	if err := p.MarkPlaygroundSeen(ctx, "user-b", c.ID); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("foreign seen: %v", err)
	}
	if err := p.MarkPlaygroundSeen(ctx, "user-a", c.ID); err != nil {
		t.Fatal(err)
	}
	if activity, _ = p.GetPlaygroundActivity(ctx, "user-a"); len(activity.Unread) != 0 {
		t.Fatalf("seen run still unread: %+v", activity)
	}
}

func TestPlaygroundRunResume(t *testing.T) {
	p := newTestStore(t, nil)
	ctx := t.Context()
	a := playgroundConversation(t, p, "user-a")
	b := playgroundConversation(t, p, "user-a")

	if err := p.MarkPlaygroundRunResume(ctx, "user-b", a.ID, "run-x"); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.TakePlaygroundRunResumes(ctx, time.Hour, 0); len(got) != 0 {
		t.Fatalf("another owner marked a resume: %+v", got)
	}
	if err := p.MarkPlaygroundRunResume(ctx, "user-a", a.ID, "run-a"); err != nil {
		t.Fatal(err)
	}
	if err := p.MarkPlaygroundRunResume(ctx, "user-a", b.ID, "run-b"); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearPlaygroundRunResume(ctx, "user-a", b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := p.TakePlaygroundRunResumes(ctx, time.Hour, 0)
	if err != nil || len(got) != 1 || got[0].ConversationID != a.ID || got[0].RunID != "run-a" || got[0].OwnerUserID != "user-a" {
		t.Fatalf("take: %+v %v", got, err)
	}
	if again, _ := p.TakePlaygroundRunResumes(ctx, time.Hour, 0); len(again) != 0 {
		t.Fatalf("taken twice: %+v", again)
	}
	// A request older than the limit is dropped, not resumed.
	if err := p.MarkPlaygroundRunResume(ctx, "user-a", a.ID, "run-old"); err != nil {
		t.Fatal(err)
	}
	if old, _ := p.TakePlaygroundRunResumes(ctx, -time.Second, 0); len(old) != 0 {
		t.Fatalf("stale resume taken: %+v", old)
	}
}

func TestChatQueuedMessages(t *testing.T) {
	p := newTestStore(t, nil)
	ctx := t.Context()
	c := playgroundConversation(t, p, "user-a")

	if _, err := p.QueueChatMessage(ctx, "user-b", c.ID, "hi"); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("queued into another owner's chat: %v", err)
	}
	first, err := p.QueueChatMessage(ctx, "user-a", c.ID, "  first  ")
	if err != nil || first.Content != "first" {
		t.Fatalf("queue: %+v %v", first, err)
	}
	second, err := p.QueueChatMessage(ctx, "user-a", c.ID, "second")
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := p.ListChatQueuedMessages(ctx, "user-b", c.ID); len(list) != 0 {
		t.Fatalf("another owner listed: %+v", list)
	}
	if err := p.DeleteChatQueuedMessage(ctx, "user-b", c.ID, second.ID); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("another owner deleted: %v", err)
	}
	third, _ := p.QueueChatMessage(ctx, "user-a", c.ID, "third")
	if err := p.DeleteChatQueuedMessage(ctx, "user-a", c.ID, third.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.ClaimChatQueuedMessages(ctx, "user-b", c.ID); len(got) != 0 {
		t.Fatalf("another owner claimed: %+v", got)
	}
	got, err := p.ClaimChatQueuedMessages(ctx, "user-a", c.ID)
	if err != nil || len(got) != 2 || got[0].Content != "first" || got[1].Content != "second" {
		t.Fatalf("claim: %+v %v", got, err)
	}
	if again, _ := p.ClaimChatQueuedMessages(ctx, "user-a", c.ID); len(again) != 0 {
		t.Fatalf("claimed twice: %+v", again)
	}
	if err := p.DeleteChatQueuedMessage(ctx, "user-a", c.ID, first.ID); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("deleted a delivered message: %v", err)
	}
	for i := 0; i < service.ChatQueuedMessageLimit; i++ {
		if _, err := p.QueueChatMessage(ctx, "user-a", c.ID, fmt.Sprint("m", i)); err != nil {
			t.Fatalf("queue %d: %v", i, err)
		}
	}
	if _, err := p.QueueChatMessage(ctx, "user-a", c.ID, "one more"); !errors.Is(err, service.ErrChatAgentLimit) {
		t.Fatalf("full queue accepted: %v", err)
	}
}

func TestChatAgentMessages(t *testing.T) {
	p := newTestStore(t, nil)
	ctx := t.Context()
	dev := func(owner, project string) *service.PlaygroundConversation {
		c, err := p.CreatePlaygroundConversation(ctx, service.PlaygroundConversation{
			OwnerUserID: owner, Title: "chat " + project, ProviderKey: "test", Model: "m",
			Config: map[string]any{"developer_tools": true, "developer_project": project},
		})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	a, b, other := dev("user-a", "at"), dev("user-a", "at"), dev("user-a", "web")
	foreign := dev("user-b", "at")

	peers, err := p.ListChatAgentPeers(ctx, "user-a", "at", 0)
	if err != nil || len(peers) != 2 {
		t.Fatalf("peers: %+v %v", peers, err)
	}
	for _, peer := range peers {
		if peer.ID == other.ID || peer.ID == foreign.ID {
			t.Fatalf("peer from another project or owner: %+v", peer)
		}
	}

	if _, err := p.SendChatAgentMessage(ctx, "user-a", a.ID, foreign.ID, "hi"); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("message to another owner's chat: %v", err)
	}
	if _, err := p.SendChatAgentMessage(ctx, "user-a", a.ID, a.ID, "hi"); err == nil {
		t.Fatal("a chat messaged itself")
	}
	sent, err := p.SendChatAgentMessage(ctx, "user-a", a.ID, b.ID, "  I changed devfs.go, rebase before editing it  ")
	if err != nil || sent.FromTitle != "chat at" || sent.Body != "I changed devfs.go, rebase before editing it" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	if _, err := p.SendChatAgentMessage(ctx, "user-a", a.ID, b.ID, "second"); err != nil {
		t.Fatal(err)
	}
	if activity, _ := p.GetPlaygroundActivity(ctx, "user-a"); activity.Inbox[b.ID] != 2 {
		t.Fatalf("inbox: %+v", activity.Inbox)
	}
	if got, _ := p.ClaimChatAgentMessages(ctx, "user-b", b.ID, 0); len(got) != 0 {
		t.Fatalf("another owner claimed: %+v", got)
	}
	got, err := p.ClaimChatAgentMessages(ctx, "user-a", b.ID, 0)
	if err != nil || len(got) != 2 || got[0].Body != sent.Body || got[1].Body != "second" {
		t.Fatalf("claim: %+v %v", got, err)
	}
	if again, _ := p.ClaimChatAgentMessages(ctx, "user-a", b.ID, 0); len(again) != 0 {
		t.Fatalf("delivered twice: %+v", again)
	}

	// An inbox that is never read fills up instead of growing forever.
	for i := 0; i < chatAgentInboxLimit; i++ {
		if _, err := p.SendChatAgentMessage(ctx, "user-a", b.ID, a.ID, fmt.Sprint("ping ", i)); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, err := p.SendChatAgentMessage(ctx, "user-a", b.ID, a.ID, "one more"); !errors.Is(err, service.ErrChatAgentLimit) {
		t.Fatalf("full inbox accepted a message: %v", err)
	}
}
