package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChatSubagentStorer = (*Postgres)(nil)

type chatSubagentRunRow struct {
	ID             string         `db:"id"`
	WorkspaceID    string         `db:"workspace_id"`
	OwnerUserID    string         `db:"owner_user_id"`
	ConversationID sql.NullString `db:"conversation_id"`
	ContinuesRunID string         `db:"continues_run_id"`
	AgentID        string         `db:"agent_id"`
	AgentName      string         `db:"agent_name"`
	Description    string         `db:"description"`
	Task           string         `db:"task"`
	Model          string         `db:"model"`
	Status         string         `db:"status"`
	Result         string         `db:"result"`
	Error          string         `db:"error"`
	Artifacts      []byte         `db:"artifacts"`
	ArtifactsNote  string         `db:"artifacts_note"`
	TraceID        string         `db:"trace_id"`
	ParentTraceID  string         `db:"parent_trace_id"`
	History        []byte         `db:"history"`
	EventCount     int            `db:"event_count"`
	Reported       bool           `db:"reported"`
	Activity       string         `db:"activity"`
	CreatedAt      time.Time      `db:"created_at"`
	StartedAt      sql.NullTime   `db:"started_at"`
	CompletedAt    sql.NullTime   `db:"completed_at"`
	ModelCalls     int            `db:"model_calls"`
	UnpricedCalls  int            `db:"unpriced_calls"`
	InputTokens    int64          `db:"input_tokens"`
	OutputTokens   int64          `db:"output_tokens"`
	CostCents      float64        `db:"cost_cents"`
}

var chatSubagentRunColumns = []any{
	"id", "workspace_id", "owner_user_id", "conversation_id", "continues_run_id", "agent_id", "agent_name",
	"description", "task", "model", "status", "result", "error", "artifacts", "artifacts_note", "trace_id",
	"parent_trace_id", "history", "event_count", "reported", "activity", "created_at", "started_at", "completed_at",
	"model_calls", "unpriced_calls", "input_tokens", "output_tokens", "cost_cents",
}

func (p *Postgres) chatSubagentRuns() exp.IdentifierExpression {
	return p.workspaceTable("chat_subagent_runs")
}

func (p *Postgres) chatSubagentEvents() exp.IdentifierExpression {
	return p.workspaceTable("chat_subagent_events")
}

