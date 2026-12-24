package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

// ─── Agent runs ───

func (p *Postgres) StartChannelAgentMessage(ctx context.Context, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin channel agent message: %w", err)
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
		return nil, service.ChannelForbidden("agents can answer only in channels the person who asked belongs to")
	}
	n, err := tx.From(p.tableChannelMembers()).Where(goqu.Ex{"channel_id": msg.ChannelID, "member_kind": service.ChannelMemberAgent, "member_id": msg.AuthorID}).CountContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("check agent membership: %w", err)
	}
	if n == 0 {
		return nil, service.ChannelInvalid("agent is not a member of this channel")
	}
	return p.commitAgentMessage(ctx, tx, a, service.ChannelMessage{
		ChannelID: msg.ChannelID, ThreadRootID: msg.ThreadRootID,
		AuthorKind: service.ChannelMemberAgent, AuthorID: msg.AuthorID,
		Status: service.ChannelMessageRun, RunByUserID: a.UserID, TraceID: msg.TraceID, Hop: msg.Hop,
	})
}

func (p *Postgres) commitAgentMessage(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	out, err := p.insertChannelMessage(ctx, tx, a, msg)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit channel agent message: %w", err)
	}
	return out, nil
}

// FinishChannelAgentMessage completes a running answer. It does not resolve a
// caller: message IDs reach it only from the run that created the
// placeholder (server-minted, never from a request). It only updates rows
// still running, so a stopped or swept run cannot be overwritten by a late
// result.
func (p *Postgres) FinishChannelAgentMessage(ctx context.Context, messageID string, result service.ChannelAgentResult) (*service.ChannelMessage, error) {
	status := result.Status
	if status != service.ChannelMessagePosted && status != service.ChannelMessageFailed && status != service.ChannelMessagePassed {
		return nil, service.ChannelInvalid("invalid status")
	}
	content := truncateUTF8(result.Content, service.ChannelMessageMaxBytes-3)
	errText := truncateUTF8(result.Error, 2000)
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin finish channel agent message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var current channelMessageRow
	found, err := tx.From(p.tableChannelMessages()).Select(channelMessageColumns...).
		Where(goqu.Ex{"id": messageID, "status": service.ChannelMessageRun}, goqu.C("deleted_at").IsNull()).ForUpdate(exp.Wait).ScanStructContext(ctx, &current)
	if err != nil {
		return nil, fmt.Errorf("read channel agent message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	// An answer may only address current members, and never its own author.
	members, err := p.channelMemberRefs(ctx, tx, current.ChannelID)
	if err != nil {
		return nil, err
	}
	kept := validMentions(result.Mentions, members)
	out := kept[:0]
	for _, m := range kept {
		if m.Kind != service.ChannelMemberAgent || m.ID != current.AuthorID {
			out = append(out, m)
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	asked := validMentions(result.Consulted, members)
	if asked == nil {
		asked = []service.ChannelRef{}
	}
	askedJSON, err := json.Marshal(asked)
	if err != nil {
		return nil, err
	}
	steps := result.Steps
	if len(steps) > service.ChannelMaxSteps {
		steps = steps[:service.ChannelMaxSteps]
	}
	if steps == nil || status == service.ChannelMessagePassed {
		steps = []service.ChannelRunStep{}
	}
	stepsJSON, err := json.Marshal(steps)
	if err != nil {
		return nil, err
	}
	set := goqu.Record{
		"steps":   string(stepsJSON),
		"content": content, "status": status, "error": errText, "trace_id": result.TraceID, "run_heartbeat_at": nil, "mentions": string(encoded),
		"referenced": string(askedJSON),
	}
	var row channelMessageRow
	if _, err := tx.Update(p.tableChannelMessages()).Set(set).Where(goqu.Ex{"id": messageID}).
		Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("finish channel agent message: %w", err)
	}
	msg := channelMessageRecord(row)
	if len(result.Attachments) > 0 && status != service.ChannelMessagePassed {
		owner := service.AccessPrincipal{UserID: row.RunByUserID, WorkspaceID: row.WorkspaceID}
		if msg.Attachments, err = p.attachChannelFiles(ctx, tx, owner, row.ChannelID, row.ID, result.Attachments); err != nil {
			return nil, err
		}
	}
	// People the answer mentions follow its thread from here on.
	if row.ThreadRootID.Valid && len(msg.Mentions) > 0 && status == service.ChannelMessagePosted {
		var root channelMessageRow
		if _, err := tx.From(p.tableChannelMessages()).Select(channelMessageColumns...).Where(goqu.Ex{"id": row.ThreadRootID.String}).ScanStructContext(ctx, &root); err != nil {
			return nil, fmt.Errorf("read thread root: %w", err)
		}
		if err := p.followThread(ctx, tx, root, msg); err != nil {
			return nil, err
		}
	}
	// A passed answer leaves no reply in its thread.
	if status == service.ChannelMessagePassed && row.ThreadRootID.Valid {
		if err := p.dropThreadReply(ctx, tx, row.ThreadRootID.String); err != nil {
			return nil, err
		}
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: row.WorkspaceID, ChannelID: row.ChannelID, MessageID: row.ID, ThreadID: row.ThreadRootID.String}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit finish channel agent message: %w", err)
	}
	return &msg, nil
}

func (p *Postgres) HeartbeatChannelAgentMessages(ctx context.Context, messageIDs []string) error {
	if len(messageIDs) == 0 {
		return nil
	}
	if _, err := p.goqu.Update(p.tableChannelMessages()).Set(goqu.Record{"run_heartbeat_at": goqu.L("clock_timestamp()")}).
		Where(goqu.C("id").In(messageIDs), goqu.C("status").Eq(service.ChannelMessageRun)).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("heartbeat channel runs: %w", err)
	}
	return nil
}

func (p *Postgres) FailStaleChannelRuns(ctx context.Context, olderThanSeconds int) (int, error) {
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin channel run sweep: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var rows []channelMessageRow
	if err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{
		"status": service.ChannelMessageFailed, "error": "The run was interrupted (server restart or lost worker).", "run_heartbeat_at": nil,
	}).Where(
		goqu.C("status").Eq(service.ChannelMessageRun),
		goqu.L("run_heartbeat_at < clock_timestamp() - make_interval(secs => ?)", olderThanSeconds),
	).Returning(channelMessageColumns...).Executor().ScanStructsContext(ctx, &rows); err != nil {
		return 0, fmt.Errorf("sweep channel runs: %w", err)
	}
	for _, row := range rows {
		if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: row.WorkspaceID, ChannelID: row.ChannelID, MessageID: row.ID, ThreadID: row.ThreadRootID.String}); err != nil {
			return 0, err
		}
	}
	// Their open approval cards close with them: nothing will act on them.
	if len(rows) > 0 {
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		var approvals []channelApprovalRow
		if err := tx.Update(p.tableChannelApprovals()).Set(goqu.Record{"status": service.ChannelApprovalCancelled}).
			Where(goqu.C("message_id").In(ids), goqu.Ex{"status": service.ChannelApprovalPending}).
			Returning(channelApprovalColumns...).Executor().ScanStructsContext(ctx, &approvals); err != nil {
			return 0, fmt.Errorf("cancel approvals of swept runs: %w", err)
		}
		for _, ap := range approvals {
			if err := p.writeApprovalCard(ctx, tx, channelApprovalRecord(ap)); err != nil {
				return 0, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit channel run sweep: %w", err)
	}
	return len(rows), nil
}

func (p *Postgres) NotifyChannelEvent(ctx context.Context, ev service.ChannelEvent) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := p.db.ExecContext(ctx, "SELECT pg_notify($1, $2)", service.ChannelNotifyChannelName, string(payload)); err != nil {
		return fmt.Errorf("notify channel event: %w", err)
	}
	return nil
}

