package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelApprovalStorer = (*Postgres)(nil)

var channelApprovalColumns = []any{
	"id", "workspace_id", "channel_id", "message_id", "agent_id", "run_by_user_id", "tool_name",
	"arguments", "args_hash", "status", "allow_grant", "remember", "decided_by", "decided_at", "created_at", "expires_at",
}

type channelApprovalRow struct {
	ID          string       `db:"id"`
	WorkspaceID string       `db:"workspace_id"`
	ChannelID   string       `db:"channel_id"`
	MessageID   string       `db:"message_id"`
	AgentID     string       `db:"agent_id"`
	RunByUserID string       `db:"run_by_user_id"`
	ToolName    string       `db:"tool_name"`
	Arguments   string       `db:"arguments"`
	ArgsHash    string       `db:"args_hash"`
	Status      string       `db:"status"`
	AllowGrant  string       `db:"allow_grant"`
	Remember    bool         `db:"remember"`
	DecidedBy   string       `db:"decided_by"`
	DecidedAt   sql.NullTime `db:"decided_at"`
	CreatedAt   time.Time    `db:"created_at"`
	ExpiresAt   time.Time    `db:"expires_at"`
}

func (p *Postgres) tableChannelApprovals() exp.IdentifierExpression {
	return p.workspaceTable("channel_approvals")
}

func channelApprovalRecord(row channelApprovalRow) service.ChannelApproval {
	a := service.ChannelApproval{
		ID: row.ID, WorkspaceID: row.WorkspaceID, ChannelID: row.ChannelID, MessageID: row.MessageID,
		AgentID: row.AgentID, RunByUserID: row.RunByUserID, ToolName: row.ToolName, ArgsHash: row.ArgsHash,
		Status: row.Status, AllowGrant: row.AllowGrant, Remember: row.Remember, DecidedBy: row.DecidedBy, DecidedAt: formatNullTime(row.DecidedAt),
		CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano), ExpiresAt: row.ExpiresAt.UTC().Format(time.RFC3339Nano),
	}
	_ = json.Unmarshal([]byte(row.Arguments), &a.Arguments)
	if a.Arguments == nil {
		a.Arguments = map[string]any{}
	}
	return a
}

// channelApprovalCard is the display copy written to the message. Arguments
// are shown to channel members, so they are bounded.
func channelApprovalCard(a service.ChannelApproval) service.ChannelApprovalCard {
	args, _ := json.MarshalIndent(a.Arguments, "", "  ")
	text := string(args)
	if len(text) > service.ChannelApprovalArgsMax {
		text = truncateUTF8(text, service.ChannelApprovalArgsMax) + "\n…"
	}
	return service.ChannelApprovalCard{
		ID: a.ID, Tool: a.ToolName, Arguments: text, Status: a.Status, AllowGrant: a.AllowGrant, Remember: a.Remember, RunByUserID: a.RunByUserID,
		DecidedAt: a.DecidedAt, ExpiresAt: a.ExpiresAt,
	}
}

// writeApprovalCard copies the approval onto its message and notifies.
func (p *Postgres) writeApprovalCard(ctx context.Context, tx *goqu.TxDatabase, a service.ChannelApproval) error {
	card, err := json.Marshal(channelApprovalCard(a))
	if err != nil {
		return err
	}
	var thread sql.NullString
	if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"approval": string(card)}).
		Where(goqu.Ex{"id": a.MessageID}).Returning("thread_root_id").Executor().ScanValContext(ctx, &thread); err != nil {
		return fmt.Errorf("write approval card: %w", err)
	}
	return p.notifyChannel(ctx, tx, service.ChannelEvent{
		Type: service.ChannelEventMessageUpdated, WorkspaceID: a.WorkspaceID, ChannelID: a.ChannelID,
		MessageID: a.MessageID, ThreadID: thread.String,
	})
}

