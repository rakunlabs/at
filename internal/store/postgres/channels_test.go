package postgres

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/doug-martin/goqu/v9"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/rakunlabs/at/internal/service"
)

type channelFixture struct {
	p        *Postgres
	admin    context.Context
	alice    context.Context
	bob      context.Context
	outsider context.Context
	aliceID  string
	bobID    string
	agent    *service.Agent
}

func newChannelFixture(t *testing.T) channelFixture {
	t.Helper()
	p, admin, w, _ := workspaceFixture(t)
	alice := workspaceUser(t, p, "alice")
	bob := workspaceUser(t, p, "bob")
	carol := workspaceUser(t, p, "carol")
	agent, err := p.CreateAgent(admin, service.Agent{Name: "reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	return channelFixture{
		p:        p,
		admin:    admin,
		alice:    workspaceMember(t, p, admin, w.ID, alice, "member"),
		bob:      workspaceMember(t, p, admin, w.ID, bob, "member"),
		outsider: workspaceMember(t, p, admin, w.ID, carol, "member"),
		aliceID:  alice.ID,
		bobID:    bob.ID,
		agent:    agent,
	}
}

func TestChannelVisibilityAndMembership(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p

	public, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "#Release Notes"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if public.Name != "release-notes" || public.Role != service.ChannelRoleOwner || !public.IsMember {
		t.Fatalf("created channel: %+v", public)
	}
	if _, err := p.CreateChannel(f.bob, service.Channel{Kind: service.ChannelPublic, Name: "RELEASE-notes"}, nil); !errors.Is(err, service.ErrChannelNameConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	private, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPrivate, Name: "secret"},
		[]service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}, {Kind: service.ChannelMemberAgent, ID: f.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}

	// The outsider can browse the public channel but not see the private one.
	list, err := p.ListChannels(f.outsider, true)
	if err != nil || len(list) != 1 || list[0].ID != public.ID || list[0].IsMember {
		t.Fatalf("outsider browse: %+v %v", list, err)
	}
	for _, ctx := range []context.Context{f.outsider, f.admin} {
		if _, err := p.GetChannel(ctx, private.ID); !errors.Is(err, service.ErrChannelNotFound) {
			t.Fatalf("private channel visible: %v", err)
		}
		if _, err := p.ListChannelMessages(ctx, private.ID, service.ChannelMessageQuery{}); !errors.Is(err, service.ErrChannelNotFound) {
			t.Fatalf("private messages visible: %v", err)
		}
		if _, err := p.PostChannelMessage(ctx, service.ChannelMessage{ChannelID: private.ID, Content: "hi"}); !errors.Is(err, service.ErrChannelNotFound) {
			t.Fatalf("post to private channel: %v", err)
		}
		if ids, _ := p.FilterSubscribableChannels(ctx, []string{private.ID, public.ID}); len(ids) != 1 || ids[0] != public.ID {
			t.Fatalf("subscribable by non-member: %v", ids)
		}
		if err := p.JoinChannel(ctx, private.ID); !errors.Is(err, service.ErrChannelNotFound) {
			t.Fatalf("join private: %v", err)
		}
	}
	got, err := p.GetChannel(f.bob, private.ID)
	if err != nil || len(got.Members) != 3 {
		t.Fatalf("bob private channel: %+v %v", got, err)
	}

	// Posting in a public channel joins it.
	if _, err := p.PostChannelMessage(f.outsider, service.ChannelMessage{ChannelID: public.ID, Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	if list, _ := p.ListChannels(f.outsider, false); len(list) != 1 || !list[0].IsMember {
		t.Fatalf("not joined after posting: %+v", list)
	}

	// Members may leave; only managers remove others.
	if err := p.RemoveChannelMember(f.bob, private.ID, service.ChannelRef{Kind: service.ChannelMemberAgent, ID: f.agent.ID}); !errors.Is(err, service.ErrAccessDenied) {
		t.Fatalf("member removed another member: %v", err)
	} else if forbidden := (*service.ChannelForbiddenError)(nil); !errors.As(err, &forbidden) || !strings.Contains(forbidden.Reason, "owners") {
		t.Fatalf("refusal should name the reason: %v", err)
	}
	if err := p.RemoveChannelMember(f.bob, private.ID, service.ChannelRef{Kind: service.ChannelMemberUser, ID: f.bobID}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.GetChannel(f.bob, private.ID); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("left member still sees private channel: %v", err)
	}
}

func TestChannelPersonalAgentsOnlyInOwnerDM(t *testing.T) {
	f := newChannelFixture(t)
	personal, err := f.p.CreateAgent(f.alice, service.Agent{Name: "mine", OwnerUserID: f.aliceID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "general"},
		[]service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: personal.ID}}); !errors.Is(err, service.ErrChannelInvalid) {
		t.Fatalf("personal agent in public channel: %v", err)
	}
	dm, err := f.p.OpenDirectMessage(f.alice, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: personal.ID}})
	if err != nil || dm.Kind != service.ChannelDM {
		t.Fatalf("owner DM with personal agent: %+v %v", dm, err)
	}
	if _, err := f.p.OpenDirectMessage(f.bob, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: personal.ID}}); !errors.Is(err, service.ErrChannelInvalid) {
		t.Fatalf("other account reached personal agent: %v", err)
	}
}

