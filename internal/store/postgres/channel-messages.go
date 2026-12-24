package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// ─── Messages ───

func (p *Postgres) visibleChannelForRead(ctx context.Context, a service.AccessPrincipal, channelID string) error {
	n, err := p.goqu.From(p.tableChannels().As("c")).Where(goqu.I("c.id").Eq(channelID), p.channelVisible(a)).CountContext(ctx)
	if err != nil {
		return fmt.Errorf("check channel: %w", err)
	}
	if n == 0 {
		return service.ErrChannelNotFound
	}
	return nil
}

func (p *Postgres) ListChannelMessages(ctx context.Context, channelID string, q service.ChannelMessageQuery) ([]service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 || limit > service.ChannelPageLimit {
		limit = 50
	}
	ds := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).Where(goqu.C("channel_id").Eq(channelID), goqu.C("status").Neq(service.ChannelMessagePassed))
	var root *service.ChannelMessage
	if q.ThreadRootID != "" {
		// Replies page like the timeline (newest page by default); the root
		// is always included, first, so a long thread still shows what it
		// answers.
		ds = ds.Where(goqu.C("thread_root_id").Eq(q.ThreadRootID))
		var r channelMessageRow
		found, err := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).
			Where(goqu.Ex{"id": q.ThreadRootID, "channel_id": channelID}, goqu.C("thread_root_id").IsNull()).ScanStructContext(ctx, &r)
		if err != nil {
			return nil, fmt.Errorf("read thread root: %w", err)
		}
		if found && q.Before == "" && q.After == "" {
			m := channelMessageRecord(r)
			root = &m
		}
	} else {
		ds = ds.Where(goqu.C("thread_root_id").IsNull())
	}
	if q.After != "" {
		ds = ds.Where(goqu.C("id").Gt(q.After))
	}
	if q.Before != "" {
		ds = ds.Where(goqu.C("id").Lt(q.Before))
	}
	// The newest page is the default; after= pages forward from a cursor.
	descending := q.After == ""
	if descending {
		ds = ds.Order(goqu.C("id").Desc())
	} else {
		ds = ds.Order(goqu.C("id").Asc())
	}
	var rows []channelMessageRow
	if err := ds.Limit(uint(limit)).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channel messages: %w", err)
	}
	out := make([]service.ChannelMessage, 0, len(rows))
	for _, row := range rows {
		out = append(out, channelMessageRecord(row))
	}
	if descending {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	if root != nil {
		out = append([]service.ChannelMessage{*root}, out...)
	}
	if err := p.attachThreadState(ctx, a, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Postgres) ListChannelAgentReplies(ctx context.Context, channelID string, rootIDs []string, perRoot int) (map[string][]service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	out := map[string][]service.ChannelMessage{}
	if len(rootIDs) == 0 || perRoot <= 0 {
		return out, nil
	}
	if len(rootIDs) > service.ChannelPageLimit {
		rootIDs = rootIDs[:service.ChannelPageLimit]
	}
	inner := p.goqu.From(p.tableChannelMessages()).
		Select(append(append([]any{}, channelMessageColumns...), goqu.L("ROW_NUMBER() OVER (PARTITION BY thread_root_id ORDER BY id DESC)").As("rn"))...).
		Where(
			goqu.C("channel_id").Eq(channelID), goqu.C("thread_root_id").In(rootIDs),
			goqu.C("author_kind").Eq(service.ChannelMemberAgent), goqu.C("status").Eq(service.ChannelMessagePosted),
			goqu.C("deleted_at").IsNull(),
		)
	var rows []channelMessageRow
	if err := p.goqu.From(inner.As("t")).Select(channelMessageColumns...).Where(goqu.C("rn").Lte(perRoot)).
		Order(goqu.C("id").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channel agent replies: %w", err)
	}
	for _, row := range rows {
		m := channelMessageRecord(row)
		out[m.ThreadRootID] = append(out[m.ThreadRootID], m)
	}
	return out, nil
}

func (p *Postgres) GetChannelMessage(ctx context.Context, channelID, messageID string) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	var row channelMessageRow
	found, err := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get channel message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	msg := []service.ChannelMessage{channelMessageRecord(row)}
	if err := p.attachThreadState(ctx, a, msg); err != nil {
		return nil, err
	}
	return &msg[0], nil
}