func (p *Postgres) CreateChannelApproval(ctx context.Context, messageID, toolName string, arguments map[string]any, argsHash, allowGrant string, ttlSeconds int) (*service.ChannelApproval, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if ttlSeconds <= 0 {
		ttlSeconds = 600
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		return nil, fmt.Errorf("encode approval arguments: %w", err)
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin create approval: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var msg channelMessageRow
	found, err := tx.From(p.tableChannelMessages()).Select(channelMessageColumns...).Where(goqu.Ex{
		"id": messageID, "workspace_id": a.WorkspaceID, "status": service.ChannelMessageRun,
		"author_kind": service.ChannelMemberAgent, "run_by_user_id": a.UserID,
	}).ForUpdate(exp.Wait).ScanStructContext(ctx, &msg)
	if err != nil {
		return nil, fmt.Errorf("read approval message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	// A new request replaces any earlier one still open on this message.
	if _, err := tx.Update(p.tableChannelApprovals()).Set(goqu.Record{"status": service.ChannelApprovalCancelled}).
		Where(goqu.Ex{"message_id": messageID, "status": service.ChannelApprovalPending}).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("close earlier approvals: %w", err)
	}
	var row channelApprovalRow
	if _, err := tx.Insert(p.tableChannelApprovals()).Rows(goqu.Record{
		"id": ulid.Make().String(), "workspace_id": a.WorkspaceID, "channel_id": msg.ChannelID, "message_id": messageID,
		"agent_id": msg.AuthorID, "run_by_user_id": a.UserID, "tool_name": toolName, "arguments": string(encoded),
		"args_hash": argsHash, "allow_grant": allowGrant, "expires_at": goqu.L("clock_timestamp() + make_interval(secs => ?)", ttlSeconds),
	}).Returning(channelApprovalColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("create approval: %w", err)
	}
	out := channelApprovalRecord(row)
	if err := p.writeApprovalCard(ctx, tx, out); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit create approval: %w", err)
	}
	return &out, nil
}

func (p *Postgres) GetChannelApproval(ctx context.Context, id string) (*service.ChannelApproval, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	var row channelApprovalRow
	found, err := p.goqu.From(p.tableChannelApprovals()).Select(channelApprovalColumns...).
		Where(goqu.Ex{"id": id, "workspace_id": a.WorkspaceID, "run_by_user_id": a.UserID}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get approval: %w", err)
	}
	if !found {
		return nil, service.ErrChannelNotFound
	}
	out := channelApprovalRecord(row)
	return &out, nil
}

// closeApproval moves a pending approval to a terminal status and refreshes
// its card. Only the person the run acts for may change it.
func (p *Postgres) closeApproval(ctx context.Context, id, status string, decided, remember bool) (*service.ChannelApproval, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin close approval: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var current channelApprovalRow
	found, err := tx.From(p.tableChannelApprovals()).Select(channelApprovalColumns...).
		Where(goqu.Ex{"id": id, "workspace_id": a.WorkspaceID, "run_by_user_id": a.UserID}).ForUpdate(exp.Wait).ScanStructContext(ctx, &current)
	if err != nil {
		return nil, fmt.Errorf("read approval: %w", err)
	}
	if !found {
		return nil, service.ErrChannelNotFound
	}
	if current.Status != service.ChannelApprovalPending {
		return nil, service.ErrChannelApprovalClosed
	}
	if decided {
		// Expiry is judged by the database clock, the one that set it.
		var expired bool
		if _, err := tx.From(p.tableChannelApprovals()).Select(goqu.L("expires_at <= clock_timestamp()")).Where(goqu.Ex{"id": id}).ScanValContext(ctx, &expired); err != nil {
			return nil, fmt.Errorf("check approval expiry: %w", err)
		}
		if expired {
			status = service.ChannelApprovalExpired
		}
		// A run that is no longer running (stopped, swept after a restart)
		// will never act on a decision: approving it would mislead.
		var running bool
		if _, err := tx.From(p.tableChannelMessages()).Select(goqu.L("status = ? AND deleted_at IS NULL", service.ChannelMessageRun)).
			Where(goqu.Ex{"id": current.MessageID}).ScanValContext(ctx, &running); err != nil {
			return nil, fmt.Errorf("check approval run: %w", err)
		}
		if !running {
			status = service.ChannelApprovalCancelled
		}
	}
	set := goqu.Record{"status": status}
	if decided && status != service.ChannelApprovalExpired && status != service.ChannelApprovalCancelled {
		set["decided_by"], set["decided_at"] = a.UserID, goqu.L("clock_timestamp()")
	}
	// Only an approval of a card that offers a grant can remember it.
	if remember && status == service.ChannelApprovalApproved && current.AllowGrant != "" {
		set["remember"] = true
	}
	var row channelApprovalRow
	if _, err := tx.Update(p.tableChannelApprovals()).Set(set).Where(goqu.Ex{"id": id}).
		Returning(channelApprovalColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("close approval: %w", err)
	}
	out := channelApprovalRecord(row)
	if err := p.writeApprovalCard(ctx, tx, out); err != nil {
		return nil, err
	}
	// Wake the waiting run on whichever replica holds it.
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{
		Type: service.ChannelEventApprovalDecided, WorkspaceID: out.WorkspaceID, ChannelID: out.ChannelID,
		MessageID: out.MessageID, Detail: out.ID,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit close approval: %w", err)
	}
	if decided && (status == service.ChannelApprovalExpired || status == service.ChannelApprovalCancelled) {
		return &out, service.ErrChannelApprovalClosed
	}
	return &out, nil
}

func (p *Postgres) DecideChannelApproval(ctx context.Context, id string, approve, remember bool) (*service.ChannelApproval, error) {
	status := service.ChannelApprovalDenied
	if approve {
		status = service.ChannelApprovalApproved
	}
	return p.closeApproval(ctx, id, status, true, remember)
}

func (p *Postgres) CloseChannelApproval(ctx context.Context, id, status string) error {
	if status != service.ChannelApprovalExpired && status != service.ChannelApprovalCancelled {
		return service.ChannelInvalid("invalid approval status")
	}
	_, err := p.closeApproval(ctx, id, status, false, false)
	if err == service.ErrChannelApprovalClosed {
		return nil
	}
	return err
}

func (p *Postgres) ListPendingChannelApprovals(ctx context.Context) ([]service.ChannelApproval, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	var rows []channelApprovalRow
	if err := p.goqu.From(p.tableChannelApprovals()).Select(channelApprovalColumns...).
		Where(goqu.Ex{"workspace_id": a.WorkspaceID, "run_by_user_id": a.UserID, "status": service.ChannelApprovalPending},
			goqu.C("expires_at").Gt(goqu.L("clock_timestamp()"))).
		Order(goqu.C("created_at").Desc()).Limit(100).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list approvals: %w", err)
	}
	out := make([]service.ChannelApproval, 0, len(rows))
	for _, row := range rows {
		out = append(out, channelApprovalRecord(row))
	}
	return out, nil
}