func TestChannelDirectMessageConverges(t *testing.T) {
	f := newChannelFixture(t)
	refs := []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: f.agent.ID}}
	var wg sync.WaitGroup
	ids := make([]string, 6)
	errs := make([]error, 6)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ch, err := f.p.OpenDirectMessage(f.alice, refs)
			errs[i] = err
			if ch != nil {
				ids[i] = ch.ID
			}
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("DM did not converge: %v %v", ids, errs)
		}
	}
	// The same pair opened from the other side is the same conversation.
	a, err := f.p.OpenDirectMessage(f.alice, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.p.OpenDirectMessage(f.bob, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.aliceID}})
	if err != nil || a.ID != b.ID {
		t.Fatalf("DM not symmetric: %s %s %v", a.ID, b.ID, err)
	}
	if _, err := f.p.GetChannel(f.outsider, a.ID); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("DM visible to outsider: %v", err)
	}
	// A DM with one agent addresses every message to it; a DM between
	// people addresses nobody.
	msg, err := f.p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ids[0], Content: "hello"})
	if err != nil || len(msg.Mentions) != 1 || msg.Mentions[0].ID != f.agent.ID {
		t.Fatalf("agent DM mention: %+v %v", msg, err)
	}
	msg, err = f.p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: a.ID, Content: "hi bob"})
	if err != nil || len(msg.Mentions) != 0 {
		t.Fatalf("people DM mention: %+v %v", msg, err)
	}
}

func TestChannelMessagesThreadsUnreadAndDeletion(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "dev"},
		[]service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}, {Kind: service.ChannelMemberAgent, ID: f.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	root, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "@reviewer look",
		Mentions: []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: f.agent.ID}, {Kind: service.ChannelMemberAgent, ID: "not-a-member"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Mentions) != 1 || root.Mentions[0].ID != f.agent.ID {
		t.Fatalf("mentions not filtered to members: %+v", root.Mentions)
	}
	reply, err := p.PostChannelMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, Content: "on it"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.PostChannelMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: reply.ID, Content: "nested"}); !errors.Is(err, service.ErrChannelInvalid) {
		t.Fatalf("nested reply accepted: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "more"}); err != nil {
			t.Fatal(err)
		}
	}

	timeline, err := p.ListChannelMessages(f.bob, ch.ID, service.ChannelMessageQuery{})
	if err != nil || len(timeline) != 3 || timeline[0].ID != root.ID || timeline[0].ReplyCount != 1 {
		t.Fatalf("timeline: %+v %v", timeline, err)
	}
	thread, err := p.ListChannelMessages(f.bob, ch.ID, service.ChannelMessageQuery{ThreadRootID: root.ID})
	if err != nil || len(thread) != 2 || thread[1].ID != reply.ID {
		t.Fatalf("thread: %+v %v", thread, err)
	}
	after, err := p.ListChannelMessages(f.bob, ch.ID, service.ChannelMessageQuery{After: root.ID})
	if err != nil || len(after) != 2 {
		t.Fatalf("after cursor: %+v %v", after, err)
	}

	// Bob's reply says nothing about the timeline: Alice's three messages
	// there are unread for him.
	list, err := p.ListChannels(f.bob, false)
	if err != nil || len(list) != 1 || list[0].Unread != 3 {
		t.Fatalf("unread: %+v %v", list, err)
	}
	if _, err := p.MarkChannelRead(f.bob, ch.ID, timeline[2].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.MarkChannelRead(f.bob, ch.ID, root.ID); err != nil { // moving back is ignored
		t.Fatal(err)
	}
	if list, _ := p.ListChannels(f.bob, false); list[0].Unread != 0 {
		t.Fatalf("read position: %+v", list[0])
	}

	if _, err := p.EditChannelMessage(f.bob, ch.ID, root.ID, "hijack"); !errors.Is(err, service.ErrChannelMessageGone) {
		t.Fatalf("edited someone else's message: %v", err)
	}
	edited, err := p.EditChannelMessage(f.alice, ch.ID, root.ID, "@reviewer look again")
	if err != nil || edited.EditedAt == "" {
		t.Fatalf("edit: %+v %v", edited, err)
	}
	if err := p.DeleteChannelMessage(f.bob, ch.ID, root.ID); !errors.Is(err, service.ErrChannelMessageGone) {
		t.Fatalf("deleted someone else's message: %v", err)
	}
	if err := p.DeleteChannelMessage(f.alice, ch.ID, root.ID); err != nil {
		t.Fatal(err)
	}
	gone, err := p.GetChannelMessage(f.bob, ch.ID, root.ID)
	if err != nil || gone.DeletedAt == "" || gone.Content != "" {
		t.Fatalf("soft delete: %+v %v", gone, err)
	}
	if _, err := p.PostChannelMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, Content: "late"}); !errors.Is(err, service.ErrChannelInvalid) {
		t.Fatalf("reply to deleted root: %v", err)
	}
	// Thread replies survive the root's deletion.
	if thread, _ := p.ListChannelMessages(f.bob, ch.ID, service.ChannelMessageQuery{ThreadRootID: root.ID}); len(thread) != 2 {
		t.Fatalf("thread after delete: %+v", thread)
	}
}

