package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"
	"github.com/rakunlabs/types"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

// linkProviderTemplate validates cfg.TemplateID against the templates visible
// from workspaceID and recomputes the overrides from the submitted values.
// It runs on every provider save, so an edit to a template-managed value is
// what makes it the provider's own.
func (p *Postgres) linkProviderTemplate(ctx context.Context, q workspaceReader, workspaceID string, cfg *config.LLMConfig, prev *config.LLMConfig) error {
	cfg.TemplateID = strings.TrimSpace(cfg.TemplateID)
	if cfg.TemplateID == "" {
		cfg.TemplateOverrides = nil
		cfg.TemplateVersion = ""
		return nil
	}
	var row struct {
		Config    string    `db:"config"`
		UpdatedAt time.Time `db:"updated_at"`
	}
	found, err := q.From(p.tableProviderTemplates).Select("config", "updated_at").
		Where(goqu.I("id").Eq(cfg.TemplateID), goqu.Or(goqu.I("workspace_id").IsNull(), goqu.I("workspace_id").Eq(workspaceID))).
		ScanStructContext(ctx, &row)
	if err != nil {
		return fmt.Errorf("read provider template: %w", err)
	}
	if !found {
		return service.ErrProviderTemplateNotFound
	}
	var tmpl config.LLMConfig
	if err := json.Unmarshal([]byte(row.Config), &tmpl); err != nil {
		return fmt.Errorf("decode provider template config: %w", err)
	}
	if prev != nil && prev.TemplateID == cfg.TemplateID && cfg.TemplateVersion != "" &&
		prev.TemplateVersion != "" && cfg.TemplateVersion != prev.TemplateVersion {
		return service.ErrProviderTemplateChanged
	}
	*cfg = service.ReconcileProviderTemplate(*cfg, prev, tmpl)
	cfg.TemplateVersion = providerTemplateVersion(row.UpdatedAt)

	return nil
}

func providerTemplateVersion(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// storedProviderConfig reads the stored config of one provider row for
// override reconciliation. Only template-managed fields are used, so the
// encrypted credentials are not decrypted.
func storedProviderConfig(ctx context.Context, q workspaceReader, table exp.IdentifierExpression, where ...exp.Expression) (*config.LLMConfig, error) {
	var raw []byte
	found, err := q.From(table).Select("config").Where(where...).ScanValContext(ctx, &raw)
	if err != nil {
		return nil, fmt.Errorf("read stored provider config: %w", err)
	}
	if !found {
		return nil, nil
	}
	var cfg config.LLMConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("decode stored provider config: %w", err)
	}

	return &cfg, nil
}

func (p *Postgres) GetProviderTemplate(ctx context.Context, id string) (*service.ProviderTemplate, error) {
	actor, err := p.providerTemplateActor(ctx)
	if err != nil {
		return nil, err
	}
	sqlStr, _, err := p.goqu.From(p.tableProviderTemplates).Select(providerTemplateColumns...).
		Where(goqu.I("id").Eq(id), goqu.Or(goqu.I("workspace_id").Eq(actor.WorkspaceID), goqu.I("workspace_id").IsNull())).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build get provider template query: %w", err)
	}
	var row providerTemplateRow
	err = scanProviderTemplate(p.db.QueryRowContext(ctx, sqlStr), &row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get provider template: %w", err)
	}
	record, err := providerTemplateRecord(row, actor)
	if err != nil {
		return nil, err
	}
	counts, err := p.providerTemplateLinkCounts(ctx, actor)
	if err != nil {
		return nil, err
	}
	record.LinkedProviders = counts[record.ID]

	return record, nil
}

// providerTemplateLinkCounts counts linked providers the actor can see: its
// workspace's providers and its own personal ones (all for administrators).
func (p *Postgres) providerTemplateLinkCounts(ctx context.Context, actor service.AccessPrincipal) (map[string]int, error) {
	q := p.goqu.From(p.tableProviders).
		Select(goqu.L("config->>'template_id'").As("template_id"), goqu.COUNT("*").As("n")).
		Where(goqu.L("coalesce(config->>'template_id', '') <> ''")).
		GroupBy(goqu.L("config->>'template_id'"))
	if !actor.PlatformAdmin {
		// Workspace rows carry owner_user_id '', so an empty actor ID must not
		// match them across workspaces.
		visible := []exp.Expression{goqu.I("workspace_id").Eq(actor.WorkspaceID)}
		if actor.UserID != "" {
			visible = append(visible, goqu.I("owner_user_id").Eq(actor.UserID))
		}
		q = q.Where(goqu.Or(visible...))
	}
	sqlStr, _, err := q.ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build provider template link count query: %w", err)
	}
	rows, err := p.db.QueryContext(ctx, sqlStr)
	if err != nil {
		return nil, fmt.Errorf("count provider template links: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("scan provider template link count: %w", err)
		}
		out[id] = n
	}

	return out, rows.Err()
}

