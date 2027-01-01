package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.TaskWorkStorer = (*Postgres)(nil)

const taskWorkMaxNotes = 20

func (p *Postgres) tableTaskWork() exp.IdentifierExpression { return p.workspaceTable("task_work") }

type taskWorkRow struct {
	TaskID          string         `db:"task_id"`
	Title           sql.NullString `db:"title"`
	WorkspaceID     string         `db:"workspace_id"`
	OwnerUserID     string         `db:"owner_user_id"`
	Status          string         `db:"status"`
	Data            []byte         `db:"data"`
	Notes           []byte         `db:"notes"`
	Activity        string         `db:"activity"`
	ChannelID       string         `db:"channel_id"`
	ThreadRootID    string         `db:"thread_root_id"`
	RunID           string         `db:"run_id"`
	ProvenanceRunID string         `db:"provenance_run_id"`
	UpdatedAt       time.Time      `db:"updated_at"`
}

var taskWorkColumns = []any{
	"task_id", "workspace_id", "owner_user_id", "status", "data", "notes", "activity",
	"channel_id", "thread_root_id", "run_id", "provenance_run_id", "updated_at",
}

func taskWorkRecord(r taskWorkRow) (*service.TaskWork, error) {
	w := &service.TaskWork{
		TaskID: r.TaskID, Title: r.Title.String, WorkspaceID: r.WorkspaceID, OwnerUserID: r.OwnerUserID, Status: r.Status,
		Activity: r.Activity, ChannelID: r.ChannelID, ThreadRootID: r.ThreadRootID,
		UpdatedAt: r.UpdatedAt.UTC().Format(time.RFC3339), RunID: r.RunID, ProvenanceRunID: r.ProvenanceRunID,
	}
	if err := json.Unmarshal(r.Data, &w.TaskWorkData); err != nil {
		return nil, fmt.Errorf("decode task work: %w", err)
	}
	if err := json.Unmarshal(r.Notes, &w.Notes); err != nil {
		return nil, fmt.Errorf("decode task work notes: %w", err)
	}
	return w, nil
}

// taskWorkSelect joins the task for its title and its read scope.
func (p *Postgres) taskWorkSelect(ctx context.Context) (*goqu.SelectDataset, error) {
	scope, err := p.businessReadScope(ctx, p.tableTasks)
	if err != nil {
		return nil, err
	}
	columns := []any{goqu.I("t.title").As("title")}
	for _, c := range taskWorkColumns {
		columns = append(columns, goqu.I("w."+c.(string)))
	}
	visible := p.goqu.From(p.tableTasks).Select("id", "title").Where(scope)
	return p.goqu.From(p.tableTaskWork().As("w")).Join(visible.As("t"), goqu.On(goqu.I("t.id").Eq(goqu.I("w.task_id")))).Select(columns...), nil
}

func (p *Postgres) GetTaskWork(ctx context.Context, taskID string) (*service.TaskWork, error) {
	ds, err := p.taskWorkSelect(ctx)
	if err != nil {
		return nil, err
	}
	var row taskWorkRow
	found, err := ds.Where(goqu.I("w.task_id").Eq(taskID)).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get task work: %w", err)
	}
	if !found {
		return nil, service.ErrTaskWorkNotFound
	}
	return taskWorkRecord(row)
}

func (p *Postgres) ListTaskWork(ctx context.Context, limit int) ([]service.TaskWork, error) {
	ds, err := p.taskWorkSelect(ctx)
	if err != nil {
		return nil, err
	}
	var rows []taskWorkRow
	if err := ds.Order(goqu.I("w.updated_at").Desc()).Limit(uint(limit)).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list task work: %w", err)
	}
	out := make([]service.TaskWork, 0, len(rows))
	for _, row := range rows {
		w, err := taskWorkRecord(row)
		if err != nil {
			return nil, err
		}
		if w.Deliverable != nil {
			w.Deliverable.Diff, w.Deliverable.Text = "", ""
		}
		out = append(out, *w)
	}
	return out, nil
}

// syncTaskWorkStatus keeps the task's own status in step with its work. All
// waiting is in_review: blocked counts as finished for cleanup.
func (p *Postgres) syncTaskWorkStatus(ctx context.Context, tx *goqu.TxDatabase, w *service.TaskWork) error {
	status := map[string]string{
		service.TaskWorkRunning: service.TaskStatusInProgress, service.TaskWorkWaiting: service.TaskStatusInReview,
		service.TaskWorkDone: service.TaskStatusDone, service.TaskWorkCancelled: service.TaskStatusCancelled,
	}[w.Status]
	if status == "" {
		return nil
	}
	now := time.Now().UTC()
	set := goqu.Record{"status": status, "updated_at": now}
	for column := range taskStatusStamps(status, "", "", "", now) {
		set[column] = goqu.COALESCE(goqu.C(column), now)
	}
	if w.Status == service.TaskWorkDone && w.Deliverable != nil {
		set["result"] = w.Deliverable.Text
	}
	if _, err := tx.Update(p.tableTasks).Set(set).Where(goqu.C("id").Eq(w.TaskID)).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("update task status: %w", err)
	}
	return nil
}