func chatSubagentRunFromRow(row chatSubagentRunRow, withHistory bool) (*service.ChatSubagentRun, error) {
	run := &service.ChatSubagentRun{
		ID: row.ID, WorkspaceID: row.WorkspaceID, OwnerUserID: row.OwnerUserID, ConversationID: row.ConversationID.String,
		ContinuesRunID: row.ContinuesRunID, AgentID: row.AgentID, AgentName: row.AgentName, Description: row.Description,
		Task: row.Task, Model: row.Model, Status: row.Status, Result: row.Result, Error: row.Error,
		ArtifactsNote: row.ArtifactsNote, TraceID: row.TraceID, ParentTraceID: row.ParentTraceID,
		EventCount: row.EventCount, Reported: row.Reported, Activity: row.Activity, CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
	run.ChatSubagentUsage = service.ChatSubagentUsage{
		ModelCalls: row.ModelCalls, UnpricedCalls: row.UnpricedCalls, InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, CostCents: row.CostCents,
	}
	if len(row.Artifacts) > 0 && string(row.Artifacts) != "[]" && string(row.Artifacts) != "null" {
		run.Artifacts = json.RawMessage(row.Artifacts)
	}
	if row.StartedAt.Valid {
		run.StartedAt = row.StartedAt.Time.UTC().Format(time.RFC3339Nano)
	}
	if row.CompletedAt.Valid {
		run.CompletedAt = row.CompletedAt.Time.UTC().Format(time.RFC3339Nano)
	}
	if withHistory && len(row.History) > 0 {
		run.History = json.RawMessage(row.History)
	}
	return run, nil
}

func (p *Postgres) CreateChatSubagentRun(ctx context.Context, run service.ChatSubagentRun) (*service.ChatSubagentRun, error) {
	if run.ID == "" || run.OwnerUserID == "" || run.WorkspaceID == "" {
		return nil, fmt.Errorf("subagent run needs an id, owner and workspace")
	}
	record := goqu.Record{
		"id": run.ID, "workspace_id": run.WorkspaceID, "owner_user_id": run.OwnerUserID,
		"continues_run_id": run.ContinuesRunID, "agent_id": run.AgentID, "agent_name": run.AgentName,
		"description": run.Description, "task": run.Task, "model": run.Model, "status": service.ChatSubagentQueued,
		"trace_id": run.TraceID, "parent_trace_id": run.ParentTraceID,
	}
	if run.ConversationID != "" {
		// A conversation of another account (or none) is not linked.
		var owner string
		found, err := p.goqu.From(p.tablePlaygroundChats).Select("owner_user_id").Where(goqu.Ex{"id": run.ConversationID}).ScanValContext(ctx, &owner)
		if err != nil {
			return nil, fmt.Errorf("read subagent conversation: %w", err)
		}
		if found && owner == run.OwnerUserID {
			record["conversation_id"] = run.ConversationID
		}
	}
	if _, err := p.goqu.Insert(p.chatSubagentRuns()).Rows(record).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("create subagent run: %w", err)
	}
	return p.GetChatSubagentRun(ctx, run.OwnerUserID, run.WorkspaceID, run.ID)
}

func (p *Postgres) getChatSubagentRun(ctx context.Context, owner, workspaceID, id string, withHistory bool) (*service.ChatSubagentRun, error) {
	if owner == "" || id == "" {
		return nil, service.ErrChatSubagentNotFound
	}
	var row chatSubagentRunRow
	found, err := p.goqu.From(p.chatSubagentRuns()).Select(chatSubagentRunColumns...).
		Where(goqu.Ex{"id": id, "owner_user_id": owner, "workspace_id": workspaceID}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get subagent run: %w", err)
	}
	if !found {
		return nil, service.ErrChatSubagentNotFound
	}
	return chatSubagentRunFromRow(row, withHistory)
}

func (p *Postgres) GetChatSubagentRun(ctx context.Context, owner, workspaceID, id string) (*service.ChatSubagentRun, error) {
	return p.getChatSubagentRun(ctx, owner, workspaceID, id, true)
}

func (p *Postgres) ListChatSubagentRuns(ctx context.Context, owner, workspaceID, conversationID string, ids []string) ([]service.ChatSubagentRun, error) {
	where := goqu.Ex{"owner_user_id": owner, "workspace_id": workspaceID}
	switch {
	case len(ids) > 0:
		if len(ids) > 200 {
			ids = ids[:200]
		}
		where["id"] = ids
	case conversationID != "":
		where["conversation_id"] = conversationID
	default:
		return []service.ChatSubagentRun{}, nil
	}
	var rows []chatSubagentRunRow
	if err := p.goqu.From(p.chatSubagentRuns()).Select(chatSubagentRunColumns...).Where(where).
		Order(goqu.C("created_at").Asc(), goqu.C("id").Asc()).Limit(500).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list subagent runs: %w", err)
	}
	out := make([]service.ChatSubagentRun, 0, len(rows))
	for _, row := range rows {
		run, err := chatSubagentRunFromRow(row, false)
		if err != nil {
			return nil, err
		}
		out = append(out, *run)
	}
	return out, nil
}