type linkedProviderRow struct {
	ID          string
	WorkspaceID sql.NullString
	OwnerUserID sql.NullString
	Key         string
	Config      []byte
}

// lockLinkedProviders locks every provider following the template. A
// workspace template can only be linked from its own workspace (or by that
// workspace's members' personal providers), which linkProviderTemplate
// enforces on save; the filter here repeats it.
func (p *Postgres) lockLinkedProviders(ctx context.Context, tx *goqu.TxDatabase, templateID string, templateWorkspace sql.NullString) ([]linkedProviderRow, error) {
	q := tx.From(p.tableProviders).
		Select("id", "workspace_id", "owner_user_id", "key", "config").
		Where(goqu.L("config->>'template_id' = ?", templateID)).
		ForUpdate(exp.Wait)
	if templateWorkspace.Valid {
		q = q.Where(goqu.Or(goqu.I("workspace_id").Eq(templateWorkspace.String), goqu.I("workspace_id").IsNull()))
	}
	sqlStr, _, err := q.ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build linked provider query: %w", err)
	}
	rows, err := tx.QueryContext(ctx, sqlStr)
	if err != nil {
		return nil, fmt.Errorf("lock linked providers: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []linkedProviderRow
	for rows.Next() {
		var row linkedProviderRow
		if err := rows.Scan(&row.ID, &row.WorkspaceID, &row.OwnerUserID, &row.Key, &row.Config); err != nil {
			return nil, fmt.Errorf("scan linked provider: %w", err)
		}
		out = append(out, row)
	}

	return out, rows.Err()
}

func (row linkedProviderRow) link() service.ProviderTemplateLink {
	return service.ProviderTemplateLink{WorkspaceID: row.WorkspaceID.String, OwnerUserID: row.OwnerUserID.String, ID: row.ID, Key: row.Key}
}

// propagateProviderTemplate writes the template's managed values into every
// linked provider, keeping each provider's overrides and credentials.
func (p *Postgres) propagateProviderTemplate(ctx context.Context, tx *goqu.TxDatabase, templateID string, templateWorkspace sql.NullString, tmpl config.LLMConfig, version string) ([]service.ProviderTemplateLink, error) {
	rows, err := p.lockLinkedProviders(ctx, tx, templateID, templateWorkspace)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var updated []service.ProviderTemplateLink
	for _, row := range rows {
		next, changed, err := service.ApplyProviderTemplateRaw(row.Config, tmpl, version)
		if err != nil {
			return nil, fmt.Errorf("apply template to provider %q: %w", row.Key, err)
		}
		if !changed {
			continue
		}
		if _, err := tx.Update(p.tableProviders).Set(goqu.Record{"config": types.RawJSON(next), "updated_at": now}).
			Where(goqu.I("id").Eq(row.ID)).Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("update linked provider %q: %w", row.Key, err)
		}
		updated = append(updated, row.link())
	}

	return updated, nil
}

// unlinkProviderTemplate removes the link from every provider following the
// template; the providers keep the values they have.
func (p *Postgres) unlinkProviderTemplate(ctx context.Context, tx *goqu.TxDatabase, templateID string, templateWorkspace sql.NullString) ([]service.ProviderTemplateLink, error) {
	rows, err := p.lockLinkedProviders(ctx, tx, templateID, templateWorkspace)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	links := make([]service.ProviderTemplateLink, 0, len(rows))
	for _, row := range rows {
		if _, err := tx.Update(p.tableProviders).Set(goqu.Record{
			"config":     goqu.L("config - 'template_id' - 'template_overrides' - 'template_version'"),
			"updated_at": now,
		}).Where(goqu.I("id").Eq(row.ID)).Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("unlink provider %q: %w", row.Key, err)
		}
		links = append(links, row.link())
	}

	return links, nil
}
