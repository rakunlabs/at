package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

// Resume requests for background runs cut short by a shutdown.

func (p *Postgres) MarkPlaygroundRunResume(ctx context.Context, owner, conversationID, runID string) error {
	if owner == "" || conversationID == "" || runID == "" || len(runID) > 128 {
		return service.ErrPlaygroundNotFound
	}
	_, err := p.goqu.Update(p.tablePlaygroundChats).Set(goqu.Record{
		"resume_run_id": runID, "resume_requested_at": goqu.L("clock_timestamp()"),
	}).Where(goqu.Ex{"id": conversationID, "owner_user_id": owner}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("mark run resume: %w", err)
	}
	return nil
}

func (p *Postgres) ClearPlaygroundRunResume(ctx context.Context, owner, conversationID string) error {
	if owner == "" || conversationID == "" {
		return service.ErrPlaygroundNotFound
	}
	_, err := p.goqu.Update(p.tablePlaygroundChats).Set(goqu.Record{"resume_run_id": "", "resume_requested_at": nil}).
		Where(goqu.Ex{"id": conversationID, "owner_user_id": owner}, goqu.I("resume_run_id").Neq("")).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("clear run resume: %w", err)
	}
	return nil
}

// TakePlaygroundRunResumes clears and returns the pending requests in one
// statement, so two replicas starting together never resume the same run.
func (p *Postgres) TakePlaygroundRunResumes(ctx context.Context, maxAge time.Duration, limit uint) ([]service.PlaygroundRunResume, error) {
	out := []service.PlaygroundRunResume{}
	if limit == 0 || limit > 200 {
		limit = 200
	}
	cutoff := time.Now().Add(-maxAge)
	// Stale requests are dropped without being resumed.
	if _, err := p.goqu.Update(p.tablePlaygroundChats).Set(goqu.Record{"resume_run_id": "", "resume_requested_at": nil}).
		Where(goqu.I("resume_run_id").Neq(""), goqu.I("resume_requested_at").Lt(cutoff)).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("drop stale run resumes: %w", err)
	}
	pending := p.goqu.From(p.tablePlaygroundChats).Select("id").
		Where(goqu.I("resume_run_id").Neq("")).Order(goqu.I("resume_requested_at").Asc()).Limit(limit).ForUpdate(goqu.SkipLocked)
	var rows []struct {
		ID    string `db:"id"`
		Owner string `db:"owner_user_id"`
		RunID string `db:"run_id"`
	}
	// RETURNING sees the new (cleared) values, so the old run ID is read
	// through a self-join on the locked rows.
	err := p.goqu.Update(p.tablePlaygroundChats.As("c")).
		Set(goqu.Record{"resume_run_id": "", "resume_requested_at": nil}).
		From(p.goqu.From(p.tablePlaygroundChats).Select("id", goqu.C("resume_run_id").As("old_run_id")).Where(goqu.I("id").In(pending)).As("o")).
		Where(goqu.I("c.id").Eq(goqu.I("o.id"))).
		Returning(goqu.I("c.id").As("id"), goqu.I("c.owner_user_id").As("owner_user_id"), goqu.I("o.old_run_id").As("run_id")).
		Executor().ScanStructsContext(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("take run resumes: %w", err)
	}
	for _, row := range rows {
		if row.RunID != "" {
			out = append(out, service.PlaygroundRunResume{OwnerUserID: row.Owner, ConversationID: row.ID, RunID: row.RunID})
		}
	}
	return out, nil
}
