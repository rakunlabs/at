package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/query"
	"github.com/rakunlabs/types"
)

// ─── Workflow CRUD ───

type workflowRow struct {
	WorkspaceID   string        `db:"workspace_id"`
	ID            string        `db:"id"`
	Name          string        `db:"name"`
	Description   string        `db:"description"`
	Graph         types.RawJSON `db:"graph"`
	ActiveVersion *int          `db:"active_version"`
	CreatedAt     time.Time     `db:"created_at"`
	UpdatedAt     time.Time     `db:"updated_at"`
	CreatedBy     string        `db:"created_by"`
	UpdatedBy     string        `db:"updated_by"`
	OwnerUserID   string        `db:"owner_user_id"`
}

var workflowColumns = []any{"id", "name", "description", "graph", "active_version", "created_at", "updated_at", "created_by", "updated_by", "workspace_id", "owner_user_id"}

func (row *workflowRow) scanTargets() []any {
	return []any{&row.ID, &row.Name, &row.Description, &row.Graph, &row.ActiveVersion, &row.CreatedAt, &row.UpdatedAt, &row.CreatedBy, &row.UpdatedBy, &row.WorkspaceID, &row.OwnerUserID}
}

// workflowOwnerVisible limits workflows to workspace ones plus the caller's
// own personal ones. Platform administrators also see other accounts'
// personal workflows (listing and recovery), matching skills and agents.
func workflowOwnerVisible(ctx context.Context, a service.AccessPrincipal) exp.Expression {
	_, hasPrincipal := service.AccessPrincipalFromContext(ctx)
	if !hasPrincipal && service.LegacyWorkspaceAccessFromContext(ctx) {
		return goqu.C("owner_user_id").Eq("")
	}
	if a.PlatformAdmin {
		return goqu.L("TRUE")
	}
	return goqu.Or(goqu.C("owner_user_id").Eq(""), goqu.C("owner_user_id").Eq(a.UserID))
}

func (p *Postgres) workflowVisibilityScope(ctx context.Context) (exp.Expression, service.AccessPrincipal, error) {
	a, err := p.businessPrincipal(ctx)
	if err != nil {
		return nil, service.AccessPrincipal{}, err
	}
	base, err := businessPredicate(a, "workflows.read", "id")
	if err != nil {
		return nil, service.AccessPrincipal{}, err
	}
	return goqu.And(base, workflowOwnerVisible(ctx, a)), a, nil
}

func workflowScope(owner string) string {
	if owner != "" {
		return "personal"
	}
	return "workspace"
}

// beginWorkflowWrite opens a write on one workflow: the caller's own personal
// workflow, or a workspace workflow with workflows.write. The row is locked;
// the returned predicate is workspace-only so it also fits tables keyed by
// workflow_id. It reports the workflow's owner.
func (p *Postgres) beginWorkflowWrite(ctx context.Context, id string) (*businessWrite, string, error) {
	w, err := p.beginBusinessWrite(ctx, p.tableWorkflows, "workflows.read", id)
	if err != nil {
		return nil, "", err
	}
	var owner string
	predicate := ownedResourceWritePredicate(w.actor, "workflows.write")
	if w.actor.Allows("workflows.write", service.AccessResource{WorkspaceID: w.actor.WorkspaceID, ID: id}) {
		// A grant for this workflow (possibly resource-scoped) admits workspace
		// workflows; personal ones stay with their owner.
		predicate = goqu.And(goqu.C("workspace_id").Eq(w.actor.WorkspaceID),
			goqu.Or(goqu.C("owner_user_id").Eq(""), goqu.C("owner_user_id").Eq(w.actor.UserID)))
		if w.actor.PlatformAdmin {
			predicate = goqu.C("workspace_id").Eq(w.actor.WorkspaceID)
		}
	}
	found, err := w.tx.From(p.tableWorkflows).Select("owner_user_id").
		Where(predicate, goqu.C("id").Eq(id)).
		ForUpdate(goqu.Wait).ScanValContext(ctx, &owner)
	if err != nil {
		_ = w.tx.Rollback()
		return nil, "", fmt.Errorf("lock workflow: %w", err)
	}
	if !found {
		_ = w.tx.Rollback()
		return nil, "", service.ErrAccessResourceNotFound
	}
	return w, owner, nil
}