func TestChannelThreadLastReplyRecomputed(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "replies"}, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
	if err != nil {
		t.Fatal(err)
	}
	root, _ := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "question"})
	first, _ := p.PostChannelMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, Content: "one"})
	second, _ := p.PostChannelMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, Content: "two"})
	if err := p.DeleteChannelMessage(f.bob, ch.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := p.GetChannelMessage(f.alice, ch.ID, root.ID)
	if got.ReplyCount != 1 || got.LastReplyAt != first.CreatedAt {
		t.Fatalf("after deleting the newest reply: count=%d last=%q want %q", got.ReplyCount, got.LastReplyAt, first.CreatedAt)
	}
	if err := p.DeleteChannelMessage(f.bob, ch.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.GetChannelMessage(f.alice, ch.ID, root.ID); got.ReplyCount != 0 || got.LastReplyAt != "" {
		t.Fatalf("after deleting every reply: count=%d last=%q", got.ReplyCount, got.LastReplyAt)
	}
}

func TestChannelAgentMessagesAndSweep(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPrivate, Name: "ops"},
		[]service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: f.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, AuthorID: "someone-else"}); !errors.Is(err, service.ErrChannelInvalid) {
		t.Fatalf("non-member agent message: %v", err)
	}
	running, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, AuthorID: f.agent.ID})
	if err != nil || running.Status != service.ChannelMessageRun || running.RunByUserID != f.aliceID {
		t.Fatalf("start: %+v %v", running, err)
	}
	done, err := p.FinishChannelAgentMessage(t.Context(), running.ID, service.ChannelAgentResult{Content: "LGTM", Status: service.ChannelMessagePosted, Error: "", TraceID: "trace-1"})
	if err != nil || done.Content != "LGTM" || done.TraceID != "trace-1" {
		t.Fatalf("finish: %+v %v", done, err)
	}
	if _, err := p.FinishChannelAgentMessage(t.Context(), running.ID, service.ChannelAgentResult{Content: "again", Status: service.ChannelMessagePosted, Error: "", TraceID: ""}); !errors.Is(err, service.ErrChannelMessageGone) {
		t.Fatalf("finished twice: %v", err)
	}

	stale, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, AuthorID: f.agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.goqu.Update(p.tableChannelMessages()).Set(goqu.Record{"run_heartbeat_at": goqu.L("clock_timestamp() - interval '1 hour'")}).
		Where(goqu.Ex{"id": stale.ID}).Executor().ExecContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	n, err := p.FailStaleChannelRuns(t.Context(), 300)
	if err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	got, _ := p.GetChannelMessage(f.alice, ch.ID, stale.ID)
	if got.Status != service.ChannelMessageFailed || got.Error == "" {
		t.Fatalf("swept message: %+v", got)
	}

	// Deleting the agent removes it from the channel.
	if err := p.DeleteAgent(f.admin, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	members, _ := p.ListChannelMembers(f.alice, ch.ID)
	for _, m := range members {
		if m.Kind == service.ChannelMemberAgent {
			t.Fatalf("deleted agent still a member: %+v", members)
		}
	}
}

func TestChannelNotifyOnlyOnCommit(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	conn, err := p.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck
	if _, err := conn.ExecContext(t.Context(), "LISTEN "+service.ChannelNotifyChannelName); err != nil {
		t.Fatal(err)
	}
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "notify"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A failing post (empty thread root in another channel) must emit nothing.
	if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: "missing", Content: "x"}); !errors.Is(err, service.ErrChannelMessageGone) {
		t.Fatalf("expected missing root: %v", err)
	}
	if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "ok"}); err != nil {
		t.Fatal(err)
	}
	events := drainChannelNotifications(t, conn)
	created := 0
	for _, ev := range events {
		if ev == service.ChannelEventMessageCreated {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("message.created notifications: %v", events)
	}
}

