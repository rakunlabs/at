package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/rakunlabs/at/internal/config"
	atcrypto "github.com/rakunlabs/at/internal/crypto"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/query"
	"github.com/rakunlabs/types"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/doug-martin/goqu/v9"
	_ "github.com/doug-martin/goqu/v9/dialect/postgres"
	"github.com/doug-martin/goqu/v9/exp"
)

var (
	ConnMaxLifetime = 15 * time.Minute
	MaxIdleConns    = 3
	MaxOpenConns    = 3

	DefaultTablePrefix = "at_"
)

type Postgres struct {
	db   *sql.DB
	goqu *goqu.Database

	// datasource and schema open dedicated connections that must not hold a
	// pool slot for their lifetime (the channel notification listener).
	datasource string
	schema     string

	tableProviders                  exp.IdentifierExpression
	tableAPITokens                  exp.IdentifierExpression
	tableWorkflows                  exp.IdentifierExpression
	tableWorkflowVersions           exp.IdentifierExpression
	tableTriggers                   exp.IdentifierExpression
	tableSkills                     exp.IdentifierExpression
	tableVariables                  exp.IdentifierExpression
	tableNodeConfigs                exp.IdentifierExpression
	tableAgents                     exp.IdentifierExpression
	tableChatSessions               exp.IdentifierExpression
	tableChatMessages               exp.IdentifierExpression
	tableMCPServers                 exp.IdentifierExpression
	tableMCPSets                    exp.IdentifierExpression
	tableBotConfigs                 exp.IdentifierExpression
	tableMarketplaces               exp.IdentifierExpression
	tableMarketplaceSources         exp.IdentifierExpression
	tableTokenUsage                 exp.IdentifierExpression
	tableUserPreferences            exp.IdentifierExpression
	tableWorkspaceChatPresets       exp.IdentifierExpression
	tableProviderTemplates          exp.IdentifierExpression
	tableWorkspaceChatCommands      exp.IdentifierExpression
	tableOrganizations              exp.IdentifierExpression
	tableGoals                      exp.IdentifierExpression
	tableTasks                      exp.IdentifierExpression
	tableAgentBudgets               exp.IdentifierExpression
	tableAgentUsage                 exp.IdentifierExpression
	tableModelPricing               exp.IdentifierExpression
	tableAgentHeartbeats            exp.IdentifierExpression
	tableProjects                   exp.IdentifierExpression
	tableIssueComments              exp.IdentifierExpression
	tableLabels                     exp.IdentifierExpression
	tableTaskLabels                 exp.IdentifierExpression
	tableHeartbeatRuns              exp.IdentifierExpression
	tableWakeupRequests             exp.IdentifierExpression
	tableAgentRuntimeState          exp.IdentifierExpression
	tableAgentTaskSessions          exp.IdentifierExpression
	tableApprovals                  exp.IdentifierExpression
	tableAgentConfigRevisions       exp.IdentifierExpression
	tableCostEvents                 exp.IdentifierExpression
	tableOrganizationAgents         exp.IdentifierExpression
	tablePackSources                exp.IdentifierExpression
	tableGuides                     exp.IdentifierExpression
	tableConnections                exp.IdentifierExpression
	tableConnectors                 exp.IdentifierExpression
	tableRoutingProfiles            exp.IdentifierExpression
	tableFeatureSettings            exp.IdentifierExpression
	tableAgentRuntimeSettings       exp.IdentifierExpression
	tableProviderBudgetPolicies     exp.IdentifierExpression
	tableProviderBudgetOverrides    exp.IdentifierExpression
	tableProviderBudgetUsage        exp.IdentifierExpression
	tableProviderBudgetReservations exp.IdentifierExpression
	tableVirtualProviders           exp.IdentifierExpression
	tableVirtualProviderModels      exp.IdentifierExpression
	tableVirtualProviderGrants      exp.IdentifierExpression
	tableLLMCalls                   exp.IdentifierExpression
	tableLLMTraces                  exp.IdentifierExpression
	tableTraceScores                exp.IdentifierExpression
	tableTraceBookmarks             exp.IdentifierExpression
	tableAuthUsers                  exp.IdentifierExpression
	tableAuthSessions               exp.IdentifierExpression
	tableAuthCredentials            exp.IdentifierExpression
	tableAuthMobileRequests         exp.IdentifierExpression
	tableAuthBootstrap              exp.IdentifierExpression
	tableAuthPasskeys               exp.IdentifierExpression
	tableAuthChallenges             exp.IdentifierExpression
	tablePlaygroundChats            exp.IdentifierExpression
	tablePlaygroundMessages         exp.IdentifierExpression
	tablePlaygroundBranches         exp.IdentifierExpression
	tablePlaygroundBranchMessages   exp.IdentifierExpression
	tableChatAgentMessages          exp.IdentifierExpression
	tableChatQueuedMessages         exp.IdentifierExpression
	tableStorageSettings            exp.IdentifierExpression
	tableTaskBoard                  exp.IdentifierExpression
	tableMediaObjects               exp.IdentifierExpression
	tableStorageObjects             exp.IdentifierExpression
	tableDeveloperSpaces            exp.IdentifierExpression
	tableDeveloperMachines          exp.IdentifierExpression

	// encKey is the AES-256 key used to encrypt/decrypt sensitive provider
	// fields. nil means encryption is disabled. Protected by encKeyMu.
	encKey   []byte
	encKeyMu sync.RWMutex
}