func (p *Postgres) ListWorkflows(ctx context.Context, q *query.Query) (*service.ListResult[service.Workflow], error) {
	scope, _, err := p.workflowVisibilityScope(ctx)
	if err != nil {
		return nil, err
	}
	sql, total, err := p.buildListQueryWhere(ctx, p.tableWorkflows, q, scope, workflowColumns...)
	if err != nil {
		return nil, fmt.Errorf("build list workflows query: %w", err)
	}

	rows, err := p.db.QueryContext(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("list workflows: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var items []service.Workflow
	for rows.Next() {
		var row workflowRow
		if err := rows.Scan(row.scanTargets()...); err != nil {
			return nil, fmt.Errorf("scan workflow row: %w", err)
		}

		w, err := workflowRowToRecord(row)
		if err != nil {
			return nil, err
		}
		items = append(items, *w)
	}

	offset, limit := getPagination(q)

	return &service.ListResult[service.Workflow]{
		Data: items,
		Meta: service.ListMeta{
			Total:  total,
			Offset: offset,
			Limit:  limit,
		},
	}, rows.Err()
}

func (p *Postgres) GetWorkflow(ctx context.Context, id string) (*service.Workflow, error) {
	scope, _, err := p.workflowVisibilityScope(ctx)
	if err != nil {
		return nil, err
	}
	query, _, err := p.goqu.From(p.tableWorkflows).
		Select(workflowColumns...).
		Where(scope, goqu.I("id").Eq(id)).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build get workflow query: %w", err)
	}

	var row workflowRow
	err = p.db.QueryRowContext(ctx, query).Scan(row.scanTargets()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow %q: %w", id, err)
	}

	return workflowRowToRecord(row)
}

func (p *Postgres) GetWorkflowByName(ctx context.Context, name string) (*service.Workflow, error) {
	scope, actor, err := p.workflowVisibilityScope(ctx)
	if err != nil {
		return nil, err
	}
	// A personal workflow may share its name with a workspace one; the
	// caller's own wins, then the workspace's, never another account's.
	query, _, err := p.goqu.From(p.tableWorkflows).
		Select(workflowColumns...).
		Where(scope, goqu.I("name").Eq(name), goqu.Or(goqu.C("owner_user_id").Eq(""), goqu.C("owner_user_id").Eq(actor.UserID))).
		Order(goqu.L("CASE WHEN owner_user_id = ? THEN 0 WHEN owner_user_id = '' THEN 1 ELSE 2 END", actor.UserID).Asc()).
		Limit(1).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build get workflow by name query: %w", err)
	}

	var row workflowRow
	err = p.db.QueryRowContext(ctx, query).Scan(row.scanTargets()...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow by name %q: %w", name, err)
	}

	return workflowRowToRecord(row)
}