func drainChannelNotifications(t *testing.T, conn *sql.Conn) []string {
	t.Helper()
	var out []string
	err := conn.Raw(func(driverConn any) error {
		return collectPgxNotifications(t, driverConn, &out)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func collectPgxNotifications(t *testing.T, driverConn any, out *[]string) error {
	t.Helper()
	conn, ok := driverConn.(*stdlib.Conn)
	if !ok {
		t.Fatalf("unexpected driver connection %T", driverConn)
	}
	for {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		n, err := conn.Conn().WaitForNotification(ctx)
		cancel()
		if err != nil {
			return nil
		}
		var ev service.ChannelEvent
		if err := json.Unmarshal([]byte(n.Payload), &ev); err != nil {
			return err
		}
		*out = append(*out, ev.Type)
	}
}

func TestChannelApprovals(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "ops"},
		[]service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}, {Kind: service.ChannelMemberAgent, ID: f.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	running, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, AuthorID: f.agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Only the person the run acts for can open an approval on it.
	if _, err := p.CreateChannelApproval(f.bob, running.ID, "deploy", map[string]any{"env": "prod"}, "h1", "", 600); !errors.Is(err, service.ErrChannelMessageGone) {
		t.Fatalf("approval on someone else's run: %v", err)
	}
	approval, err := p.CreateChannelApproval(f.alice, running.ID, "deploy", map[string]any{"env": "prod"}, "h1", "", 600)
	if err != nil || approval.Status != service.ChannelApprovalPending {
		t.Fatalf("create: %+v %v", approval, err)
	}
	msg, _ := p.GetChannelMessage(f.bob, ch.ID, running.ID)
	if msg.Approval == nil || msg.Approval.Tool != "deploy" || msg.Approval.Status != "pending" || !strings.Contains(msg.Approval.Arguments, "prod") {
		t.Fatalf("card: %+v", msg.Approval)
	}
	if list, _ := p.ListPendingChannelApprovals(f.alice); len(list) != 1 {
		t.Fatalf("pending for alice: %+v", list)
	}
	if list, _ := p.ListPendingChannelApprovals(f.bob); len(list) != 0 {
		t.Fatalf("pending for bob: %+v", list)
	}
	// Another member, even a channel member, cannot decide.
	if _, err := p.DecideChannelApproval(f.bob, approval.ID, true, false); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("bob decided: %v", err)
	}
	decided, err := p.DecideChannelApproval(f.alice, approval.ID, true, false)
	if err != nil || decided.Status != service.ChannelApprovalApproved || decided.DecidedBy != f.aliceID {
		t.Fatalf("decide: %+v %v", decided, err)
	}
	if _, err := p.DecideChannelApproval(f.alice, approval.ID, false, false); !errors.Is(err, service.ErrChannelApprovalClosed) {
		t.Fatalf("decided twice: %v", err)
	}
	// An expired approval cannot be approved.
	late, err := p.CreateChannelApproval(f.alice, running.ID, "deploy", map[string]any{}, "h2", "", 600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.goqu.Update(p.tableChannelApprovals()).Set(goqu.Record{"expires_at": goqu.L("clock_timestamp() - interval '1 second'")}).Where(goqu.Ex{"id": late.ID}).Executor().ExecContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := p.DecideChannelApproval(f.alice, late.ID, true, false); !errors.Is(err, service.ErrChannelApprovalClosed) || got.Status != service.ChannelApprovalExpired {
		t.Fatalf("approved an expired card: %+v %v", got, err)
	}

	// A run swept after a restart closes its open card, and a card whose run
	// is no longer running cannot be approved.
	open, err := p.CreateChannelApproval(f.alice, running.ID, "deploy", map[string]any{}, "h3", "", 600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.goqu.Update(p.tableChannelMessages()).Set(goqu.Record{"run_heartbeat_at": goqu.L("clock_timestamp() - interval '1 hour'")}).Where(goqu.Ex{"id": running.ID}).Executor().ExecContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := p.FailStaleChannelRuns(t.Context(), 60); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if got, _ := p.GetChannelMessage(f.alice, ch.ID, running.ID); got.Approval == nil || got.Approval.Status != service.ChannelApprovalCancelled {
		t.Fatalf("card after sweep: %+v", got.Approval)
	}
	if list, _ := p.ListPendingChannelApprovals(f.alice); len(list) != 0 {
		t.Fatalf("swept approval still pending: %+v", list)
	}
	if _, err := p.DecideChannelApproval(f.alice, open.ID, true, false); !errors.Is(err, service.ErrChannelApprovalClosed) {
		t.Fatalf("decided a swept card: %v", err)
	}
	stopped, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, AuthorID: f.agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	orphan, err := p.CreateChannelApproval(f.alice, stopped.ID, "deploy", map[string]any{}, "h4", "", 600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.FinishChannelAgentMessage(t.Context(), stopped.ID, service.ChannelAgentResult{Content: "", Status: service.ChannelMessageFailed, Error: "Stopped.", TraceID: ""}); err != nil {
		t.Fatal(err)
	}
	if got, err := p.DecideChannelApproval(f.alice, orphan.ID, true, false); !errors.Is(err, service.ErrChannelApprovalClosed) || got.Status != service.ChannelApprovalCancelled {
		t.Fatalf("approved a card of a finished run: %+v %v", got, err)
	}
}

func TestChannelInbox(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "inbox"},
		[]service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}, {Kind: service.ChannelMemberAgent, ID: f.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	private, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPrivate, Name: "secret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Bob is mentioned in a channel he is in, and in one he is not (invisible).
	if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "@bob look", Mentions: []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: private.ID, Content: "@bob secret", Mentions: []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}}}); err != nil {
		t.Fatal(err)
	}
	dm, err := p.OpenDirectMessage(f.alice, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"hi", "are you there?"} {
		if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: dm.ID, Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	// A pending approval of Bob's own run.
	run, err := p.StartChannelAgentMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, AuthorID: f.agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateChannelApproval(f.bob, run.ID, "deploy", map[string]any{}, "h", "", 600); err != nil {
		t.Fatal(err)
	}

	items, err := p.ListChannelInbox(f.bob, 50)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range items {
		kinds = append(kinds, it.Kind+":"+it.Message.Content)
		if it.Channel.ID == private.ID {
			t.Fatalf("inbox leaked a private channel: %+v", it)
		}
	}
	want := []string{"approval:", "dm:are you there?", "mention:@bob look"}
	if strings.Join(kinds, "|") != strings.Join(want, "|") {
		t.Fatalf("inbox = %v, want %v", kinds, want)
	}
	// Reading the DM clears it; Alice's inbox has nothing of Bob's.
	if _, err := p.MarkChannelRead(f.bob, dm.ID, items[1].Message.ID); err != nil {
		t.Fatal(err)
	}
	items, _ = p.ListChannelInbox(f.bob, 50)
	for _, it := range items {
		if it.Kind == "dm" {
			t.Fatalf("read DM still in inbox: %+v", it)
		}
	}
	if items, _ := p.ListChannelInbox(f.alice, 50); len(items) != 0 {
		t.Fatalf("alice inbox: %+v", items)
	}
}