func connectDB(ctx context.Context, datasource, schema string) (*sql.DB, error) {
	db, err := sql.Open("pgx", datasource)
	if err != nil {
		return nil, fmt.Errorf("open postgres connection: %w", err)
	}

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()

		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	// Set schema search path if configured.
	if schema != "" {
		if _, err := db.ExecContext(ctx, fmt.Sprintf("SET search_path TO %s", schema)); err != nil {
			_ = db.Close()

			return nil, fmt.Errorf("set search_path: %w", err)
		}
	}

	return db, nil
}

func New(ctx context.Context, cfg *config.StorePostgres, encKey []byte) (*Postgres, error) {
	if cfg == nil {
		return nil, errors.New("postgres configuration is nil")
	}

	if cfg.Datasource == "" {
		return nil, errors.New("postgres datasource is required")
	}

	tablePrefix := DefaultTablePrefix
	if cfg.TablePrefix != nil {
		tablePrefix = *cfg.TablePrefix
	}

	// /////////////////////////////////////////////
	// Run migrations.
	migrate := cfg.Migrate
	if migrate.Table == "" {
		migrate.Table = "migrations"
	}

	if migrate.Datasource == "" {
		migrate.Datasource = cfg.Datasource
	}

	if migrate.Schema == "" {
		migrate.Schema = cfg.Schema
	}

	migrate.Table = tablePrefix + migrate.Table
	if migrate.Values == nil {
		migrate.Values = make(map[string]string)
	}
	migrate.Values["TABLE_PREFIX"] = tablePrefix

	if err := MigrateDB(ctx, &migrate); err != nil {
		return nil, fmt.Errorf("migrate store postgres: %w", err)
	}
	// /////////////////////////////////////////////

	db, err := connectDB(ctx, cfg.Datasource, cfg.Schema)
	if err != nil {
		return nil, err
	}

	if cfg.ConnMaxLifetime != nil {
		ConnMaxLifetime = *cfg.ConnMaxLifetime
	}
	if cfg.MaxIdleConns != nil {
		MaxIdleConns = *cfg.MaxIdleConns
	}
	if cfg.MaxOpenConns != nil {
		MaxOpenConns = *cfg.MaxOpenConns
	}

	db.SetConnMaxLifetime(ConnMaxLifetime)
	db.SetMaxIdleConns(MaxIdleConns)
	db.SetMaxOpenConns(MaxOpenConns)

	slog.Info("connected to store postgres")

	dbGoqu := goqu.New("postgres", db)

	return &Postgres{
		db:                              db,
		goqu:                            dbGoqu,
		datasource:                      cfg.Datasource,
		schema:                          cfg.Schema,
		tableAuthUsers:                  goqu.T(tablePrefix + "auth_users"),
		tableAuthSessions:               goqu.T(tablePrefix + "auth_sessions"),
		tableAuthCredentials:            goqu.T(tablePrefix + "auth_credentials"),
		tableAuthMobileRequests:         goqu.T(tablePrefix + "auth_mobile_requests"),
		tableAuthBootstrap:              goqu.T(tablePrefix + "auth_bootstrap"),
		tableAuthPasskeys:               goqu.T(tablePrefix + "auth_passkeys"),
		tableAuthChallenges:             goqu.T(tablePrefix + "auth_challenges"),
		tablePlaygroundChats:            goqu.T(tablePrefix + "playground_conversations"),
		tablePlaygroundMessages:         goqu.T(tablePrefix + "playground_messages"),
		tablePlaygroundBranches:         goqu.T(tablePrefix + "playground_branches"),
		tablePlaygroundBranchMessages:   goqu.T(tablePrefix + "playground_branch_messages"),
		tableChatAgentMessages:          goqu.T(tablePrefix + "chat_agent_messages"),
		tableChatQueuedMessages:         goqu.T(tablePrefix + "chat_queued_messages"),
		tableStorageSettings:            goqu.T(tablePrefix + "storage_settings"),
		tableTaskBoard:                  goqu.T(tablePrefix + "task_board_settings"),
		tableMediaObjects:               goqu.T(tablePrefix + "storage_objects"),
		tableStorageObjects:             goqu.T(tablePrefix + "storage_objects"),
		tableDeveloperSpaces:            goqu.T(tablePrefix + "developer_spaces"),
		tableDeveloperMachines:          goqu.T(tablePrefix + "developer_machines"),
		tableProviders:                  goqu.T(tablePrefix + "providers"),
		tableAPITokens:                  goqu.T(tablePrefix + "tokens"),
		tableWorkflows:                  goqu.T(tablePrefix + "workflows"),
		tableWorkflowVersions:           goqu.T(tablePrefix + "workflow_versions"),
		tableTriggers:                   goqu.T(tablePrefix + "triggers"),
		tableSkills:                     goqu.T(tablePrefix + "skills"),
		tableVariables:                  goqu.T(tablePrefix + "variables"),
		tableNodeConfigs:                goqu.T(tablePrefix + "node_configs"),
		tableAgents:                     goqu.T(tablePrefix + "agents"),
		tableChatSessions:               goqu.T(tablePrefix + "chat_sessions"),
		tableChatMessages:               goqu.T(tablePrefix + "chat_messages"),
		tableMCPServers:                 goqu.T(tablePrefix + "mcp_servers"),
		tableMCPSets:                    goqu.T(tablePrefix + "mcp_sets"),
		tableBotConfigs:                 goqu.T(tablePrefix + "bot_configs"),
		tableMarketplaces:               goqu.T(tablePrefix + "marketplaces"),
		tableMarketplaceSources:         goqu.T(tablePrefix + "marketplace_sources"),
		tableTokenUsage:                 goqu.T(tablePrefix + "token_usage"),
		tableUserPreferences:            goqu.T(tablePrefix + "user_preferences"),
		tableWorkspaceChatPresets:       goqu.T(tablePrefix + "workspace_chat_presets"),
		tableProviderTemplates:          goqu.T(tablePrefix + "provider_templates"),
		tableWorkspaceChatCommands:      goqu.T(tablePrefix + "workspace_chat_commands"),
		tableOrganizations:              goqu.T(tablePrefix + "organizations"),
		tableGoals:                      goqu.T(tablePrefix + "goals"),
		tableTasks:                      goqu.T(tablePrefix + "tasks"),
		tableAgentBudgets:               goqu.T(tablePrefix + "agent_budgets"),
		tableAgentUsage:                 goqu.T(tablePrefix + "agent_usage"),
		tableModelPricing:               goqu.T(tablePrefix + "model_pricing"),
		tableAgentHeartbeats:            goqu.T(tablePrefix + "agent_heartbeats"),
		tableProjects:                   goqu.T(tablePrefix + "projects"),
		tableIssueComments:              goqu.T(tablePrefix + "issue_comments"),
		tableLabels:                     goqu.T(tablePrefix + "labels"),
		tableTaskLabels:                 goqu.T(tablePrefix + "task_labels"),
		tableHeartbeatRuns:              goqu.T(tablePrefix + "heartbeat_runs"),
		tableWakeupRequests:             goqu.T(tablePrefix + "wakeup_requests"),
		tableAgentRuntimeState:          goqu.T(tablePrefix + "agent_runtime_state"),
		tableAgentTaskSessions:          goqu.T(tablePrefix + "agent_task_sessions"),
		tableApprovals:                  goqu.T(tablePrefix + "approvals"),
		tableAgentConfigRevisions:       goqu.T(tablePrefix + "agent_config_revisions"),
		tableCostEvents:                 goqu.T(tablePrefix + "cost_events"),
		tableOrganizationAgents:         goqu.T(tablePrefix + "organization_agents"),
		tablePackSources:                goqu.T(tablePrefix + "pack_sources"),
		tableGuides:                     goqu.T(tablePrefix + "guides"),
		tableConnections:                goqu.T(tablePrefix + "connections"),
		tableConnectors:                 goqu.T(tablePrefix + "connectors"),
		tableRoutingProfiles:            goqu.T(tablePrefix + "routing_profiles"),
		tableFeatureSettings:            goqu.T(tablePrefix + "feature_settings"),
		tableAgentRuntimeSettings:       goqu.T(tablePrefix + "agent_runtime_settings"),
		tableProviderBudgetPolicies:     goqu.T(tablePrefix + "provider_budget_policies"),
		tableProviderBudgetOverrides:    goqu.T(tablePrefix + "provider_budget_overrides"),
		tableProviderBudgetUsage:        goqu.T(tablePrefix + "provider_budget_usage"),
		tableProviderBudgetReservations: goqu.T(tablePrefix + "provider_budget_reservations"),
		tableVirtualProviders:           goqu.T(tablePrefix + "virtual_providers"),
		tableVirtualProviderModels:      goqu.T(tablePrefix + "virtual_provider_models"),
		tableVirtualProviderGrants:      goqu.T(tablePrefix + "virtual_provider_grants"),
		tableLLMCalls:                   goqu.T(tablePrefix + "llm_calls"),
		tableLLMTraces:                  goqu.T(tablePrefix + "llm_traces"),
		tableTraceScores:                goqu.T(tablePrefix + "trace_scores"),
		tableTraceBookmarks:             goqu.T(tablePrefix + "trace_bookmarks"),
		encKey:                          encKey,
	}, nil
}