// SetChannelAgentAutoReply turns routing to an agent member on or off.
func (p *Postgres) SetChannelAgentAutoReply(ctx context.Context, channelID, agentID string, on bool) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set auto reply: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return err
	}
	if !state.member || !channelManager(a, state) {
		return service.ChannelForbidden("only channel owners can change auto-reply")
	}
	result, err := tx.Update(p.tableChannelMembers()).Set(goqu.Record{"auto_reply": on}).
		Where(goqu.Ex{"channel_id": channelID, "member_kind": service.ChannelMemberAgent, "member_id": agentID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("set auto reply: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return service.ErrChannelNotFound
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MemberKind: service.ChannelMemberAgent, MemberID: agentID}); err != nil {
		return err
	}
	return tx.Commit()
}

// SetChannelMessageRouting records who answers the caller's own message.
func (p *Postgres) SetChannelMessageRouting(ctx context.Context, channelID, messageID string, routing service.ChannelRouting, referenced []service.ChannelRef) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	if routing.Picked == nil {
		routing.Picked = []service.ChannelRef{}
	}
	if referenced == nil {
		referenced = []service.ChannelRef{}
	}
	routing.Reason = truncateUTF8(routing.Reason, 500)
	encodedRouting, err := json.Marshal(routing)
	if err != nil {
		return err
	}
	encodedRefs, err := json.Marshal(referenced)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set message routing: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var thread sql.NullString
	found, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"routing": string(encodedRouting), "referenced": string(encodedRefs)}).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID, "workspace_id": a.WorkspaceID, "author_kind": service.ChannelMemberUser, "author_id": a.UserID}, goqu.C("deleted_at").IsNull()).
		Returning("thread_root_id").Executor().ScanValContext(ctx, &thread)
	if err != nil {
		return fmt.Errorf("set message routing: %w", err)
	}
	if !found {
		return service.ErrChannelMessageGone
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, ThreadID: thread.String}); err != nil {
		return err
	}
	return tx.Commit()
}