func pushTestSub(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(make([]byte, 16))
}

func TestChannelPushSubscriptions(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	priv, pub, err := p.WebPushKeys(t.Context())
	if err != nil || priv == "" || pub == "" {
		t.Fatalf("keys: %v", err)
	}
	if priv2, pub2, _ := p.WebPushKeys(t.Context()); priv2 != priv || pub2 != pub {
		t.Fatal("keys are not stable")
	}
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "push"}, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
	if err != nil {
		t.Fatal(err)
	}
	dh, auth := pushTestSub(t)
	if _, err := p.SaveChannelPushDevice(f.bob, "http://push.example.com/x", dh, auth, "", nil, true); !errors.Is(err, service.ErrChannelInvalid) {
		t.Fatalf("http endpoint: %v", err)
	}
	dev, err := p.SaveChannelPushDevice(f.bob, "https://push.example.com/bob", dh, auth, "Laptop", nil, true)
	if err != nil || dev.Host != "push.example.com" || len(dev.Kinds) != len(service.ChannelPushKinds) {
		t.Fatalf("save: %+v %v", dev, err)
	}
	// Re-subscribing the same browser updates in place.
	again, err := p.SaveChannelPushDevice(f.bob, "https://push.example.com/bob", dh, auth, "Laptop", []string{"mention", "bogus"}, false)
	if err != nil || again.ID != dev.ID || strings.Join(again.Kinds, ",") != "mention" || again.Preview {
		t.Fatalf("resave: %+v %v", again, err)
	}
	if list, _ := p.ListChannelPushDevices(f.alice); len(list) != 0 {
		t.Fatalf("alice sees bob's devices: %+v", list)
	}
	if _, err := p.UpdateChannelPushDevice(f.alice, dev.ID, nil, true); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("alice updated bob's device: %v", err)
	}
	targets, err := p.ChannelPushTargets(t.Context(), ch.WorkspaceID, ch.ID, service.ChannelPushMention, []string{f.bobID, f.aliceID})
	if err != nil || len(targets) != 1 || targets[0].Endpoint != "https://push.example.com/bob" || targets[0].Auth != auth {
		t.Fatalf("targets: %+v %v", targets, err)
	}
	if targets, _ := p.ChannelPushTargets(t.Context(), ch.WorkspaceID, ch.ID, service.ChannelPushDM, []string{f.bobID}); len(targets) != 0 {
		t.Fatalf("dm kind not opted in: %+v", targets)
	}
	// Leaving the channel stops delivery.
	if err := p.RemoveChannelMember(f.bob, ch.ID, service.ChannelRef{Kind: service.ChannelMemberUser, ID: f.bobID}); err != nil {
		t.Fatal(err)
	}
	if targets, _ := p.ChannelPushTargets(t.Context(), ch.WorkspaceID, ch.ID, service.ChannelPushMention, []string{f.bobID}); len(targets) != 0 {
		t.Fatalf("non-member still targeted: %+v", targets)
	}
	// The same browser signed in as alice takes the endpoint over.
	if _, err := p.SaveChannelPushDevice(f.alice, "https://push.example.com/bob", dh, auth, "", nil, true); err != nil {
		t.Fatal(err)
	}
	if list, _ := p.ListChannelPushDevices(f.bob); len(list) != 0 {
		t.Fatalf("bob kept a device alice now holds: %+v", list)
	}
	list, _ := p.ListChannelPushDevices(f.alice)
	if err := p.RecordChannelPushResult(t.Context(), list[0].ID, false, true); err != nil {
		t.Fatal(err)
	}
	if list, _ := p.ListChannelPushDevices(f.alice); len(list) != 0 {
		t.Fatalf("gone subscription kept: %+v", list)
	}
}

