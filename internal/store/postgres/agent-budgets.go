package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/pricing"
	"github.com/rakunlabs/query"
)

// ─── Agent Budget CRUD ───

type agentBudgetRow struct {
	ID              string         `db:"id"`
	AgentID         string         `db:"agent_id"`
	MonthlyLimit    float64        `db:"monthly_limit"`
	CurrentSpend    float64        `db:"current_spend"`
	PeriodStart     time.Time      `db:"period_start"`
	PeriodEnd       time.Time      `db:"period_end"`
	BudgetPeriod    sql.NullString `db:"budget_period"`
	BudgetResetDay  sql.NullInt64  `db:"budget_reset_day"`
	BudgetResetTime sql.NullString `db:"budget_reset_time"`
	BudgetTimezone  sql.NullString `db:"budget_timezone"`
	CreatedAt       time.Time      `db:"created_at"`
	UpdatedAt       time.Time      `db:"updated_at"`
}

type agentUsageRow struct {
	ID               string         `db:"id"`
	AgentID          string         `db:"agent_id"`
	TaskID           sql.NullString `db:"task_id"`
	WorkflowRunID    sql.NullString `db:"workflow_run_id"`
	SessionID        sql.NullString `db:"session_id"`
	Model            string         `db:"model"`
	PromptTokens     int64          `db:"prompt_tokens"`
	CompletionTokens int64          `db:"completion_tokens"`
	TotalTokens      int64          `db:"total_tokens"`
	EstimatedCost    float64        `db:"estimated_cost"`
	CreatedAt        time.Time      `db:"created_at"`
}

type modelPricingRow struct {
	ID                         string       `db:"id"`
	ProviderKey                string       `db:"provider_key"`
	Model                      string       `db:"model"`
	PromptPricePer1M           float64      `db:"prompt_price_per_1m"`
	CompletionPricePer1M       float64      `db:"completion_price_per_1m"`
	CacheReadPricePer1M        float64      `db:"cache_read_price_per_1m"`
	CacheWritePricePer1M       float64      `db:"cache_write_price_per_1m"`
	Source                     string       `db:"source"`
	SourceProvider             string       `db:"source_provider"`
	SourceModel                string       `db:"source_model"`
	SourceURL                  string       `db:"source_url"`
	SourcePromptPricePer1M     float64      `db:"source_prompt_price_per_1m"`
	SourceCompletionPricePer1M float64      `db:"source_completion_price_per_1m"`
	SourceCacheReadPricePer1M  float64      `db:"source_cache_read_price_per_1m"`
	SourceCacheWritePricePer1M float64      `db:"source_cache_write_price_per_1m"`
	ManualOverride             bool         `db:"manual_override"`
	LastSyncedAt               sql.NullTime `db:"last_synced_at"`
	Rules                      []byte       `db:"rules"`
	SourceRules                []byte       `db:"source_rules"`
	CreatedAt                  time.Time    `db:"created_at"`
	UpdatedAt                  time.Time    `db:"updated_at"`
}

func (p *Postgres) GetAgentBudget(ctx context.Context, agentID string) (*service.AgentBudget, error) {
	query, _, err := p.goqu.From(p.tableAgentBudgets).
		Select("id", "agent_id", "monthly_limit", "current_spend", "period_start", "period_end", "budget_period", "budget_reset_day", "budget_reset_time", "budget_timezone", "created_at", "updated_at").
		Where(goqu.I("agent_id").Eq(agentID)).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build get agent budget query: %w", err)
	}

	var row agentBudgetRow
	err = p.db.QueryRowContext(ctx, query).Scan(
		&row.ID, &row.AgentID, &row.MonthlyLimit, &row.CurrentSpend,
		&row.PeriodStart, &row.PeriodEnd,
		&row.BudgetPeriod, &row.BudgetResetDay, &row.BudgetResetTime, &row.BudgetTimezone,
		&row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get agent budget for %q: %w", agentID, err)
	}

	return agentBudgetRowToRecord(row), nil
}