func (p *Postgres) CreateWorkflow(ctx context.Context, w service.Workflow) (*service.Workflow, error) {
	bw, err := p.beginBusinessWrite(ctx, p.tableWorkflows, "workflows.read", "")
	if err != nil {
		return nil, err
	}
	defer bw.tx.Rollback() //nolint:errcheck
	if w.WorkspaceID != "" && w.WorkspaceID != bw.actor.WorkspaceID {
		return nil, service.ErrAccessDenied
	}
	if w.OwnerUserID != "" {
		if w.OwnerUserID != bw.actor.UserID {
			return nil, service.ErrAccessDenied
		}
	} else if !bw.actor.Allows("workflows.write", service.AccessResource{WorkspaceID: bw.actor.WorkspaceID}) {
		return nil, service.ErrAccessDenied
	}
	if err = p.workflowReferences(ctx, bw, w.Graph, w.OwnerUserID != ""); err != nil {
		return nil, err
	}
	graphJSON, err := json.Marshal(w.Graph)
	if err != nil {
		return nil, fmt.Errorf("marshal workflow graph: %w", err)
	}

	id := ulid.Make().String()
	now := time.Now().UTC().Truncate(time.Microsecond) // postgres precision

	query, _, err := p.goqu.Insert(p.tableWorkflows).Rows(
		goqu.Record{
			"workspace_id":  bw.actor.WorkspaceID,
			"owner_user_id": w.OwnerUserID,
			"id":            id,
			"name":          w.Name,
			"description":   w.Description,
			"graph":         types.RawJSON(graphJSON),
			"created_at":    now,
			"updated_at":    now,
			"created_by":    w.CreatedBy,
			"updated_by":    w.UpdatedBy,
		},
	).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build insert workflow query: %w", err)
	}

	if _, err := bw.tx.ExecContext(ctx, query); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: a workflow named %q already exists", service.ErrWorkspaceConflict, w.Name)
		}
		return nil, fmt.Errorf("create workflow %q: %w", w.Name, err)
	}
	if err = bw.tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit workflow: %w", err)
	}

	return &service.Workflow{
		WorkspaceID: bw.actor.WorkspaceID,
		OwnerUserID: w.OwnerUserID,
		Scope:       workflowScope(w.OwnerUserID),
		ID:          id,
		Name:        w.Name,
		Description: w.Description,
		Graph:       w.Graph,
		CreatedAt:   now.Format(time.RFC3339),
		UpdatedAt:   now.Format(time.RFC3339Nano),
		CreatedBy:   w.CreatedBy,
		UpdatedBy:   w.UpdatedBy,
	}, nil
}

func (p *Postgres) UpdateWorkflow(ctx context.Context, id string, w service.Workflow) (*service.Workflow, error) {
	bw, owner, err := p.beginWorkflowWrite(ctx, id)
	if err != nil {
		if errors.Is(err, service.ErrAccessResourceNotFound) {
			return nil, nil
		}
		return nil, err
	}
	defer bw.tx.Rollback() //nolint:errcheck
	if w.WorkspaceID != "" && w.WorkspaceID != bw.actor.WorkspaceID {
		return nil, service.ErrAccessDenied
	}
	if err = p.workflowReferences(ctx, bw, w.Graph, owner != ""); err != nil {
		return nil, err
	}
	if w.ExpectedUpdatedAt != "" {
		// beginWorkflowWrite holds the row lock, so this cannot race a save.
		var updatedAt time.Time
		if _, err := bw.tx.From(p.tableWorkflows).Select("updated_at").Where(bw.predicate, goqu.C("id").Eq(id)).ScanValContext(ctx, &updatedAt); err != nil {
			return nil, fmt.Errorf("read workflow revision: %w", err)
		}
		current := service.Workflow{UpdatedAt: updatedAt.Format(time.RFC3339Nano)}
		if err := current.CheckExpected(w.ExpectedUpdatedAt); err != nil {
			return nil, err
		}
	}
	graphJSON, err := json.Marshal(w.Graph)
	if err != nil {
		return nil, fmt.Errorf("marshal workflow graph: %w", err)
	}

	now := time.Now().UTC()

	query, _, err := p.goqu.Update(p.tableWorkflows).Set(
		goqu.Record{
			"name":        w.Name,
			"description": w.Description,
			"graph":       types.RawJSON(graphJSON),
			"updated_at":  now,
			"updated_by":  w.UpdatedBy,
		},
	).Where(bw.predicate, goqu.I("id").Eq(id)).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build update workflow query: %w", err)
	}

	res, err := bw.tx.ExecContext(ctx, query)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: a workflow named %q already exists", service.ErrWorkspaceConflict, w.Name)
		}
		return nil, fmt.Errorf("update workflow %q: %w", id, err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("rows affected: %w", err)
	}
	if affected == 0 {
		return nil, nil
	}
	if err = bw.tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit workflow update: %w", err)
	}

	return p.GetWorkflow(ctx, id)
}