func TestChannelReactions(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPrivate, Name: "react"}, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "ship it"})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "lol", "👍 nice", "a👍", "+1", "<b>", strings.Repeat("👍", 20)} {
		if _, err := p.SetChannelReaction(f.bob, ch.ID, msg.ID, bad, true); !errors.Is(err, service.ErrChannelInvalid) {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
	for _, good := range []string{"👍", "❤️", "👍🏽", "👨‍👩‍👧", "🎉", "✅", "🇹🇷"} {
		if !validReaction(good) {
			t.Errorf("%q refused", good)
		}
	}
	if _, err := p.SetChannelReaction(f.outsider, ch.ID, msg.ID, "👍", true); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("outsider reacted: %v", err)
	}
	if _, err := p.SetChannelReaction(f.bob, ch.ID, msg.ID, "👍", true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetChannelReaction(f.bob, ch.ID, msg.ID, "👍", true); err != nil {
		t.Fatal(err) // idempotent
	}
	if _, err := p.SetChannelReaction(f.alice, ch.ID, msg.ID, "🎉", true); err != nil {
		t.Fatal(err)
	}
	got, err := p.SetChannelReaction(f.alice, ch.ID, msg.ID, "👍", true)
	if err != nil || len(got) != 2 || got[0].Emoji != "👍" || got[0].Count != 2 || got[1].Emoji != "🎉" {
		t.Fatalf("reactions: %+v %v", got, err)
	}
	read, _ := p.GetChannelMessage(f.bob, ch.ID, msg.ID)
	if len(read.Reactions) != 2 || strings.Join(read.Reactions[0].Users, ",") != f.bobID+","+f.aliceID {
		t.Fatalf("stored copy: %+v", read.Reactions)
	}
	got, _ = p.SetChannelReaction(f.bob, ch.ID, msg.ID, "👍", false)
	if got[0].Count != 1 && got[1].Count != 1 {
		t.Fatalf("after removal: %+v", got)
	}
	if err := p.DeleteChannelMessage(f.alice, ch.ID, msg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetChannelReaction(f.bob, ch.ID, msg.ID, "👍", true); !errors.Is(err, service.ErrChannelMessageGone) {
		t.Fatalf("reacted to deleted: %v", err)
	}
}

func TestChannelPins(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "pins"}, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "decision: ship friday"})
	second, _ := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "runbook link"})
	reply, _ := p.PostChannelMessage(f.bob, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: first.ID, Content: "ok"})

	// A non-member of a public channel can read pins but not pin.
	if _, err := p.SetChannelPin(f.outsider, ch.ID, first.ID, true); !errors.Is(err, service.ErrAccessDenied) {
		t.Fatalf("outsider pinned: %v", err)
	}
	if _, err := p.SetChannelPin(f.bob, ch.ID, reply.ID, true); !errors.Is(err, service.ErrChannelMessageGone) {
		t.Fatalf("pinned a thread reply: %v", err)
	}
	pinned, err := p.SetChannelPin(f.bob, ch.ID, first.ID, true)
	if err != nil || pinned.PinnedAt == "" || pinned.PinnedBy != f.bobID {
		t.Fatalf("pin: %+v %v", pinned, err)
	}
	// Pinning again keeps who pinned it.
	if again, _ := p.SetChannelPin(f.alice, ch.ID, first.ID, true); again.PinnedBy != f.bobID || again.PinnedAt != pinned.PinnedAt {
		t.Fatalf("repin changed the pin: %+v", again)
	}
	if _, err := p.SetChannelPin(f.alice, ch.ID, second.ID, true); err != nil {
		t.Fatal(err)
	}
	list, err := p.ListChannelPins(f.outsider, ch.ID)
	if err != nil || len(list) != 2 || list[0].ID != second.ID {
		t.Fatalf("pins: %+v %v", list, err)
	}
	if un, err := p.SetChannelPin(f.alice, ch.ID, second.ID, false); err != nil || un.PinnedAt != "" {
		t.Fatalf("unpin: %+v %v", un, err)
	}
	// Deleting a pinned message removes the pin.
	if err := p.DeleteChannelMessage(f.alice, ch.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := p.ListChannelPins(f.alice, ch.ID); len(list) != 0 {
		t.Fatalf("pins after delete: %+v", list)
	}
	private, _ := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPrivate, Name: "hidden"}, nil)
	if _, err := p.ListChannelPins(f.outsider, private.ID); !errors.Is(err, service.ErrChannelNotFound) {
		t.Fatalf("outsider read private pins: %v", err)
	}
}