// ListAgentBudgets returns all configured agent budgets. A scoped workspace
// member sees only their own workspace's budgets; the installation
// administrator keeps the installation-wide list.
func (p *Postgres) ListAgentBudgets(ctx context.Context) ([]service.AgentBudget, error) {
	ds := p.goqu.From(p.tableAgentBudgets)
	if a, ok := service.AccessPrincipalFromContext(ctx); ok && !a.PlatformAdmin && a.WorkspaceID != "" {
		ds = ds.Where(goqu.C("workspace_id").Eq(a.WorkspaceID))
	}
	query, _, err := ds.
		Select("id", "agent_id", "monthly_limit", "current_spend", "period_start", "period_end", "budget_period", "budget_reset_day", "budget_reset_time", "budget_timezone", "created_at", "updated_at").
		Order(goqu.I("agent_id").Asc()).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build list agent budgets query: %w", err)
	}

	rows, err := p.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list agent budgets: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var budgets []service.AgentBudget
	for rows.Next() {
		var row agentBudgetRow
		if err := rows.Scan(
			&row.ID, &row.AgentID, &row.MonthlyLimit, &row.CurrentSpend,
			&row.PeriodStart, &row.PeriodEnd,
			&row.BudgetPeriod, &row.BudgetResetDay, &row.BudgetResetTime, &row.BudgetTimezone,
			&row.CreatedAt, &row.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan agent budget row: %w", err)
		}
		budgets = append(budgets, *agentBudgetRowToRecord(row))
	}
	return budgets, rows.Err()
}

func (p *Postgres) SetAgentBudget(ctx context.Context, budget service.AgentBudget) error {
	id := ulid.Make().String()
	now := time.Now().UTC()

	// Use raw SQL for ON CONFLICT upsert.
	rawSQL := fmt.Sprintf(
		`INSERT INTO %s (id, agent_id, monthly_limit, current_spend, period_start, period_end, budget_period, budget_reset_day, budget_reset_time, budget_timezone, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (agent_id) DO UPDATE SET
			monthly_limit = EXCLUDED.monthly_limit,
			current_spend = EXCLUDED.current_spend,
			period_start = EXCLUDED.period_start,
			period_end = EXCLUDED.period_end,
			budget_period = EXCLUDED.budget_period,
			budget_reset_day = EXCLUDED.budget_reset_day,
			budget_reset_time = EXCLUDED.budget_reset_time,
			budget_timezone = EXCLUDED.budget_timezone,
			updated_at = EXCLUDED.updated_at`,
		p.tableAgentBudgets.GetTable(),
	)

	periodStart, err := time.Parse(time.RFC3339, budget.PeriodStart)
	if err != nil {
		return fmt.Errorf("parse agent budget period_start: %w", err)
	}
	periodEnd, err := time.Parse(time.RFC3339, budget.PeriodEnd)
	if err != nil {
		return fmt.Errorf("parse agent budget period_end: %w", err)
	}

	_, err = p.db.ExecContext(ctx, rawSQL,
		id, budget.AgentID, budget.MonthlyLimit, budget.CurrentSpend,
		periodStart, periodEnd,
		nullString(budget.BudgetPeriod), nullInt(budget.BudgetResetDay),
		nullString(budget.BudgetResetTime), nullString(budget.BudgetTimezone),
		now, now,
	)
	if err != nil {
		return fmt.Errorf("set agent budget for %q: %w", budget.AgentID, err)
	}

	return nil
}

func (p *Postgres) RecordAgentUsage(ctx context.Context, usage service.AgentUsageRecord) error {
	id := ulid.Make().String()
	now := time.Now().UTC()

	query, _, err := p.goqu.Insert(p.tableAgentUsage).Rows(
		goqu.Record{
			"id":                id,
			"agent_id":          usage.AgentID,
			"task_id":           nullString(usage.TaskID),
			"workflow_run_id":   nullString(usage.WorkflowRunID),
			"session_id":        nullString(usage.SessionID),
			"model":             usage.Model,
			"prompt_tokens":     usage.PromptTokens,
			"completion_tokens": usage.CompletionTokens,
			"total_tokens":      usage.TotalTokens,
			"estimated_cost":    usage.EstimatedCost,
			"created_at":        now,
		},
	).ToSQL()
	if err != nil {
		return fmt.Errorf("build insert agent usage query: %w", err)
	}

	if _, err := p.db.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("record agent usage: %w", err)
	}

	return nil
}