// insertChannelMessage writes a message in a locked channel: it validates
// the thread root, bumps the root's reply counters and the channel's
// activity time, and notifies subscribers in the same transaction.
func (p *Postgres) insertChannelMessage(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	if len(msg.Content) > service.ChannelMessageMaxBytes {
		return nil, service.ChannelInvalid("message is too long")
	}
	var root any
	var parent channelMessageRow
	if msg.ThreadRootID != "" {
		found, err := tx.From(p.tableChannelMessages()).Select(channelMessageColumns...).
			Where(goqu.Ex{"id": msg.ThreadRootID, "channel_id": msg.ChannelID}).ForUpdate(exp.Wait).ScanStructContext(ctx, &parent)
		if err != nil {
			return nil, fmt.Errorf("read thread root: %w", err)
		}
		if !found {
			return nil, service.ErrChannelMessageGone
		}
		if parent.ThreadRootID.Valid {
			return nil, service.ChannelInvalid("replies are one level deep; reply to the thread's first message")
		}
		if parent.DeletedAt.Valid {
			return nil, service.ChannelInvalid("cannot reply to a deleted message")
		}
		root = msg.ThreadRootID
	}
	mentions := msg.Mentions
	if mentions == nil {
		mentions = []service.ChannelRef{}
	}
	encoded, err := json.Marshal(mentions)
	if err != nil {
		return nil, err
	}
	status := msg.Status
	if status == "" {
		status = service.ChannelMessagePosted
	}
	record := goqu.Record{
		"id": ulid.Make().String(), "channel_id": msg.ChannelID, "workspace_id": a.WorkspaceID,
		"thread_root_id": root, "author_kind": msg.AuthorKind, "author_id": msg.AuthorID,
		"content": msg.Content, "mentions": string(encoded), "status": status,
		"run_by_user_id": msg.RunByUserID, "trace_id": msg.TraceID, "hop": msg.Hop,
	}
	if msg.Via != nil {
		via, err := json.Marshal(msg.Via)
		if err != nil {
			return nil, err
		}
		record["via"] = string(via)
	}
	if status == service.ChannelMessageRun {
		record["run_heartbeat_at"] = goqu.L("clock_timestamp()")
	}
	var row channelMessageRow
	if _, err := tx.Insert(p.tableChannelMessages()).Rows(record).Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("post channel message: %w", err)
	}
	if root != nil {
		if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{
			"reply_count": goqu.L("reply_count + 1"), "last_reply_at": goqu.L("clock_timestamp()"),
		}).Where(goqu.Ex{"id": msg.ThreadRootID}).Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("update thread root: %w", err)
		}
		if err := p.followThread(ctx, tx, parent, channelMessageRecord(row)); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Update(p.tableChannels()).Set(goqu.Record{"updated_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": msg.ChannelID}).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("touch channel: %w", err)
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{
		Type: service.ChannelEventMessageCreated, WorkspaceID: a.WorkspaceID, ChannelID: msg.ChannelID,
		MessageID: row.ID, ThreadID: msg.ThreadRootID,
	}); err != nil {
		return nil, err
	}
	out := channelMessageRecord(row)
	return &out, nil
}

// validMentions keeps only mentions of current members, so a stored message
// never claims to address somebody who could not read it.
func validMentions(mentions, members []service.ChannelRef) []service.ChannelRef {
	in := map[service.ChannelRef]bool{}
	for _, m := range members {
		in[m] = true
	}
	out := []service.ChannelRef{}
	seen := map[service.ChannelRef]bool{}
	for _, m := range mentions {
		if in[m] && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func (p *Postgres) PostChannelMessage(ctx context.Context, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	msg.Content = strings.TrimRight(msg.Content, " \t\r\n")
	files := msg.Attachments[:0:0]
	for _, f := range msg.Attachments {
		if f.ID != "" {
			files = append(files, f)
		}
	}
	msg.Attachments = files
	if strings.TrimSpace(msg.Content) == "" && len(msg.Attachments) == 0 {
		return nil, service.ChannelInvalid("message is empty")
	}
	if len(msg.Attachments) > service.ChannelFilesPerMessage {
		return nil, service.ChannelInvalid("attach at most %d files per message", service.ChannelFilesPerMessage)
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin post channel message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, msg.ChannelID)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	if !state.member {
		// Posting in a public channel joins it, as speaking in a room does.
		if state.row.Kind != service.ChannelPublic {
			return nil, service.ErrChannelNotFound
		}
		if err := p.insertChannelMembers(ctx, tx, a, msg.ChannelID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: a.UserID}}, ""); err != nil {
			return nil, err
		}
		if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: msg.ChannelID, MemberKind: service.ChannelMemberUser, MemberID: a.UserID}); err != nil {
			return nil, err
		}
	}
	members, err := p.channelMemberRefs(ctx, tx, msg.ChannelID)
	if err != nil {
		return nil, err
	}
	mentions := validMentions(msg.Mentions, members)
	// A direct message with exactly one agent is a conversation with it:
	// every message addresses the agent, so nobody has to type @name.
	// What automation posts there wakes the agent only when it names it.
	if state.row.Kind == service.ChannelDM && msg.Via == nil {
		var agents []service.ChannelRef
		for _, m := range members {
			if m.Kind == service.ChannelMemberAgent {
				agents = append(agents, m)
			}
		}
		if len(agents) == 1 && len(members) == 2 && len(mentions) == 0 {
			mentions = agents
		}
	}
	out, err := p.insertChannelMessage(ctx, tx, a, service.ChannelMessage{
		ChannelID: msg.ChannelID, ThreadRootID: msg.ThreadRootID,
		AuthorKind: service.ChannelMemberUser, AuthorID: a.UserID,
		Content: msg.Content, Mentions: mentions, Via: msg.Via,
	})
	if err != nil {
		return nil, err
	}
	if len(msg.Attachments) > 0 {
		if out.Attachments, err = p.attachChannelFiles(ctx, tx, a, msg.ChannelID, out.ID, msg.Attachments); err != nil {
			return nil, err
		}
	}
	// Whoever writes in the timeline has read it. A reply says nothing about
	// the timeline (followThread moves the thread's position), and what
	// automation posts says nothing about the person at all.
	if out.ThreadRootID == "" && out.Via == nil {
		position, err := p.channelReadPosition(ctx, tx, msg.ChannelID, "", out.ID, true)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Update(p.tableChannelMembers()).Set(goqu.Record{"last_read_message_id": position}).Where(
			goqu.Ex{"channel_id": msg.ChannelID, "member_kind": service.ChannelMemberUser, "member_id": a.UserID},
			goqu.C("last_read_message_id").Lt(position),
		).Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("advance read position: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit post channel message: %w", err)
	}
	return out, nil
}