func (p *Postgres) UpdateChatSubagentRun(ctx context.Context, owner, workspaceID, id string, update service.ChatSubagentUpdate) error {
	values := goqu.Record{"heartbeat_at": goqu.L("clock_timestamp()")}
	if update.Status != nil {
		values["status"] = *update.Status
	}
	if update.Result != nil {
		values["result"] = *update.Result
	}
	if update.Error != nil {
		values["error"] = *update.Error
	}
	if update.Artifacts != nil {
		values["artifacts"] = string(update.Artifacts)
	}
	if update.ArtifactsNote != nil {
		values["artifacts_note"] = *update.ArtifactsNote
	}
	if update.History != nil {
		values["history"] = string(update.History)
	}
	if update.Started {
		values["started_at"] = goqu.L("clock_timestamp()")
	}
	if update.Completed {
		values["completed_at"] = goqu.L("clock_timestamp()")
	}
	result, err := p.goqu.Update(p.chatSubagentRuns()).Set(values).
		Where(goqu.Ex{"id": id, "owner_user_id": owner, "workspace_id": workspaceID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("update subagent run: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return service.ErrChatSubagentNotFound
	}
	return nil
}

func (p *Postgres) AddChatSubagentUsage(ctx context.Context, runID string, usage service.ChatSubagentUsage) error {
	if _, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{
		"model_calls":    goqu.L("model_calls + ?", usage.ModelCalls),
		"unpriced_calls": goqu.L("unpriced_calls + ?", usage.UnpricedCalls),
		"input_tokens":   goqu.L("input_tokens + ?", usage.InputTokens),
		"output_tokens":  goqu.L("output_tokens + ?", usage.OutputTokens),
		"cost_cents":     goqu.L("cost_cents + ?", usage.CostCents),
	}).Where(goqu.Ex{"id": runID}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("add subagent usage: %w", err)
	}
	return nil
}

func (p *Postgres) AppendChatSubagentEvent(ctx context.Context, runID, kind, activity string, data map[string]any) (int, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return 0, fmt.Errorf("encode subagent event: %w", err)
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin subagent event: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var seq int
	set := goqu.Record{"event_count": goqu.L("event_count + 1"), "heartbeat_at": goqu.L("clock_timestamp()")}
	if activity != "" {
		set["activity"] = service.ClipChatSubagentText(activity, 300)
	}
	found, err := tx.Update(p.chatSubagentRuns()).Set(set).
		Where(goqu.Ex{"id": runID}).Returning("event_count").Executor().ScanValContext(ctx, &seq)
	if err != nil {
		return 0, fmt.Errorf("count subagent event: %w", err)
	}
	if !found {
		return 0, service.ErrChatSubagentNotFound
	}
	if seq <= service.ChatSubagentEventsMax {
		if _, err := tx.Insert(p.chatSubagentEvents()).Rows(goqu.Record{"run_id": runID, "seq": seq, "kind": kind, "data": string(encoded)}).Executor().ExecContext(ctx); err != nil {
			return 0, fmt.Errorf("store subagent event: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit subagent event: %w", err)
	}
	return seq, nil
}

func (p *Postgres) ListChatSubagentEvents(ctx context.Context, owner, workspaceID, id string, after, limit int) ([]service.ChatSubagentEvent, error) {
	if _, err := p.getChatSubagentRun(ctx, owner, workspaceID, id, false); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	var rows []struct {
		Seq       int       `db:"seq"`
		Kind      string    `db:"kind"`
		Data      []byte    `db:"data"`
		CreatedAt time.Time `db:"created_at"`
	}
	if err := p.goqu.From(p.chatSubagentEvents()).Select("seq", "kind", "data", "created_at").
		Where(goqu.Ex{"run_id": id}, goqu.C("seq").Gt(after)).Order(goqu.C("seq").Asc()).Limit(uint(limit)).
		ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list subagent events: %w", err)
	}
	out := make([]service.ChatSubagentEvent, 0, len(rows))
	for _, row := range rows {
		event := service.ChatSubagentEvent{Seq: row.Seq, Kind: row.Kind, CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano)}
		if err := json.Unmarshal(row.Data, &event.Data); err != nil {
			return nil, fmt.Errorf("decode subagent event: %w", err)
		}
		out = append(out, event)
	}
	return out, nil
}

