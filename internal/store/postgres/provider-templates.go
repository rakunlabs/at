package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

type providerTemplateRow struct {
	ID          string
	WorkspaceID sql.NullString
	Name        string
	Description string
	Key         string
	Config      string
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

var _ service.ProviderTemplateStorer = (*Postgres)(nil)

var providerTemplateColumns = []interface{}{
	"id", "workspace_id", "name", "description", "key", "config", "created_by", "created_at", "updated_at",
}

func scanProviderTemplate(scanner interface{ Scan(...interface{}) error }, row *providerTemplateRow) error {
	return scanner.Scan(&row.ID, &row.WorkspaceID, &row.Name, &row.Description, &row.Key, &row.Config, &row.CreatedBy, &row.CreatedAt, &row.UpdatedAt)
}

func providerTemplateCanManage(actor service.AccessPrincipal, workspaceID string) bool {
	if actor.PlatformAdmin {
		return true
	}
	if workspaceID == "" {
		return false
	}

	return actor.WorkspaceID == workspaceID && actor.Allows("providers.write", service.AccessResource{WorkspaceID: workspaceID})
}

func providerTemplateRecord(row providerTemplateRow, actor service.AccessPrincipal) (*service.ProviderTemplate, error) {
	var cfg config.LLMConfig
	if err := json.Unmarshal([]byte(row.Config), &cfg); err != nil {
		return nil, fmt.Errorf("decode provider template config: %w", err)
	}

	return &service.ProviderTemplate{
		ID:          row.ID,
		WorkspaceID: row.WorkspaceID.String,
		Global:      !row.WorkspaceID.Valid,
		Name:        row.Name,
		Description: row.Description,
		Key:         row.Key,
		Config:      service.SanitizeProviderTemplateConfig(cfg),
		CreatedBy:   row.CreatedBy,
		CreatedAt:   row.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:   row.UpdatedAt.UTC().Format(time.RFC3339),
		CanEdit:     providerTemplateCanManage(actor, row.WorkspaceID.String),
	}, nil
}

func (p *Postgres) providerTemplateActor(ctx context.Context) (service.AccessPrincipal, error) {
	actor, err := p.businessPrincipal(ctx)
	if err != nil {
		return service.AccessPrincipal{}, err
	}
	if actor.WorkspaceID == "" {
		return service.AccessPrincipal{}, service.ErrAccessDenied
	}

	return actor, nil
}

func providerTemplateStoreError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return service.ErrProviderTemplateNameConflict
	}

	return err
}

// providerTemplateScope returns the workspace column value for a write: NULL
// for a global template, otherwise the actor's workspace.
func providerTemplateScope(actor service.AccessPrincipal, global bool) (interface{}, error) {
	if global {
		if !actor.PlatformAdmin {
			return nil, service.ErrAccessDenied
		}
		return nil, nil
	}
	if !providerTemplateCanManage(actor, actor.WorkspaceID) {
		return nil, service.ErrAccessDenied
	}

	return actor.WorkspaceID, nil
}

func (p *Postgres) ListProviderTemplates(ctx context.Context) ([]service.ProviderTemplate, error) {
	actor, err := p.providerTemplateActor(ctx)
	if err != nil {
		return nil, err
	}

	sqlStr, _, err := p.goqu.From(p.tableProviderTemplates).
		Select(providerTemplateColumns...).
		Where(goqu.Or(goqu.I("workspace_id").Eq(actor.WorkspaceID), goqu.I("workspace_id").IsNull())).
		Order(goqu.L("lower(name)").Asc(), goqu.I("created_at").Asc()).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build list provider templates query: %w", err)
	}

	rows, err := p.db.QueryContext(ctx, sqlStr)
	if err != nil {
		return nil, fmt.Errorf("list provider templates: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	items := []service.ProviderTemplate{}
	for rows.Next() {
		var row providerTemplateRow
		if err := scanProviderTemplate(rows, &row); err != nil {
			return nil, fmt.Errorf("scan provider template: %w", err)
		}
		record, err := providerTemplateRecord(row, actor)
		if err != nil {
			return nil, err
		}
		items = append(items, *record)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	counts, err := p.providerTemplateLinkCounts(ctx, actor)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].LinkedProviders = counts[items[i].ID]
	}

	return items, nil
}