func (p *Postgres) GetAgentUsage(ctx context.Context, agentID string, q *query.Query) (*service.ListResult[service.AgentUsageRecord], error) {
	// Build a base dataset filtered by agent_id, then apply list query pagination.
	cols := []interface{}{
		"id", "agent_id", "task_id", "workflow_run_id", "session_id",
		"model", "prompt_tokens", "completion_tokens", "total_tokens", "estimated_cost", "created_at",
	}

	// Count total for this agent.
	countQuery, _, err := p.goqu.From(p.tableAgentUsage).
		Select(goqu.COUNT("*")).
		Where(goqu.I("agent_id").Eq(agentID)).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build count agent usage query: %w", err)
	}

	var total uint64
	if err := p.db.QueryRowContext(ctx, countQuery).Scan(&total); err != nil {
		return nil, fmt.Errorf("count agent usage: %w", err)
	}

	// Build data query.
	ds := p.goqu.From(p.tableAgentUsage).
		Where(goqu.I("agent_id").Eq(agentID)).
		Order(goqu.I("created_at").Desc())

	offset, limit := getPagination(q)
	if limit > 0 {
		ds = ds.Limit(uint(limit)).Offset(uint(offset))
	}

	dataQuery, _, err := ds.Select(cols...).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build list agent usage query: %w", err)
	}

	rows, err := p.db.QueryContext(ctx, dataQuery)
	if err != nil {
		return nil, fmt.Errorf("list agent usage: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var items []service.AgentUsageRecord
	for rows.Next() {
		var row agentUsageRow
		if err := rows.Scan(
			&row.ID, &row.AgentID, &row.TaskID, &row.WorkflowRunID, &row.SessionID,
			&row.Model, &row.PromptTokens, &row.CompletionTokens, &row.TotalTokens,
			&row.EstimatedCost, &row.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan agent usage row: %w", err)
		}

		items = append(items, *agentUsageRowToRecord(row))
	}

	return &service.ListResult[service.AgentUsageRecord]{
		Data: items,
		Meta: service.ListMeta{
			Total:  total,
			Offset: offset,
			Limit:  limit,
		},
	}, rows.Err()
}

func (p *Postgres) GetAgentTotalSpend(ctx context.Context, agentID string) (float64, error) {
	query, _, err := p.goqu.From(p.tableAgentUsage).
		Select(goqu.COALESCE(goqu.SUM("estimated_cost"), 0)).
		Where(goqu.I("agent_id").Eq(agentID)).
		ToSQL()
	if err != nil {
		return 0, fmt.Errorf("build get agent total spend query: %w", err)
	}

	var total float64
	if err := p.db.QueryRowContext(ctx, query).Scan(&total); err != nil {
		return 0, fmt.Errorf("get agent total spend for %q: %w", agentID, err)
	}

	return total, nil
}

func (p *Postgres) ListModelPricing(ctx context.Context) ([]service.ModelPricing, error) {
	query, _, err := p.goqu.From(p.tableModelPricing).
		Select("id", "provider_key", "model", "prompt_price_per_1m", "completion_price_per_1m", "cache_read_price_per_1m", "cache_write_price_per_1m", "source", "source_provider", "source_model", "source_url", "source_prompt_price_per_1m", "source_completion_price_per_1m", "source_cache_read_price_per_1m", "source_cache_write_price_per_1m", "manual_override", "last_synced_at", "rules", "source_rules", "created_at", "updated_at").
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build list model pricing query: %w", err)
	}

	rows, err := p.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list model pricing: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var items []service.ModelPricing
	for rows.Next() {
		var row modelPricingRow
		if err := rows.Scan(
			&row.ID, &row.ProviderKey, &row.Model, &row.PromptPricePer1M,
			&row.CompletionPricePer1M, &row.CacheReadPricePer1M, &row.CacheWritePricePer1M,
			&row.Source, &row.SourceProvider, &row.SourceModel, &row.SourceURL,
			&row.SourcePromptPricePer1M, &row.SourceCompletionPricePer1M,
			&row.SourceCacheReadPricePer1M, &row.SourceCacheWritePricePer1M,
			&row.ManualOverride, &row.LastSyncedAt, &row.Rules, &row.SourceRules, &row.CreatedAt, &row.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan model pricing row: %w", err)
		}

		item, err := modelPricingRowToRecord(row)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}

	return items, rows.Err()
}