func (p *Postgres) Close() {
	if p.db != nil {
		if err := p.db.Close(); err != nil {
			slog.Error("close store postgres connection", "error", err)
		}
	}
}

// ─── Provider CRUD ───

type providerRow struct {
	WorkspaceID string        `db:"workspace_id" goqu:"skipupdate"`
	OwnerUserID string        `db:"owner_user_id" goqu:"skipupdate"`
	ID          string        `db:"id" goqu:"skipupdate"`
	Key         string        `db:"key"`
	Config      types.RawJSON `db:"config"`
	CreatedAt   time.Time     `db:"created_at" goqu:"skipupdate"`
	UpdatedAt   time.Time     `db:"updated_at"`
	CreatedBy   string        `db:"created_by" goqu:"skipupdate"`
	UpdatedBy   string        `db:"updated_by"`
}

func (p *Postgres) ListProviders(ctx context.Context, q *query.Query) (*service.ListResult[service.ProviderRecord], error) {
	actor, err := p.businessPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	sql, total, err := p.buildListQuery(ctx, p.tableProviders, q, "id", "key", "config", "created_at", "updated_at", "created_by", "updated_by", "workspace_id")
	if err != nil {
		return nil, fmt.Errorf("build list query: %w", err)
	}

	rows, err := p.db.QueryContext(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	p.encKeyMu.RLock()
	encKey := p.encKey
	p.encKeyMu.RUnlock()

	var items []service.ProviderRecord
	for rows.Next() {
		var row providerRow
		if err := rows.Scan(&row.ID, &row.Key, &row.Config, &row.CreatedAt, &row.UpdatedAt, &row.CreatedBy, &row.UpdatedBy, &row.WorkspaceID); err != nil {
			return nil, fmt.Errorf("scan provider row: %w", err)
		}

		rec, err := rowToRecord(row, encKey)
		if err != nil {
			return nil, err
		}
		providerReadDTO(actor, rec)
		items = append(items, *rec)
	}

	offset, limit := getPagination(q)

	return &service.ListResult[service.ProviderRecord]{
		Data: items,
		Meta: service.ListMeta{
			Total:  total,
			Offset: offset,
			Limit:  limit,
		},
	}, rows.Err()
}

func (p *Postgres) GetProvider(ctx context.Context, key string) (*service.ProviderRecord, error) {
	scope, err := p.businessReadScope(ctx, p.tableProviders)
	if err != nil {
		return nil, err
	}
	query, _, err := p.goqu.From(p.tableProviders).
		Select("id", "key", "config", "created_at", "updated_at", "created_by", "updated_by", "workspace_id").
		Where(scope, goqu.I("key").Eq(key)).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build get query: %w", err)
	}

	var row providerRow
	err = p.db.QueryRowContext(ctx, query).Scan(&row.ID, &row.Key, &row.Config, &row.CreatedAt, &row.UpdatedAt, &row.CreatedBy, &row.UpdatedBy, &row.WorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get provider %q: %w", key, err)
	}

	p.encKeyMu.RLock()
	encKey := p.encKey
	p.encKeyMu.RUnlock()

	rec, err := rowToRecord(row, encKey)
	if err != nil {
		return nil, err
	}
	actor, err := p.businessPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	providerReadDTO(actor, rec)
	return rec, nil
}