func TestChannelSearch(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	public, _ := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "general"}, nil)
	private, _ := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPrivate, Name: "secret"}, nil)
	post := func(ch *service.Channel, text string) *service.ChannelMessage {
		t.Helper()
		m, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: text})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	post(public, "Deployment of the billing service is scheduled")
	post(public, "Lunch at noon?")
	post(private, "Billing passwords rotate on Friday")
	gone := post(public, "billing draft to delete")
	if err := p.DeleteChannelMessage(f.alice, public.ID, gone.ID); err != nil {
		t.Fatal(err)
	}
	search := func(ctx context.Context, q service.ChannelSearchQuery) []string {
		t.Helper()
		hits, err := p.SearchChannelMessages(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, h := range hits {
			out = append(out, h.Channel.Name+":"+h.Message.Content)
		}
		return out
	}
	// Prefix and case-insensitive; Alice sees both channels.
	if got := search(f.alice, service.ChannelSearchQuery{Text: "BILL"}); len(got) != 2 {
		t.Fatalf("alice: %v", got)
	}
	// Bob is not in the private channel and is not a member of the public
	// one yet, but public channels are searchable.
	if got := search(f.bob, service.ChannelSearchQuery{Text: "billing"}); len(got) != 1 || !strings.HasPrefix(got[0], "general:") {
		t.Fatalf("bob: %v", got)
	}
	// Query syntax is not interpreted.
	if got := search(f.bob, service.ChannelSearchQuery{Text: "billing | ! & ( :* '"}); len(got) != 1 {
		t.Fatalf("syntax: %v", got)
	}
	hits, _ := p.SearchChannelMessages(f.alice, service.ChannelSearchQuery{Text: "deploy billing"})
	if len(hits) != 1 || !strings.Contains(hits[0].Snippet, "«Deployment»") {
		t.Fatalf("snippet: %+v", hits)
	}
	if got := search(f.alice, service.ChannelSearchQuery{Text: "billing", ChannelID: private.ID}); len(got) != 1 {
		t.Fatalf("channel filter: %v", got)
	}
	if got := search(f.alice, service.ChannelSearchQuery{}); len(got) != 0 {
		t.Fatalf("empty query: %v", got)
	}
}

