package postgres

import (
	"errors"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestChannelThreadFollowAndRead(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	user := func(id string) service.ChannelRef {
		return service.ChannelRef{Kind: service.ChannelMemberUser, ID: id}
	}
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "threads"},
		[]service.ChannelRef{user(f.bobID), {Kind: service.ChannelMemberAgent, ID: f.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "@reviewer look"})
	if err != nil {
		t.Fatal(err)
	}
	running, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, AuthorID: f.agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	// A later message in the thread, read while the answer is being written.
	later, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, Content: "@bob fyi", Mentions: []service.ChannelRef{user(f.bobID)}})
	if err != nil {
		t.Fatal(err)
	}
	if at, err := p.MarkChannelThreadRead(f.alice, ch.ID, root.ID, later.ID); err != nil || at >= running.ID {
		t.Fatalf("read past a running answer: %q %v", at, err)
	}
	if _, err := p.FinishChannelAgentMessage(t.Context(), running.ID, service.ChannelAgentResult{
		Content: "done", Status: service.ChannelMessagePosted, Steps: []service.ChannelRunStep{{Tool: "http_request", Status: service.ChannelStepOK, MS: 12}},
	}); err != nil {
		t.Fatal(err)
	}
	state := func(who string) service.ChannelMessage {
		t.Helper()
		ctx := f.alice
		if who == "bob" {
			ctx = f.bob
		}
		m, err := p.GetChannelMessage(ctx, ch.ID, root.ID)
		if err != nil {
			t.Fatal(err)
		}
		return *m
	}
	// The finished answer is news to Alice although its ID is older.
	if m := state("alice"); !m.ThreadFollowing || m.ThreadUnread != 1 {
		t.Fatalf("alice: %+v", m)
	}
	// Reading the timeline does not read the thread Bob is mentioned in.
	newest, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "unrelated"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MarkChannelRead(f.bob, ch.ID, newest.ID); err != nil {
		t.Fatal(err)
	}
	if m := state("bob"); !m.ThreadFollowing || m.ThreadUnread == 0 {
		t.Fatalf("bob: %+v", m)
	}
	inbox, err := p.ListChannelInbox(f.bob, 10)
	if err != nil || len(inbox) != 1 || inbox[0].Kind != "mention" || !inbox[0].Unread {
		t.Fatalf("mention lost: %+v %v", inbox, err)
	}
	list, _ := p.ListChannels(f.bob, false)
	if list[0].Unread != 0 || list[0].ThreadUnread != 1 {
		t.Fatalf("channel counts: %+v", list[0])
	}
	threads, err := p.ListChannelThreads(f.bob, 10)
	if err != nil || len(threads) != 1 || threads[0].Root.ID != root.ID || threads[0].Latest == nil || threads[0].Latest.ID != later.ID {
		t.Fatalf("threads: %+v %v", threads, err)
	}
	if at, err := p.MarkChannelThreadRead(f.bob, ch.ID, root.ID, later.ID); err != nil || at != later.ID {
		t.Fatalf("mark thread read: %q %v", at, err)
	}
	if inbox, _ := p.ListChannelInbox(f.bob, 10); inbox[0].Unread {
		t.Fatal("mention still unread after reading the thread")
	}
	// Mark unread from the reply brings it back.
	if err := p.MarkChannelUnread(f.bob, ch.ID, later.ID); err != nil {
		t.Fatal(err)
	}
	if m := state("bob"); m.ThreadUnread != 1 {
		t.Fatalf("mark unread: %+v", m)
	}
	// Unfollowing holds while others write, and ends with a mention.
	if err := p.FollowChannelThread(f.bob, ch.ID, root.ID, false); err != nil {
		t.Fatal(err)
	}
	reply := func(mentions ...service.ChannelRef) {
		t.Helper()
		if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, Content: "more", Mentions: mentions}); err != nil {
			t.Fatal(err)
		}
	}
	reply()
	if m := state("bob"); m.ThreadFollowing || m.ThreadUnread != 0 {
		t.Fatalf("unfollow ignored: %+v", m)
	}
	reply(user(f.bobID))
	if m := state("bob"); !m.ThreadFollowing || m.ThreadUnread == 0 {
		t.Fatalf("mention did not follow: %+v", m)
	}
	// Timeline messages can be made unread too.
	if err := p.MarkChannelUnread(f.bob, ch.ID, newest.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := p.ListChannels(f.bob, false); list[0].Unread != 1 {
		t.Fatalf("timeline unread: %+v", list[0])
	}
	// Non-members have no thread state, whatever they can read.
	if err := p.FollowChannelThread(f.outsider, ch.ID, root.ID, true); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("outsider followed: %v", err)
	}
	if err := p.SetChannelNotify(f.outsider, ch.ID, service.ChannelNotifyAll); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("outsider set notifications: %v", err)
	}
	// Leaving the channel takes the thread out of the list.
	if err := p.RemoveChannelMember(f.bob, ch.ID, user(f.bobID)); err != nil {
		t.Fatal(err)
	}
	if threads, _ := p.ListChannelThreads(f.bob, 10); len(threads) != 0 {
		t.Fatalf("threads after leaving: %+v", threads)
	}
}

func TestChannelNotifyModeAndVia(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "ops"}, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
	if err != nil {
		t.Fatal(err)
	}
	key, auth := pushTestSub(t)
	if _, err := p.SaveChannelPushDevice(f.bob, "https://push.example.com/bob", key, auth, "", nil, false); err != nil {
		t.Fatal(err)
	}
	reach := func(kind string) bool {
		t.Helper()
		got, err := p.ChannelPushTargets(t.Context(), ch.WorkspaceID, ch.ID, kind, []string{f.bobID})
		if err != nil {
			t.Fatal(err)
		}
		return len(got) == 1
	}
	for _, tt := range []struct {
		mode                       string
		message, mention, approval bool
	}{
		{service.ChannelNotifyMentions, false, true, true},
		{service.ChannelNotifyAll, true, true, true},
		{service.ChannelNotifyMute, false, false, true},
	} {
		if err := p.SetChannelNotify(f.bob, ch.ID, tt.mode); err != nil {
			t.Fatal(err)
		}
		if reach(service.ChannelPushMessage) != tt.message || reach(service.ChannelPushMention) != tt.mention || reach(service.ChannelPushApproval) != tt.approval {
			t.Fatalf("mode %s delivers wrongly", tt.mode)
		}
	}
	if err := p.SetChannelNotify(f.bob, ch.ID, "loud"); !errors.Is(err, service.ErrChannelInvalid) {
		t.Fatalf("bad mode: %v", err)
	}
	// What automation posts in Bob's name is unread for Bob.
	msg, err := p.PostChannelMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, Content: "deploy failed", Via: &service.ChannelVia{Kind: "workflow", Name: "alerts"}})
	if err != nil || msg.Via == nil || msg.Via.Name != "alerts" {
		t.Fatalf("via: %+v %v", msg, err)
	}
	if list, _ := p.ListChannels(f.bob, false); list[0].Unread != 1 {
		t.Fatalf("automated post unread: %+v", list[0])
	}
}