func (p *Postgres) RequestChatSubagentCancel(ctx context.Context, owner, workspaceID, id string) error {
	if _, err := p.getChatSubagentRun(ctx, owner, workspaceID, id, false); err != nil {
		return err
	}
	_, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{"cancel_requested": true}).
		Where(goqu.Ex{"id": id, "status": []string{service.ChatSubagentQueued, service.ChatSubagentRunning}}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("cancel subagent run: %w", err)
	}
	return nil
}

func (p *Postgres) HeartbeatChatSubagentRun(ctx context.Context, id string) (bool, error) {
	var cancel bool
	found, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{"heartbeat_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": id}).Returning("cancel_requested").Executor().ScanValContext(ctx, &cancel)
	if err != nil {
		return false, fmt.Errorf("heartbeat subagent run: %w", err)
	}
	if !found {
		return false, service.ErrChatSubagentNotFound
	}
	return cancel, nil
}

func (p *Postgres) MarkChatSubagentRunsReported(ctx context.Context, owner, workspaceID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > 200 {
		ids = ids[:200]
	}
	_, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{"reported": true}).
		Where(goqu.Ex{"id": ids, "owner_user_id": owner, "workspace_id": workspaceID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("mark subagent runs reported: %w", err)
	}
	return nil
}

// ClaimChatSubagentReports marks the finished, unreported runs of a
// conversation (or of ids, for an unsaved chat) reported and returns them,
// oldest first. The update is the claim: two callers never get the same run.
func (p *Postgres) ClaimChatSubagentReports(ctx context.Context, owner, workspaceID, conversationID string, ids []string) ([]service.ChatSubagentRun, error) {
	where := goqu.Ex{
		"owner_user_id": owner, "workspace_id": workspaceID, "reported": false,
		"status": []string{service.ChatSubagentCompleted, service.ChatSubagentFailed, service.ChatSubagentCancelled},
	}
	switch {
	case len(ids) > 0:
		if len(ids) > 200 {
			ids = ids[:200]
		}
		where["id"] = ids
	case conversationID != "":
		where["conversation_id"] = conversationID
	default:
		return []service.ChatSubagentRun{}, nil
	}
	var rows []chatSubagentRunRow
	if err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{"reported": true}).Where(where).
		Returning(chatSubagentRunColumns...).Executor().ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("claim subagent reports: %w", err)
	}
	out := make([]service.ChatSubagentRun, 0, len(rows))
	for _, row := range rows {
		run, err := chatSubagentRunFromRow(row, false)
		if err != nil {
			return nil, err
		}
		out = append(out, *run)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (p *Postgres) LinkChatSubagentRuns(ctx context.Context, owner, workspaceID, conversationID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > 200 {
		ids = ids[:200]
	}
	if _, err := p.GetPlaygroundConversation(ctx, owner, conversationID); err != nil {
		return err
	}
	_, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{"conversation_id": conversationID}).
		Where(goqu.Ex{"id": ids, "owner_user_id": owner, "workspace_id": workspaceID, "conversation_id": nil}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("link subagent runs: %w", err)
	}
	return nil
}

func (p *Postgres) FailStaleChatSubagentRuns(ctx context.Context, staleSeconds int) (int, error) {
	result, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{
		"status": service.ChatSubagentFailed, "error": "The server running this subagent stopped before it finished.",
		"completed_at": goqu.L("clock_timestamp()"),
	}).Where(
		goqu.Ex{"status": []string{service.ChatSubagentQueued, service.ChatSubagentRunning}},
		goqu.C("heartbeat_at").Lt(goqu.L(fmt.Sprintf("clock_timestamp() - interval '%d seconds'", staleSeconds))),
	).Executor().ExecContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("fail stale subagent runs: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return int(n), nil
}