func (p *Postgres) DeleteWorkflow(ctx context.Context, id string) error {
	bw, _, err := p.beginWorkflowWrite(ctx, id)
	if err != nil {
		if errors.Is(err, service.ErrAccessResourceNotFound) {
			return nil
		}
		return err
	}
	defer bw.tx.Rollback() //nolint:errcheck
	query, _, err := p.goqu.Delete(p.tableWorkflows).
		Where(bw.predicate, goqu.I("id").Eq(id)).
		ToSQL()
	if err != nil {
		return fmt.Errorf("build delete workflow query: %w", err)
	}

	_, err = bw.tx.ExecContext(ctx, query)
	if err != nil {
		return fmt.Errorf("delete workflow %q: %w", id, err)
	}

	return bw.tx.Commit()
}

// workflowRowToRecord converts a database row to a Workflow.
func workflowRowToRecord(row workflowRow) (*service.Workflow, error) {
	var graph service.WorkflowGraph
	if err := json.Unmarshal(row.Graph, &graph); err != nil {
		return nil, fmt.Errorf("unmarshal workflow graph for %q: %w", row.ID, err)
	}

	return &service.Workflow{
		WorkspaceID:   row.WorkspaceID,
		OwnerUserID:   row.OwnerUserID,
		Scope:         workflowScope(row.OwnerUserID),
		ID:            row.ID,
		Name:          row.Name,
		Description:   row.Description,
		Graph:         graph,
		ActiveVersion: row.ActiveVersion,
		CreatedAt:     row.CreatedAt.Format(time.RFC3339),
		UpdatedAt:     row.UpdatedAt.Format(time.RFC3339Nano),
		CreatedBy:     row.CreatedBy,
		UpdatedBy:     row.UpdatedBy,
	}, nil
}

// insertWorkflowCopy inserts a new workflow from source's graph into the given
// scope (owner "" = workspace), validating its references for that scope.
func (p *Postgres) insertWorkflowCopy(ctx context.Context, bw *businessWrite, src workflowRow, name, owner, by string) (string, error) {
	var graph service.WorkflowGraph
	if err := json.Unmarshal(src.Graph, &graph); err != nil {
		return "", fmt.Errorf("unmarshal workflow graph for %q: %w", src.ID, err)
	}
	// Trigger nodes point at the source's trigger rows; the copy gets its own
	// when it is first saved, so a copied schedule does not start firing on
	// its own and a webhook alias does not collide with the original's.
	for i := range graph.Nodes {
		if _, ok := graph.Nodes[i].Data["trigger_id"]; ok {
			delete(graph.Nodes[i].Data, "trigger_id")
			delete(graph.Nodes[i].Data, "alias")
		}
	}
	graphJSON, err := json.Marshal(graph)
	if err != nil {
		return "", fmt.Errorf("marshal workflow graph: %w", err)
	}
	src.Graph = types.RawJSON(graphJSON)
	if err := p.workflowReferences(ctx, bw, graph, owner != ""); err != nil {
		return "", err
	}
	id := ulid.Make().String()
	now := time.Now().UTC()
	_, err = bw.tx.Insert(p.tableWorkflows).Rows(goqu.Record{
		"workspace_id": bw.actor.WorkspaceID, "owner_user_id": owner, "id": id,
		"name": name, "description": src.Description, "graph": src.Graph,
		"created_at": now, "updated_at": now, "created_by": by, "updated_by": by,
	}).Executor().ExecContext(ctx)
	if err != nil {
		if isUniqueViolation(err) {
			return "", fmt.Errorf("%w: a workflow named %q already exists there", service.ErrWorkspaceConflict, name)
		}
		return "", fmt.Errorf("copy workflow %q: %w", src.Name, err)
	}
	return id, nil
}