func (p *Postgres) ChangeTaskWork(ctx context.Context, taskID string, create bool, change func(*service.TaskWork) error) (*service.TaskWork, error) {
	b, err := p.beginBusinessWrite(ctx, p.tableTasks, "tasks.write", taskID)
	if err != nil {
		return nil, err
	}
	defer b.tx.Rollback() //nolint:errcheck
	var title string
	found, err := b.tx.From(p.tableTasks).Select("title").Where(b.predicate, goqu.C("id").Eq(taskID)).ForUpdate(exp.Wait).ScanValContext(ctx, &title)
	if err != nil {
		return nil, fmt.Errorf("lock task: %w", err)
	}
	if !found || b.actor.UserID == "" {
		return nil, service.ErrTaskWorkNotFound
	}
	var row taskWorkRow
	found, err = b.tx.From(p.tableTaskWork()).Select(taskWorkColumns...).Where(goqu.C("task_id").Eq(taskID)).ForUpdate(exp.Wait).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("lock task work: %w", err)
	}
	w := &service.TaskWork{TaskID: taskID, WorkspaceID: b.actor.WorkspaceID, OwnerUserID: b.actor.UserID, Status: service.TaskWorkDraft, Notes: []string{}}
	if found {
		if w, err = taskWorkRecord(row); err != nil {
			return nil, err
		}
	} else if !create {
		return nil, service.ErrTaskWorkNotFound
	}
	// The work runs with its owner's access, so nobody else may steer it.
	if w.OwnerUserID != b.actor.UserID {
		return nil, service.ErrAccessDenied
	}
	if err := change(w); err != nil {
		return nil, err
	}
	data, err := json.Marshal(w.TaskWorkData)
	if err != nil {
		return nil, err
	}
	record := goqu.Record{
		"task_id": taskID, "workspace_id": w.WorkspaceID, "owner_user_id": w.OwnerUserID, "status": w.Status, "data": string(data),
		"channel_id": w.ChannelID, "thread_root_id": w.ThreadRootID, "run_id": w.RunID, "provenance_run_id": w.ProvenanceRunID,
		"activity": "", "cancel_requested": false, "updated_at": goqu.L("clock_timestamp()"),
	}
	if w.Status == service.TaskWorkRunning {
		record["heartbeat_at"] = goqu.L("clock_timestamp()")
	}
	if _, err := b.tx.Insert(p.tableTaskWork()).Rows(record).OnConflict(goqu.DoUpdate("task_id", record)).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("save task work: %w", err)
	}
	if err := p.syncTaskWorkStatus(ctx, b.tx, w); err != nil {
		return nil, err
	}
	if err := b.tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit task work: %w", err)
	}
	w.Title = title
	return w, nil
}

// ownTaskWork matches the caller's own work.
func (p *Postgres) ownTaskWork(ctx context.Context) (goqu.Ex, error) {
	a, err := p.businessPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if a.UserID == "" {
		return nil, service.ErrAccessDenied
	}
	return goqu.Ex{"workspace_id": a.WorkspaceID, "owner_user_id": a.UserID}, nil
}

func (p *Postgres) AddTaskWorkNote(ctx context.Context, taskID, note string) error {
	own, err := p.ownTaskWork(ctx)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal([]string{note})
	if err != nil {
		return err
	}
	return p.touchTaskWork(ctx, goqu.Record{"notes": goqu.L("notes || ?::jsonb", string(encoded)), "updated_at": goqu.L("clock_timestamp()")},
		own, goqu.Ex{"task_id": taskID, "status": service.TaskWorkRunning}, goqu.L("jsonb_array_length(notes) < ?", taskWorkMaxNotes))
}

func (p *Postgres) StopTaskWork(ctx context.Context, taskID string) error {
	own, err := p.ownTaskWork(ctx)
	if err != nil {
		return err
	}
	return p.touchTaskWork(ctx, goqu.Record{"cancel_requested": true}, own, goqu.Ex{"task_id": taskID, "status": service.TaskWorkRunning})
}

func (p *Postgres) touchTaskWork(ctx context.Context, set goqu.Record, where ...exp.Expression) error {
	res, err := p.goqu.Update(p.tableTaskWork()).Set(set).Where(where...).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("update task work: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return service.ErrTaskWorkLost
	}
	return nil
}