func (p *Postgres) SetModelPricing(ctx context.Context, pricing service.ModelPricing) error {
	id := ulid.Make().String()
	now := time.Now().UTC()

	// Use raw SQL for ON CONFLICT upsert by (provider_key, model).
	rawSQL := fmt.Sprintf(
		`INSERT INTO %s (id, provider_key, model, prompt_price_per_1m, completion_price_per_1m, cache_read_price_per_1m, cache_write_price_per_1m, source, source_provider, source_model, source_url, source_prompt_price_per_1m, source_completion_price_per_1m, source_cache_read_price_per_1m, source_cache_write_price_per_1m, manual_override, last_synced_at, rules, source_rules, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18::jsonb, $19::jsonb, $20, $21)
		ON CONFLICT (provider_key, model) DO UPDATE SET
			prompt_price_per_1m = EXCLUDED.prompt_price_per_1m,
			completion_price_per_1m = EXCLUDED.completion_price_per_1m,
			cache_read_price_per_1m = EXCLUDED.cache_read_price_per_1m,
			cache_write_price_per_1m = EXCLUDED.cache_write_price_per_1m,
			source = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source ELSE %[1]s.source END,
			source_provider = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_provider ELSE %[1]s.source_provider END,
			source_model = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_model ELSE %[1]s.source_model END,
			source_url = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_url ELSE %[1]s.source_url END,
			source_prompt_price_per_1m = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_prompt_price_per_1m ELSE %[1]s.source_prompt_price_per_1m END,
			source_completion_price_per_1m = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_completion_price_per_1m ELSE %[1]s.source_completion_price_per_1m END,
			source_cache_read_price_per_1m = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_cache_read_price_per_1m ELSE %[1]s.source_cache_read_price_per_1m END,
			source_cache_write_price_per_1m = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_cache_write_price_per_1m ELSE %[1]s.source_cache_write_price_per_1m END,
			rules = EXCLUDED.rules,
			source_rules = CASE WHEN EXCLUDED.source <> '' THEN EXCLUDED.source_rules ELSE %[1]s.source_rules END,
			manual_override = EXCLUDED.manual_override,
			last_synced_at = CASE WHEN EXCLUDED.last_synced_at IS NOT NULL THEN EXCLUDED.last_synced_at ELSE %[1]s.last_synced_at END,
			updated_at = EXCLUDED.updated_at`,
		p.tableModelPricing.GetTable(),
	)

	lastSyncedAt := any(nil)
	if pricing.LastSyncedAt != "" {
		if parsed, err := time.Parse(time.RFC3339, pricing.LastSyncedAt); err == nil {
			lastSyncedAt = parsed
		}
	}

	rules, err := pricingRulesJSON(pricing.Rules)
	if err != nil {
		return fmt.Errorf("encode pricing rules: %w", err)
	}
	sourceRules, err := pricingRulesJSON(pricing.SourceRules)
	if err != nil {
		return fmt.Errorf("encode source pricing rules: %w", err)
	}

	_, err = p.db.ExecContext(ctx, rawSQL,
		id, pricing.ProviderKey, pricing.Model,
		pricing.PromptPricePer1M, pricing.CompletionPricePer1M,
		pricing.CacheReadPricePer1M, pricing.CacheWritePricePer1M,
		pricing.Source, pricing.SourceProvider, pricing.SourceModel, pricing.SourceURL,
		pricing.SourcePromptPricePer1M, pricing.SourceCompletionPricePer1M,
		pricing.SourceCacheReadPricePer1M, pricing.SourceCacheWritePricePer1M,
		pricing.ManualOverride, lastSyncedAt, rules, sourceRules,
		now, now,
	)
	if err != nil {
		return fmt.Errorf("set model pricing for %q/%q: %w", pricing.ProviderKey, pricing.Model, err)
	}

	return nil
}

func (p *Postgres) DeleteModelPricing(ctx context.Context, id string) error {
	query, _, err := p.goqu.Delete(p.tableModelPricing).Where(goqu.I("id").Eq(id)).ToSQL()
	if err != nil {
		return fmt.Errorf("build delete model pricing query: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("delete model pricing %q: %w", id, err)
	}
	return nil
}

func (p *Postgres) ResetModelPricingOverride(ctx context.Context, id string) error {
	now := time.Now().UTC()
	query, _, err := p.goqu.Update(p.tableModelPricing).Set(goqu.Record{
		"prompt_price_per_1m":      goqu.I("source_prompt_price_per_1m"),
		"completion_price_per_1m":  goqu.I("source_completion_price_per_1m"),
		"cache_read_price_per_1m":  goqu.I("source_cache_read_price_per_1m"),
		"cache_write_price_per_1m": goqu.I("source_cache_write_price_per_1m"),
		"rules":                    goqu.I("source_rules"),
		"manual_override":          false,
		"updated_at":               now,
	}).Where(goqu.I("id").Eq(id)).ToSQL()
	if err != nil {
		return fmt.Errorf("build reset model pricing query: %w", err)
	}
	if _, err := p.db.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("reset model pricing %q: %w", id, err)
	}
	return nil
}