func (p *Postgres) CreateProvider(ctx context.Context, record service.ProviderRecord) (*service.ProviderRecord, error) {
	if err := record.Config.Quota.Validate(); err != nil {
		return nil, err
	}
	w, err := p.beginBusinessWrite(ctx, p.tableProviders, "providers.write", "")
	if err != nil {
		return nil, err
	}
	defer w.tx.Rollback() //nolint:errcheck
	if record.WorkspaceID != "" && record.WorkspaceID != w.actor.WorkspaceID {
		return nil, service.ErrAccessDenied
	}
	if record.Config.SharedWithAllWorkspaces && (!w.actor.PlatformAdmin || w.actor.WorkspaceID != "legacy-default") {
		return nil, fmt.Errorf("only a platform administrator can share providers from the Default workspace: %w", service.ErrAccessDenied)
	}
	if !w.actor.Allows("credentials.manage", service.AccessResource{WorkspaceID: w.actor.WorkspaceID}) {
		return nil, service.ErrAccessDenied
	}
	if err := p.linkProviderTemplate(ctx, w.tx, w.actor.WorkspaceID, &record.Config, nil); err != nil {
		return nil, err
	}
	p.encKeyMu.RLock()
	encKey := p.encKey
	p.encKeyMu.RUnlock()

	storeCfg, err := atcrypto.EncryptLLMConfig(record.Config, encKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt config: %w", err)
	}

	configJSON, err := json.Marshal(storeCfg)
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}

	key := record.Key
	id := ulid.Make().String()
	now := time.Now().UTC()

	query, _, err := p.goqu.Insert(p.tableProviders).Rows(
		goqu.Record{
			"workspace_id": w.actor.WorkspaceID,
			"id":           id,
			"key":          key,
			"config":       types.RawJSON(configJSON),
			"created_at":   now,
			"updated_at":   now,
			"created_by":   record.CreatedBy,
			"updated_by":   record.UpdatedBy,
		},
	).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build insert query: %w", err)
	}

	if _, err := w.tx.ExecContext(ctx, query); err != nil {
		return nil, fmt.Errorf("create provider %q: %w", key, err)
	}
	if err = w.tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit provider: %w", err)
	}

	scope := service.ProviderScopeWorkspace
	if record.Config.SharedWithAllWorkspaces {
		scope = service.ProviderScopeGlobal
	}
	return &service.ProviderRecord{
		WorkspaceID: w.actor.WorkspaceID,
		ID:          id,
		Key:         key,
		Scope:       scope,
		Config:      record.Config,
		CreatedAt:   now.Format(time.RFC3339),
		UpdatedAt:   now.Format(time.RFC3339),
		CreatedBy:   record.CreatedBy,
		UpdatedBy:   record.UpdatedBy,
	}, nil
}