func (p *Postgres) TaskWorkInThread(ctx context.Context, channelID, threadRootID string) (string, error) {
	own, err := p.ownTaskWork(ctx)
	if err != nil {
		return "", err
	}
	var id string
	_, err = p.goqu.From(p.tableTaskWork()).Select("task_id").Where(own, goqu.Ex{
		"channel_id": channelID, "thread_root_id": threadRootID, "status": []string{service.TaskWorkRunning, service.TaskWorkWaiting},
	}).Order(goqu.C("updated_at").Desc()).Limit(1).ScanValContext(ctx, &id)
	if err != nil {
		return "", fmt.Errorf("find task work of thread: %w", err)
	}
	return id, nil
}

func (p *Postgres) SaveTaskWork(ctx context.Context, w *service.TaskWork) error {
	data, err := json.Marshal(w.TaskWorkData)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin task work: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	// The task row is locked first, as in ChangeTaskWork; losing the work
	// below rolls this back.
	if err := p.syncTaskWorkStatus(ctx, tx, w); err != nil {
		return err
	}
	set := goqu.Record{"data": string(data), "status": w.Status, "updated_at": goqu.L("clock_timestamp()"), "heartbeat_at": goqu.L("clock_timestamp()")}
	if w.Status != service.TaskWorkRunning {
		set["activity"] = ""
	}
	res, err := tx.Update(p.tableTaskWork()).Set(set).Where(goqu.Ex{"task_id": w.TaskID, "run_id": w.RunID, "status": service.TaskWorkRunning}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("save task work: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return service.ErrTaskWorkLost
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit task work: %w", err)
	}
	return nil
}

func (p *Postgres) TakeTaskWorkNotes(ctx context.Context, taskID, runID string) ([]string, error) {
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin task work notes: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	key := goqu.Ex{"task_id": taskID, "run_id": runID}
	var raw []byte
	found, err := tx.From(p.tableTaskWork()).Select("notes").Where(key).ForUpdate(exp.Wait).ScanValContext(ctx, &raw)
	if err != nil {
		return nil, fmt.Errorf("read task work notes: %w", err)
	}
	var notes []string
	if !found || json.Unmarshal(raw, &notes) != nil || len(notes) == 0 {
		return nil, nil
	}
	if _, err := tx.Update(p.tableTaskWork()).Set(goqu.Record{"notes": "[]"}).Where(key).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("take task work notes: %w", err)
	}
	return notes, tx.Commit()
}

func (p *Postgres) HoldTaskWork(ctx context.Context, taskID, runID, activity string) (bool, error) {
	var stop bool
	found, err := p.goqu.Update(p.tableTaskWork()).Set(goqu.Record{"heartbeat_at": goqu.L("clock_timestamp()"), "activity": activity}).
		Where(goqu.Ex{"task_id": taskID, "run_id": runID, "status": service.TaskWorkRunning}).
		Returning("cancel_requested").Executor().ScanValContext(ctx, &stop)
	if err != nil {
		return false, fmt.Errorf("hold task work: %w", err)
	}
	if !found {
		return true, service.ErrTaskWorkLost
	}
	return stop, nil
}

func (p *Postgres) ReleaseTaskWork(ctx context.Context, taskID, runID string) error {
	return p.touchTaskWork(ctx, goqu.Record{"heartbeat_at": nil}, goqu.Ex{"task_id": taskID, "run_id": runID, "status": service.TaskWorkRunning})
}

func (p *Postgres) ClaimStaleTaskWork(ctx context.Context, runID string) (*service.TaskWork, error) {
	stale := p.goqu.From(p.tableTaskWork().As("w")).Select("task_id").Where(
		goqu.C("status").Eq(service.TaskWorkRunning),
		goqu.L("NOT EXISTS (SELECT 1 FROM ? main WHERE main.task_id = ?)", p.tableTaskWork(), goqu.L("w.data->'parent'->>'task_id'")),
		goqu.Or(goqu.C("heartbeat_at").IsNull(), goqu.L("heartbeat_at < clock_timestamp() - make_interval(secs => ?)", service.TaskWorkStaleAfter.Seconds())),
	).Limit(1).ForUpdate(exp.SkipLocked)
	var row taskWorkRow
	found, err := p.goqu.Update(p.tableTaskWork()).Set(goqu.Record{"run_id": runID, "heartbeat_at": goqu.L("clock_timestamp()")}).
		Where(goqu.C("task_id").In(stale)).Returning(taskWorkColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("claim task work: %w", err)
	}
	if !found {
		return nil, nil
	}
	return taskWorkRecord(row)
}