// ─── Helpers ───

func agentBudgetRowToRecord(row agentBudgetRow) *service.AgentBudget {
	return &service.AgentBudget{
		BudgetSchedule: service.BudgetSchedule{
			BudgetPeriod:    row.BudgetPeriod.String,
			BudgetResetDay:  int(row.BudgetResetDay.Int64),
			BudgetResetTime: row.BudgetResetTime.String,
			BudgetTimezone:  row.BudgetTimezone.String,
		},
		ID:           row.ID,
		AgentID:      row.AgentID,
		MonthlyLimit: row.MonthlyLimit,
		CurrentSpend: row.CurrentSpend,
		PeriodStart:  row.PeriodStart.Format(time.RFC3339),
		PeriodEnd:    row.PeriodEnd.Format(time.RFC3339),
		CreatedAt:    row.CreatedAt.Format(time.RFC3339),
		UpdatedAt:    row.UpdatedAt.Format(time.RFC3339),
	}
}

func agentUsageRowToRecord(row agentUsageRow) *service.AgentUsageRecord {
	return &service.AgentUsageRecord{
		ID:               row.ID,
		AgentID:          row.AgentID,
		TaskID:           row.TaskID.String,
		WorkflowRunID:    row.WorkflowRunID.String,
		SessionID:        row.SessionID.String,
		Model:            row.Model,
		PromptTokens:     row.PromptTokens,
		CompletionTokens: row.CompletionTokens,
		TotalTokens:      row.TotalTokens,
		EstimatedCost:    row.EstimatedCost,
		CreatedAt:        row.CreatedAt.Format(time.RFC3339),
	}
}

// pricingRulesJSON encodes rules for the JSONB columns; no rules is [].
func pricingRulesJSON(rules []pricing.Rule) (string, error) {
	if len(rules) == 0 {
		return "[]", nil
	}
	data, err := json.Marshal(rules)
	return string(data), err
}

func modelPricingRowToRecord(row modelPricingRow) (*service.ModelPricing, error) {
	var rules, sourceRules []pricing.Rule
	if err := json.Unmarshal(row.Rules, &rules); err != nil {
		return nil, fmt.Errorf("decode pricing rules of %q/%q: %w", row.ProviderKey, row.Model, err)
	}
	if err := json.Unmarshal(row.SourceRules, &sourceRules); err != nil {
		return nil, fmt.Errorf("decode source pricing rules of %q/%q: %w", row.ProviderKey, row.Model, err)
	}
	lastSyncedAt := ""
	if row.LastSyncedAt.Valid {
		lastSyncedAt = row.LastSyncedAt.Time.Format(time.RFC3339)
	}
	return &service.ModelPricing{
		ID:                         row.ID,
		ProviderKey:                row.ProviderKey,
		Model:                      row.Model,
		PromptPricePer1M:           row.PromptPricePer1M,
		CompletionPricePer1M:       row.CompletionPricePer1M,
		CacheReadPricePer1M:        row.CacheReadPricePer1M,
		CacheWritePricePer1M:       row.CacheWritePricePer1M,
		Source:                     row.Source,
		SourceProvider:             row.SourceProvider,
		SourceModel:                row.SourceModel,
		SourceURL:                  row.SourceURL,
		SourcePromptPricePer1M:     row.SourcePromptPricePer1M,
		SourceCompletionPricePer1M: row.SourceCompletionPricePer1M,
		SourceCacheReadPricePer1M:  row.SourceCacheReadPricePer1M,
		SourceCacheWritePricePer1M: row.SourceCacheWritePricePer1M,
		ManualOverride:             row.ManualOverride,
		LastSyncedAt:               lastSyncedAt,
		Rules:                      rules,
		SourceRules:                sourceRules,
		CreatedAt:                  row.CreatedAt.Format(time.RFC3339),
		UpdatedAt:                  row.UpdatedAt.Format(time.RFC3339),
	}, nil
}