func (p *Postgres) UpdateProvider(ctx context.Context, key string, record service.ProviderRecord) (*service.ProviderRecord, error) {
	if err := record.Config.Quota.Validate(); err != nil {
		return nil, err
	}
	w, err := p.beginBusinessNamedWrite(ctx, p.tableProviders, "key", key, "providers.write")
	if err != nil {
		return nil, err
	}
	defer w.tx.Rollback() //nolint:errcheck
	if err := p.checkProviderSharingWrite(ctx, w, key, record.Config.SharedWithAllWorkspaces); err != nil {
		return nil, err
	}
	if record.WorkspaceID != "" && record.WorkspaceID != w.actor.WorkspaceID {
		return nil, service.ErrAccessDenied
	}
	if !w.actor.Allows("credentials.manage", service.AccessResource{WorkspaceID: w.actor.WorkspaceID}) {
		return nil, service.ErrAccessDenied
	}
	prev, err := storedProviderConfig(ctx, w.tx, p.tableProviders, w.predicate, goqu.I("key").Eq(key))
	if err != nil {
		return nil, err
	}
	if err := p.linkProviderTemplate(ctx, w.tx, w.actor.WorkspaceID, &record.Config, prev); err != nil {
		return nil, err
	}
	p.encKeyMu.RLock()
	encKey := p.encKey
	p.encKeyMu.RUnlock()

	storeCfg, err := atcrypto.EncryptLLMConfig(record.Config, encKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt config: %w", err)
	}

	configJSON, err := json.Marshal(storeCfg)
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}

	now := time.Now().UTC()

	query, _, err := p.goqu.Update(p.tableProviders).Set(
		goqu.Record{
			"config":     types.RawJSON(configJSON),
			"updated_at": now,
			"updated_by": record.UpdatedBy,
		},
	).Where(w.predicate, goqu.I("key").Eq(key)).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build update query: %w", err)
	}

	res, err := w.tx.ExecContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("update provider %q: %w", key, err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("rows affected: %w", err)
	}
	if affected == 0 {
		return nil, nil
	}
	if err = w.tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit provider update: %w", err)
	}

	return p.GetProvider(ctx, key)
}

