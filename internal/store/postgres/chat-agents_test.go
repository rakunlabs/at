package postgres

import (
	"errors"
	"fmt"
	"testing"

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