func (p *Postgres) CreateProviderTemplate(ctx context.Context, t service.ProviderTemplate) (*service.ProviderTemplate, error) {
	actor, err := p.providerTemplateActor(ctx)
	if err != nil {
		return nil, err
	}
	scope, err := providerTemplateScope(actor, t.Global)
	if err != nil {
		return nil, err
	}
	cfg, err := json.Marshal(service.SanitizeProviderTemplateConfig(t.Config))
	if err != nil {
		return nil, fmt.Errorf("encode provider template config: %w", err)
	}

	sqlStr, _, err := p.goqu.Insert(p.tableProviderTemplates).Rows(goqu.Record{
		"id": ulid.Make().String(), "workspace_id": scope, "name": t.Name, "description": t.Description,
		"key": t.Key, "config": string(cfg), "created_by": actor.UserID,
	}).Returning(providerTemplateColumns...).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build create provider template query: %w", err)
	}

	var row providerTemplateRow
	if err := scanProviderTemplate(p.db.QueryRowContext(ctx, sqlStr), &row); err != nil {
		return nil, fmt.Errorf("create provider template: %w", providerTemplateStoreError(err))
	}

	return providerTemplateRecord(row, actor)
}

// providerTemplateTarget selects a stored template the actor may manage; a
// template outside the actor's view or authority matches nothing.
func providerTemplateTarget(actor service.AccessPrincipal, id string) (goqu.Expression, bool) {
	scopes := []goqu.Expression{}
	if actor.PlatformAdmin {
		scopes = append(scopes, goqu.I("workspace_id").IsNull())
	}
	if providerTemplateCanManage(actor, actor.WorkspaceID) {
		scopes = append(scopes, goqu.I("workspace_id").Eq(actor.WorkspaceID))
	}
	if len(scopes) == 0 {
		return nil, false
	}

	return goqu.And(goqu.I("id").Eq(id), goqu.Or(scopes...)), true
}

func (p *Postgres) UpdateProviderTemplate(ctx context.Context, id string, t service.ProviderTemplate) (*service.ProviderTemplate, error) {
	actor, err := p.providerTemplateActor(ctx)
	if err != nil {
		return nil, err
	}
	where, ok := providerTemplateTarget(actor, id)
	if !ok {
		return nil, service.ErrAccessDenied
	}
	sanitized := service.SanitizeProviderTemplateConfig(t.Config)
	cfg, err := json.Marshal(sanitized)
	if err != nil {
		return nil, fmt.Errorf("encode provider template config: %w", err)
	}

	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin provider template update: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// The scope is fixed at creation; an update never moves a template.
	sqlStr, _, err := p.goqu.Update(p.tableProviderTemplates).Set(goqu.Record{
		"name": t.Name, "description": t.Description, "key": t.Key, "config": string(cfg),
		"updated_at": goqu.L("clock_timestamp()"),
	}).Where(where).Returning(providerTemplateColumns...).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build update provider template query: %w", err)
	}

	var row providerTemplateRow
	err = scanProviderTemplate(tx.QueryRowContext(ctx, sqlStr), &row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("update provider template: %w", providerTemplateStoreError(err))
	}
	updated, err := p.propagateProviderTemplate(ctx, tx, row.ID, row.WorkspaceID, sanitized, providerTemplateVersion(row.UpdatedAt))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit provider template update: %w", err)
	}

	record, err := providerTemplateRecord(row, actor)
	if err != nil {
		return nil, err
	}
	record.Updated = updated
	if counts, err := p.providerTemplateLinkCounts(ctx, actor); err == nil {
		record.LinkedProviders = counts[record.ID]
	}

	return record, nil
}

func (p *Postgres) DeleteProviderTemplate(ctx context.Context, id string) ([]service.ProviderTemplateLink, error) {
	actor, err := p.providerTemplateActor(ctx)
	if err != nil {
		return nil, err
	}
	where, ok := providerTemplateTarget(actor, id)
	if !ok {
		return nil, service.ErrAccessDenied
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin provider template delete: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	sqlStr, _, err := p.goqu.Delete(p.tableProviderTemplates).Where(where).Returning("workspace_id").ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build delete provider template query: %w", err)
	}
	var workspace sql.NullString
	err = tx.QueryRowContext(ctx, sqlStr).Scan(&workspace)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("delete provider template: %w", err)
	}
	links, err := p.unlinkProviderTemplate(ctx, tx, id, workspace)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit provider template delete: %w", err)
	}

	return links, nil
}