func (p *Postgres) DeleteProvider(ctx context.Context, key string) error {
	w, err := p.beginBusinessNamedWrite(ctx, p.tableProviders, "key", key, "providers.write")
	if err != nil {
		return err
	}
	defer w.tx.Rollback() //nolint:errcheck
	if err := p.checkProviderSharingWrite(ctx, w, key, false); err != nil {
		return err
	}
	query, _, err := p.goqu.Delete(p.tableProviders).
		Where(w.predicate, goqu.I("key").Eq(key)).
		ToSQL()
	if err != nil {
		return fmt.Errorf("build delete query: %w", err)
	}

	_, err = w.tx.ExecContext(ctx, query)
	if err != nil {
		return fmt.Errorf("delete provider %q: %w", key, err)
	}

	return w.tx.Commit()
}

// ─── Helpers ───

func rowToRecord(row providerRow, encKey []byte) (*service.ProviderRecord, error) {
	var cfg config.LLMConfig
	if err := json.Unmarshal(row.Config, &cfg); err != nil {
		return nil, fmt.Errorf("unmarshal provider config for %q: %w", row.Key, err)
	}

	cfg, err := atcrypto.DecryptLLMConfig(cfg, encKey)
	if err != nil {
		return nil, fmt.Errorf("decrypt provider config for %q: %w", row.Key, err)
	}
	scope := service.ProviderScopeWorkspace
	if cfg.SharedWithAllWorkspaces {
		scope = service.ProviderScopeGlobal
	}

	return &service.ProviderRecord{
		WorkspaceID: row.WorkspaceID,
		OwnerUserID: row.OwnerUserID,
		ID:          row.ID,
		Key:         row.Key,
		Scope:       scope,
		Config:      cfg,
		CreatedAt:   row.CreatedAt.Format(time.RFC3339),
		UpdatedAt:   row.UpdatedAt.Format(time.RFC3339),
		CreatedBy:   row.CreatedBy,
		UpdatedBy:   row.UpdatedBy,
	}, nil
}

// ─── Key Rotation ───