func (p *Postgres) EditChannelMessage(ctx context.Context, channelID, messageID, content string) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	content = strings.TrimRight(content, " \t\r\n")
	if strings.TrimSpace(content) == "" {
		return nil, service.ChannelInvalid("message is empty")
	}
	if len(content) > service.ChannelMessageMaxBytes {
		return nil, service.ChannelInvalid("message is too long")
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin edit channel message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	var row channelMessageRow
	found, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"content": content, "edited_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID, "author_kind": service.ChannelMemberUser, "author_id": a.UserID}, goqu.C("deleted_at").IsNull()).
		Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("edit channel message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, ThreadID: row.ThreadRootID.String}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit edit channel message: %w", err)
	}
	msg := channelMessageRecord(row)
	return &msg, nil
}

// DeleteChannelMessage blanks a message but keeps its row, so thread
// structure and read positions stay valid. Authors delete their own; channel
// owners and workspace administrators may delete any.
func (p *Postgres) DeleteChannelMessage(ctx context.Context, channelID, messageID string) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete channel message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return err
	}
	// A passed answer is already hidden and already left its thread's count.
	where := []exp.Expression{goqu.Ex{"id": messageID, "channel_id": channelID}, goqu.C("deleted_at").IsNull(), goqu.C("status").Neq(service.ChannelMessagePassed)}
	if !state.member || !channelManager(a, state) {
		// Authors may also delete an agent answer they started.
		where = append(where, goqu.Or(
			goqu.Ex{"author_kind": service.ChannelMemberUser, "author_id": a.UserID},
			goqu.Ex{"author_kind": service.ChannelMemberAgent, "run_by_user_id": a.UserID},
		))
	}
	var thread sql.NullString
	// Everything the message carried goes; a running answer becomes failed so
	// its run cannot finish it back to life.
	found, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{
		"content": "", "mentions": "[]", "attachments": "[]", "reactions": "[]", "referenced": "[]", "steps": "[]",
		"routing": "{}", "approval": nil, "error": "", "pinned_at": nil, "pinned_by": "",
		"status":     goqu.L("CASE WHEN status = ? THEN ? ELSE status END", service.ChannelMessageRun, service.ChannelMessageFailed),
		"deleted_at": goqu.L("clock_timestamp()"),
	}).Where(where...).Returning("thread_root_id").Executor().ScanValContext(ctx, &thread)
	if err != nil {
		return fmt.Errorf("delete channel message: %w", err)
	}
	if !found {
		return service.ErrChannelMessageGone
	}
	if _, err := tx.Delete(p.workspaceTable("channel_reactions")).Where(goqu.Ex{"message_id": messageID}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("delete message reactions: %w", err)
	}
	if _, err := tx.Update(p.workspaceTable("channel_approvals")).Set(goqu.Record{"status": service.ChannelApprovalCancelled}).
		Where(goqu.Ex{"message_id": messageID, "status": service.ChannelApprovalPending}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("cancel message approvals: %w", err)
	}
	if thread.Valid {
		if err := p.dropThreadReply(ctx, tx, thread.String); err != nil {
			return err
		}
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageDeleted, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, ThreadID: thread.String}); err != nil {
		return err
	}
	return tx.Commit()
}

// dropThreadReply takes one reply off a thread root: the count goes down and
// the last reply time is recomputed from the replies that are still shown,
// so a thread whose only reply was deleted or passed shows no reply time.
func (p *Postgres) dropThreadReply(ctx context.Context, tx *goqu.TxDatabase, rootID string) error {
	last := p.goqu.From(p.tableChannelMessages().As("r")).Select(goqu.MAX("r.created_at")).Where(
		goqu.I("r.thread_root_id").Eq(rootID), goqu.I("r.deleted_at").IsNull(), goqu.I("r.status").Neq(service.ChannelMessagePassed),
	)
	if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{
		"reply_count":   goqu.L("GREATEST(reply_count - 1, 0)"),
		"last_reply_at": last,
	}).Where(goqu.Ex{"id": rootID}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("update thread root: %w", err)
	}
	return nil
}
