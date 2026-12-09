package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// ─── Usage Dashboard Aggregations ───

// applyUsageScope appends the caller's workspace to a raw usage filter. The
// installation administrator keeps the installation-wide dashboard the Usage
// page has always served; a scoped workspace member sees only their own
// workspace's spend, which is the rows their workspace's requests paid for.
func applyUsageScope(ctx context.Context, where string, args []interface{}) (string, []interface{}) {
	a, ok := service.AccessPrincipalFromContext(ctx)
	if !ok || a.PlatformAdmin || a.WorkspaceID == "" {
		return where, args
	}
	cond := "workspace_id = $" + strconv.Itoa(len(args)+1)
	args = append(args, a.WorkspaceID)
	// Members below workspace admin see only their own spend.
	if user, own := analyticsUserScope(ctx); own {
		cond += " AND user_id = $" + strconv.Itoa(len(args)+1)
		args = append(args, user)
	}
	if where == "" {
		return " WHERE " + cond, args
	}
	return where + " AND " + cond, args
}

// applyUsageFilter builds a WHERE clause and args ($1..) matching UsageFilter.
// Uses $N placeholders (postgres) counted from startIdx.
func applyUsageFilter(filter service.UsageFilter, startIdx int) (string, []interface{}) {
	var conds []string
	var args []interface{}
	idx := startIdx

	next := func() string {
		p := fmt.Sprintf("$%d", idx)
		idx++
		return p
	}

	if filter.From != "" {
		if t, err := time.Parse(time.RFC3339, filter.From); err == nil {
			conds = append(conds, "created_at >= "+next())
			args = append(args, t)
		}
	}
	if filter.To != "" {
		if t, err := time.Parse(time.RFC3339, filter.To); err == nil {
			conds = append(conds, "created_at < "+next())
			args = append(args, t)
		}
	}
	if filter.Status != "" {
		conds = append(conds, "status = "+next())
		args = append(args, filter.Status)
	}

	addIn := func(column string, values []string) {
		if len(values) == 0 {
			return
		}
		placeholders := make([]string, 0, len(values))
		for _, v := range values {
			placeholders = append(placeholders, next())
			args = append(args, v)
		}
		conds = append(conds, fmt.Sprintf("%s IN (%s)", column, strings.Join(placeholders, ", ")))
	}

	addIn("provider", filter.Providers)
	addIn("model", filter.Models)
	addIn("agent_id", filter.AgentIDs)
	addIn("user_id", filter.UserIDs)
	addIn("source", filter.Sources)
	addIn("organization_id", filter.OrgIDs)
	addIn("project_id", filter.ProjectIDs)
	addIn("goal_id", filter.GoalIDs)
	addIn("billing_code", filter.BillingCodes)

	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

const usageAggregateSelect = `
    COALESCE(SUM(input_tokens), 0)  AS input_tokens,
    COALESCE(SUM(output_tokens), 0) AS output_tokens,
    COALESCE(SUM(cache_read_tokens), 0) AS cache_read_tokens,
    COALESCE(SUM(cache_write_tokens), 0) AS cache_write_tokens,
    COALESCE(SUM(input_tokens), 0) + COALESCE(SUM(output_tokens), 0) + COALESCE(SUM(cache_read_tokens), 0) + COALESCE(SUM(cache_write_tokens), 0) AS total_tokens,
    COUNT(*)                         AS request_count,
	COUNT(*) FILTER (WHERE cost_available) AS priced_request_count,
    COALESCE(SUM(CASE WHEN status = 'error' THEN 1 ELSE 0 END), 0) AS error_count,
    COALESCE(SUM(cost_cents), 0)    AS cost_cents,
	COALESCE(AVG(NULLIF(latency_ms, 0)), 0) AS avg_latency_ms,
	COALESCE(percentile_cont(0.50) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE latency_ms > 0), 0) AS p50_latency_ms,
	COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE latency_ms > 0), 0) AS p95_latency_ms,
	COALESCE(percentile_cont(0.99) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE latency_ms > 0), 0) AS p99_latency_ms,
    COALESCE(MAX(latency_ms), 0)    AS max_latency_ms,
    COALESCE(SUM(latency_ms), 0)    AS total_latency_ms,
    MIN(created_at)                  AS first_event_at,
    MAX(created_at)                  AS last_event_at
`

func (p *Postgres) GetUsageSummary(ctx context.Context, filter service.UsageFilter) (service.UsageSummary, error) {
	where, args := applyUsageFilter(filter, 1)
	where, args = applyUsageScope(ctx, where, args)
	q := fmt.Sprintf(`SELECT %s FROM %s%s`, usageAggregateSelect, p.tableCostEvents.GetTable(), where)

	var sum service.UsageSummary
	var first, last sql.NullTime
	err := p.db.QueryRowContext(ctx, q, args...).Scan(
		&sum.InputTokens, &sum.OutputTokens, &sum.CacheReadTokens, &sum.CacheWriteTokens, &sum.TotalTokens,
		&sum.RequestCount, &sum.PricedRequestCount, &sum.ErrorCount, &sum.CostCents,
		&sum.AvgLatencyMs, &sum.P50LatencyMs, &sum.P95LatencyMs, &sum.P99LatencyMs, &sum.MaxLatencyMs, &sum.TotalLatencyMs,
		&first, &last,
	)
	if err != nil {
		return service.UsageSummary{}, fmt.Errorf("usage summary: %w", err)
	}
	if first.Valid {
		sum.FirstEventAt = first.Time.Format(time.RFC3339)
	}
	if last.Valid {
		sum.LastEventAt = last.Time.Format(time.RFC3339)
	}
	return sum, nil
}

func usageGroupColumn(groupBy string) (string, error) {
	switch groupBy {
	case "provider":
		return "provider", nil
	case "model":
		return "model", nil
	case "agent", "agent_id":
		return "agent_id", nil
	case "organization", "organization_id", "org":
		return "organization_id", nil
	case "project", "project_id":
		return "project_id", nil
	case "goal", "goal_id":
		return "goal_id", nil
	case "billing_code", "billing":
		return "billing_code", nil
	case "status":
		return "status", nil
	case "error_code", "error":
		return "error_code", nil
	case "user", "user_id":
		return "user_id", nil
	case "source":
		return "source", nil
	default:
		return "", fmt.Errorf("invalid group_by: %q", groupBy)
	}
}

func (p *Postgres) GetUsageGrouped(ctx context.Context, filter service.UsageFilter, groupBy string, limit int) ([]service.UsageSummary, error) {
	col, err := usageGroupColumn(groupBy)
	if err != nil {
		return nil, err
	}

	where, args := applyUsageFilter(filter, 1)
	where, args = applyUsageScope(ctx, where, args)
	limitClause := ""
	if limit > 0 {
		limitClause = fmt.Sprintf(" LIMIT %d", limit)
	}

	// Resolve labels only for users present in the already workspace-filtered
	// accounting set. Do not expose the installation's account directory.
	label := "''"
	if col == "user_id" {
		label = fmt.Sprintf("COALESCE((SELECT username FROM %s WHERE id = e.user_id), '')", p.tableAuthUsers.GetTable())
	}
	q := fmt.Sprintf(
		`SELECT %s AS _key, %s AS label, %s FROM %s e%s GROUP BY %s ORDER BY cost_cents DESC, request_count DESC, %s ASC%s`,
		col, label, usageAggregateSelect, p.tableCostEvents.GetTable(), where, col, col, limitClause,
	)

	rows, err := p.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("usage grouped: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []service.UsageSummary
	for rows.Next() {
		var row service.UsageSummary
		var key sql.NullString
		var first, last sql.NullTime
		if err := rows.Scan(
			&key,
			&row.Label,
			&row.InputTokens, &row.OutputTokens, &row.CacheReadTokens, &row.CacheWriteTokens, &row.TotalTokens,
			&row.RequestCount, &row.PricedRequestCount, &row.ErrorCount, &row.CostCents,
			&row.AvgLatencyMs, &row.P50LatencyMs, &row.P95LatencyMs, &row.P99LatencyMs, &row.MaxLatencyMs, &row.TotalLatencyMs,
			&first, &last,
		); err != nil {
			return nil, fmt.Errorf("scan usage group row: %w", err)
		}
		row.Key = key.String
		if first.Valid {
			row.FirstEventAt = first.Time.Format(time.RFC3339)
		}
		if last.Valid {
			row.LastEventAt = last.Time.Format(time.RFC3339)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (p *Postgres) GetUsageTimeSeries(ctx context.Context, filter service.UsageFilter, bucket string) ([]service.UsageTimeSeriesPoint, error) {
	var truncUnit string
	switch bucket {
	case "hour":
		truncUnit = "hour"
	case "day", "":
		truncUnit = "day"
	default:
		return nil, fmt.Errorf("invalid bucket: %q (expected hour or day)", bucket)
	}

	where, args := applyUsageFilter(filter, 1)
	where, args = applyUsageScope(ctx, where, args)
	q := fmt.Sprintf(
		`SELECT date_trunc('%s', created_at) AS bucket,
            COALESCE(SUM(input_tokens), 0),
            COALESCE(SUM(output_tokens), 0),
            COALESCE(SUM(cache_read_tokens), 0),
            COALESCE(SUM(cache_write_tokens), 0),
            COALESCE(SUM(input_tokens), 0) + COALESCE(SUM(output_tokens), 0) + COALESCE(SUM(cache_read_tokens), 0) + COALESCE(SUM(cache_write_tokens), 0),
            COUNT(*),
			COUNT(*) FILTER (WHERE cost_available),
            COALESCE(SUM(CASE WHEN status = 'error' THEN 1 ELSE 0 END), 0),
            COALESCE(SUM(cost_cents), 0),
            COALESCE(AVG(NULLIF(latency_ms, 0)), 0),
			COALESCE(percentile_cont(0.95) WITHIN GROUP (ORDER BY latency_ms) FILTER (WHERE latency_ms > 0), 0)
         FROM %s%s
         GROUP BY bucket
         ORDER BY bucket ASC`,
		truncUnit, p.tableCostEvents.GetTable(), where,
	)

	rows, err := p.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("usage timeseries: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []service.UsageTimeSeriesPoint
	for rows.Next() {
		var point service.UsageTimeSeriesPoint
		var bucketT time.Time
		if err := rows.Scan(
			&bucketT,
			&point.InputTokens, &point.OutputTokens, &point.CacheReadTokens, &point.CacheWriteTokens, &point.TotalTokens,
			&point.RequestCount, &point.PricedRequestCount, &point.ErrorCount, &point.CostCents, &point.AvgLatencyMs, &point.P95LatencyMs,
		); err != nil {
			return nil, fmt.Errorf("scan timeseries row: %w", err)
		}
		point.Bucket = bucketT.UTC().Format(time.RFC3339)
		out = append(out, point)
	}
	return out, rows.Err()
}