// RotateEncryptionKey decrypts all provider configs with the current key,
// re-encrypts them with newKey, and updates the rows atomically.
// Passing nil as newKey disables encryption (stores plaintext).
func (p *Postgres) RotateEncryptionKey(ctx context.Context, newKey []byte) error {
	p.encKeyMu.Lock()
	defer p.encKeyMu.Unlock()

	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// Read all provider rows within the transaction with FOR UPDATE to
	// prevent concurrent CRUD writes from inserting rows encrypted with
	// the old key while rotation is in progress.
	selectQuery, _, err := p.goqu.From(p.tableProviders).
		Select("id", "key", "config").
		ForUpdate(exp.Wait).
		ToSQL()
	if err != nil {
		return fmt.Errorf("build select query: %w", err)
	}

	rows, err := tx.QueryContext(ctx, selectQuery)
	if err != nil {
		return fmt.Errorf("list providers for rotation: %w", err)
	}

	type rowData struct {
		id     string
		key    string
		config types.RawJSON
	}

	var allRows []rowData
	for rows.Next() {
		var r rowData
		if err := rows.Scan(&r.id, &r.key, &r.config); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan provider row: %w", err)
		}
		allRows = append(allRows, r)
	}
	_ = rows.Close()

	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate provider rows: %w", err)
	}

	// Re-encrypt each row: decrypt with old key, encrypt with new key.
	for _, r := range allRows {
		var cfg config.LLMConfig
		if err := json.Unmarshal(r.config, &cfg); err != nil {
			return fmt.Errorf("unmarshal config for %q: %w", r.key, err)
		}

		// Decrypt with the current key.
		cfg, err := atcrypto.DecryptLLMConfig(cfg, p.encKey)
		if err != nil {
			return fmt.Errorf("decrypt config for %q: %w", r.key, err)
		}

		// Re-encrypt with the new key (nil newKey = store as plaintext).
		cfg, err = atcrypto.EncryptLLMConfig(cfg, newKey)
		if err != nil {
			return fmt.Errorf("re-encrypt config for %q: %w", r.key, err)
		}

		configJSON, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("marshal config for %q: %w", r.key, err)
		}

		updateQuery, _, err := p.goqu.Update(p.tableProviders).Set(
			goqu.Record{"config": types.RawJSON(configJSON)},
		).Where(goqu.I("id").Eq(r.id)).ToSQL()
		if err != nil {
			return fmt.Errorf("build update query for %q: %w", r.key, err)
		}

		if _, err := tx.ExecContext(ctx, updateQuery); err != nil {
			return fmt.Errorf("update provider %q: %w", r.key, err)
		}
	}

	// Account-security factors and human identity-provider secrets rotate in
	// the same transaction; a partial rotation would strand encrypted rows.
	if err := p.rotateAuthSecurityKey(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate account security: %w", err)
	}
	if err := p.rotateAuthExternalSecrets(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate external identity secrets: %w", err)
	}
	if err := p.rotateConnectionCredentialsKey(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate connection credentials: %w", err)
	}
	if err := p.rotateMCPOAuthPendingKey(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate MCP OAuth pending states: %w", err)
	}
	// The media settings blob carries the S3 secret access key; leaving it
	// behind would orphan it under the previous key.
	if err := p.rotateMediaSettingsKey(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate media storage settings: %w", err)
	}
	if err := p.rotateTraceExportKey(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate trace export settings: %w", err)
	}
	if err := p.rotateWebhookKeys(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate webhook secrets: %w", err)
	}
	if err := p.rotateChannelPushKeys(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate push subscriptions: %w", err)
	}
	if err := p.rotateWorkspaceLocalMCPKey(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate workspace local MCP servers: %w", err)
	}

	if err := p.rotateSecretColumns(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate variables, preferences and node configs: %w", err)
	}
	if err := p.rotateMailSettingsKey(ctx, tx, p.encKey, newKey); err != nil {
		return fmt.Errorf("rotate email settings: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}

	// Update the in-memory key only after a successful commit.
	p.encKey = newKey

	slog.Info("encryption key rotated", "providers_updated", len(allRows))

	return nil
}

// SetEncryptionKey updates the in-memory encryption key without re-encrypting
// database rows. Used by peer instances when they receive a key rotation
// broadcast from the instance that performed the actual rotation.
func (p *Postgres) SetEncryptionKey(newKey []byte) {
	p.encKeyMu.Lock()
	p.encKey = newKey
	p.encKeyMu.Unlock()
}

// EncryptionEnabled reports whether newly written secret records are encrypted.
func (p *Postgres) EncryptionEnabled() bool {
	p.encKeyMu.RLock()
	defer p.encKeyMu.RUnlock()
	return len(p.encKey) > 0
}