// TestChannelReviewFixes covers defects found in review.
func TestChannelReviewFixes(t *testing.T) {
	f := newChannelFixture(t)
	p := f.p
	ch, err := p.CreateChannel(f.alice, service.Channel{Kind: service.ChannelPublic, Name: "review"},
		[]service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}, {Kind: service.ChannelMemberAgent, ID: f.agent.ID}})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("deleted running answer stays deleted", func(t *testing.T) {
		running, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, AuthorID: f.agent.ID})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.DeleteChannelMessage(f.alice, ch.ID, running.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := p.FinishChannelAgentMessage(t.Context(), running.ID, service.ChannelAgentResult{Content: "secret answer", Status: service.ChannelMessagePosted, Error: "", TraceID: ""}); !errors.Is(err, service.ErrChannelMessageGone) {
			t.Fatalf("finished a deleted answer: %v", err)
		}
		got, _ := p.GetChannelMessage(f.bob, ch.ID, running.ID)
		if got.Content != "" || got.Status == service.ChannelMessageRun {
			t.Fatalf("deleted answer: %+v", got)
		}
	})

	t.Run("long answers are cut on a character boundary", func(t *testing.T) {
		running, err := p.StartChannelAgentMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, AuthorID: f.agent.ID})
		if err != nil {
			t.Fatal(err)
		}
		long := strings.Repeat("ğ", service.ChannelMessageMaxBytes) // 2 bytes each
		done, err := p.FinishChannelAgentMessage(t.Context(), running.ID, service.ChannelAgentResult{Content: long, Status: service.ChannelMessagePosted, Error: strings.Repeat("ş", 1500), TraceID: ""})
		if err != nil {
			t.Fatalf("finish: %v", err)
		}
		if !utf8.ValidString(done.Content) || len(done.Content) > service.ChannelMessageMaxBytes {
			t.Fatalf("content: valid=%v len=%d", utf8.ValidString(done.Content), len(done.Content))
		}
	})

	t.Run("leaving a DM and opening it again", func(t *testing.T) {
		dm, err := p.OpenDirectMessage(f.alice, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.bobID}})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.RemoveChannelMember(f.bob, dm.ID, service.ChannelRef{Kind: service.ChannelMemberUser, ID: f.bobID}); err != nil {
			t.Fatal(err)
		}
		again, err := p.OpenDirectMessage(f.bob, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: f.aliceID}})
		if err != nil || again.ID != dm.ID || !again.IsMember {
			t.Fatalf("reopen: %+v %v", again, err)
		}
	})

	t.Run("empty file ids are a validation error", func(t *testing.T) {
		if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Attachments: []service.ChannelAttachment{{ID: ""}}}); !errors.Is(err, service.ErrChannelInvalid) {
			t.Fatalf("empty ids: %v", err)
		}
	})

	t.Run("read position only accepts real messages", func(t *testing.T) {
		if _, err := p.MarkChannelRead(f.bob, ch.ID, "~~~~~~~~~~~~~~~~~~~~~~~~~~"); err != nil {
			t.Fatal(err)
		}
		msg, _ := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "new"})
		list, _ := p.ListChannels(f.bob, false)
		for _, c := range list {
			if c.ID == ch.ID && (c.Unread == 0 || c.LastReadID > msg.ID) {
				t.Fatalf("a bogus read position hid new messages: %+v", c)
			}
		}
	})

	t.Run("thread replies are the newest page with the root first", func(t *testing.T) {
		root, _ := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, Content: "root"})
		for i := range 5 {
			if _, err := p.PostChannelMessage(f.alice, service.ChannelMessage{ChannelID: ch.ID, ThreadRootID: root.ID, Content: fmt.Sprintf("r%d", i)}); err != nil {
				t.Fatal(err)
			}
		}
		page, err := p.ListChannelMessages(f.bob, ch.ID, service.ChannelMessageQuery{ThreadRootID: root.ID, Limit: 2})
		if err != nil || len(page) != 3 || page[0].ID != root.ID || page[1].Content != "r3" || page[2].Content != "r4" {
			var got []string
			for _, m := range page {
				got = append(got, m.Content)
			}
			t.Fatalf("thread page: %v %v", got, err)
		}
		// Deleting a reply lowers the count.
		if err := p.DeleteChannelMessage(f.alice, ch.ID, page[2].ID); err != nil {
			t.Fatal(err)
		}
		r, _ := p.GetChannelMessage(f.bob, ch.ID, root.ID)
		if r.ReplyCount != 4 {
			t.Fatalf("reply count: %d", r.ReplyCount)
		}
	})
}

func TestChannelAccountDeletionRemovesPersonalAgents(t *testing.T) {
	p, ctx, w, _ := workspaceFixture(t)
	alice := workspaceUser(t, p, "chan-del-alice")
	bob := workspaceUser(t, p, "chan-del-bob")
	aliceCtx := workspaceMember(t, p, ctx, w.ID, alice, "member")
	bobCtx := workspaceMember(t, p, ctx, w.ID, bob, "member")
	personal, err := p.CreateAgent(aliceCtx, service.Agent{Name: "alice-helper", OwnerUserID: alice.ID})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.OpenDirectMessage(aliceCtx, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: bob.ID}, {Kind: service.ChannelMemberAgent, ID: personal.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := p.DeleteAuthUser(ctx, alice.ID); err != nil || !found {
		t.Fatalf("delete: %v %v", found, err)
	}
	members, err := p.ListChannelMembers(bobCtx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.ID == alice.ID || m.ID == personal.ID {
			t.Fatalf("deleted account left a member: %+v", m)
		}
	}
}