// PublishWorkflowToWorkspace copies the caller's own personal workflow into
// the workspace as an independent workflow. The personal one is unchanged.
func (p *Postgres) PublishWorkflowToWorkspace(ctx context.Context, id, by string) (*service.Workflow, error) {
	bw, err := p.beginBusinessWrite(ctx, p.tableWorkflows, "workflows.write", "")
	if err != nil {
		return nil, err
	}
	defer bw.tx.Rollback() //nolint:errcheck
	var src workflowRow
	found, err := bw.tx.From(p.tableWorkflows).Select(workflowColumns...).Where(
		goqu.C("workspace_id").Eq(bw.actor.WorkspaceID),
		goqu.C("id").Eq(id),
		goqu.C("owner_user_id").Eq(bw.actor.UserID),
	).ForShare(goqu.Wait).ScanStructContext(ctx, &src)
	if err != nil {
		return nil, fmt.Errorf("load personal workflow for publish: %w", err)
	}
	if !found || bw.actor.UserID == "" {
		return nil, service.ErrAccessResourceNotFound
	}
	newID, err := p.insertWorkflowCopy(ctx, bw, src, src.Name, "", by)
	if err != nil {
		return nil, err
	}
	if err := bw.tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit workflow publish: %w", err)
	}
	return p.GetWorkflow(ctx, newID)
}

// DuplicateWorkflow copies a workflow the caller can see under the next free
// "<name> N" name. The copy stays in the source's scope when the caller may
// write there; a workspace workflow duplicated without workflows.write becomes
// the caller's personal copy. Versions and triggers are not copied.
func (p *Postgres) DuplicateWorkflow(ctx context.Context, id, by string) (*service.Workflow, error) {
	scope, _, err := p.workflowVisibilityScope(ctx)
	if err != nil {
		return nil, err
	}
	bw, err := p.beginBusinessWrite(ctx, p.tableWorkflows, "workflows.read", "")
	if err != nil {
		return nil, err
	}
	defer bw.tx.Rollback() //nolint:errcheck
	var src workflowRow
	found, err := bw.tx.From(p.tableWorkflows).Select(workflowColumns...).
		Where(scope, goqu.C("id").Eq(id)).ForShare(goqu.Wait).ScanStructContext(ctx, &src)
	if err != nil {
		return nil, fmt.Errorf("load workflow for duplicate: %w", err)
	}
	if !found {
		return nil, service.ErrAccessResourceNotFound
	}
	owner := src.OwnerUserID
	if owner == "" && !bw.actor.Allows("workflows.write", service.AccessResource{WorkspaceID: bw.actor.WorkspaceID}) {
		owner = bw.actor.UserID
	}
	if owner != "" && owner != bw.actor.UserID {
		// Another account's personal workflow (platform administrator view):
		// the copy belongs to the caller.
		owner = bw.actor.UserID
	}
	if owner == "" && bw.actor.UserID == "" && src.OwnerUserID != "" {
		return nil, service.ErrAccessDenied
	}
	var names []string
	if err := bw.tx.From(p.tableWorkflows).Select("name").Where(
		goqu.C("workspace_id").Eq(bw.actor.WorkspaceID),
		goqu.C("owner_user_id").Eq(owner),
		goqu.C("name").Like(escapeLike(service.WorkflowCopyBase(src.Name))+"%"),
	).ScanValsContext(ctx, &names); err != nil {
		return nil, fmt.Errorf("list workflow names: %w", err)
	}
	newID, err := p.insertWorkflowCopy(ctx, bw, src, service.NextWorkflowCopyName(src.Name, names), owner, by)
	if err != nil {
		return nil, err
	}
	if err := bw.tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit workflow duplicate: %w", err)
	}
	return p.GetWorkflow(ctx, newID)
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
