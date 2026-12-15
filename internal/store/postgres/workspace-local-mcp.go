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

	atcrypto "github.com/rakunlabs/at/internal/crypto"
	"github.com/rakunlabs/at/internal/service"
)

type workspaceLocalMCPRow struct {
	ID          string
	WorkspaceID string
	OwnerUserID string
	Name        string
	URL         string
	Headers     string
	Auth        string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

var _ service.WorkspaceLocalMCPServerStorer = (*Postgres)(nil)

var workspaceLocalMCPColumns = []interface{}{
	"id", "workspace_id", "owner_user_id", "name", "url", "headers", "auth", "created_at", "updated_at",
}

func scanWorkspaceLocalMCP(scanner interface{ Scan(...interface{}) error }, row *workspaceLocalMCPRow) error {
	return scanner.Scan(&row.ID, &row.WorkspaceID, &row.OwnerUserID, &row.Name, &row.URL, &row.Headers, &row.Auth, &row.CreatedAt, &row.UpdatedAt)
}

func encodeLocalMCPHeaders(headers map[string]string, key []byte) (string, error) {
	if len(headers) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(headers)
	if err != nil {
		return "", fmt.Errorf("marshal local MCP headers: %w", err)
	}

	return encryptVariableValue(string(raw), key)
}

// encodeLocalMCPAuth stores the sign-in configuration as plain JSON: it holds
// no secret (tokens are per account, in preferences).
func encodeLocalMCPAuth(auth *service.LocalMCPAuth) (string, error) {
	if auth == nil {
		return "", nil
	}
	raw, err := json.Marshal(auth)
	if err != nil {
		return "", fmt.Errorf("marshal local MCP auth: %w", err)
	}

	return string(raw), nil
}

func decodeLocalMCPHeaders(stored string, key []byte) (map[string]string, error) {
	if stored == "" {
		return nil, nil
	}
	if atcrypto.IsEncrypted(stored) {
		plain, err := atcrypto.Decrypt(stored, key)
		if err != nil {
			return nil, fmt.Errorf("decrypt local MCP headers: %w", err)
		}
		stored = plain
	}
	var headers map[string]string
	if err := json.Unmarshal([]byte(stored), &headers); err != nil {
		return nil, fmt.Errorf("decode local MCP headers: %w", err)
	}

	return headers, nil
}

func (p *Postgres) workspaceLocalMCPRecord(row workspaceLocalMCPRow, actor string) (*service.WorkspaceLocalMCPServer, error) {
	p.encKeyMu.RLock()
	key := p.encKey
	p.encKeyMu.RUnlock()
	headers, err := decodeLocalMCPHeaders(row.Headers, key)
	if err != nil {
		return nil, err
	}

	var auth *service.LocalMCPAuth
	if row.Auth != "" {
		auth = &service.LocalMCPAuth{}
		if err := json.Unmarshal([]byte(row.Auth), auth); err != nil {
			return nil, fmt.Errorf("decode local MCP auth: %w", err)
		}
	}

	return &service.WorkspaceLocalMCPServer{
		LocalMCPServer: service.LocalMCPServer{
			ID: row.ID, Name: row.Name, URL: row.URL, Headers: headers, Auth: auth,
			CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339),
		},
		WorkspaceID: row.WorkspaceID,
		OwnerUserID: row.OwnerUserID,
		CanEdit:     row.OwnerUserID == actor,
	}, nil
}

func workspaceLocalMCPStoreError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return service.ErrLocalMCPNameConflict
	}

	return err
}

func (p *Postgres) ListWorkspaceLocalMCPServers(ctx context.Context, workspaceID string) ([]service.WorkspaceLocalMCPServer, error) {
	actor, err := p.workspaceChatCommandActor(ctx, workspaceID)
	if err != nil {
		return nil, err
	}

	sqlStr, _, err := p.goqu.From(p.workspaceTable("workspace_local_mcp_servers")).
		Select(workspaceLocalMCPColumns...).
		Where(goqu.I("workspace_id").Eq(workspaceID)).
		Order(goqu.L("lower(name)").Asc()).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build list workspace local MCP servers query: %w", err)
	}

	rows, err := p.db.QueryContext(ctx, sqlStr)
	if err != nil {
		return nil, fmt.Errorf("list workspace local MCP servers: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	items := []service.WorkspaceLocalMCPServer{}
	for rows.Next() {
		var row workspaceLocalMCPRow
		if err := scanWorkspaceLocalMCP(rows, &row); err != nil {
			return nil, fmt.Errorf("scan workspace local MCP server: %w", err)
		}
		rec, err := p.workspaceLocalMCPRecord(row, actor.UserID)
		if err != nil {
			return nil, err
		}
		items = append(items, *rec)
	}

	return items, rows.Err()
}

func (p *Postgres) GetWorkspaceLocalMCPServer(ctx context.Context, id string) (*service.WorkspaceLocalMCPServer, error) {
	actor, err := p.workspaceChatCommandActor(ctx, "")
	if err != nil {
		return nil, err
	}

	sqlStr, _, err := p.goqu.From(p.workspaceTable("workspace_local_mcp_servers")).
		Select(workspaceLocalMCPColumns...).
		Where(goqu.I("id").Eq(id), goqu.I("workspace_id").Eq(actor.WorkspaceID)).
		ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build get workspace local MCP server query: %w", err)
	}

	var row workspaceLocalMCPRow
	err = scanWorkspaceLocalMCP(p.db.QueryRowContext(ctx, sqlStr), &row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get workspace local MCP server: %w", err)
	}

	return p.workspaceLocalMCPRecord(row, actor.UserID)
}

func (p *Postgres) CreateWorkspaceLocalMCPServer(ctx context.Context, server service.WorkspaceLocalMCPServer) (*service.WorkspaceLocalMCPServer, error) {
	actor, err := p.workspaceChatCommandActor(ctx, server.WorkspaceID)
	if err != nil {
		return nil, err
	}

	p.encKeyMu.RLock()
	key := p.encKey
	p.encKeyMu.RUnlock()
	headers, err := encodeLocalMCPHeaders(server.Headers, key)
	if err != nil {
		return nil, err
	}
	auth, err := encodeLocalMCPAuth(server.Auth)
	if err != nil {
		return nil, err
	}

	sqlStr, _, err := p.goqu.Insert(p.workspaceTable("workspace_local_mcp_servers")).Rows(goqu.Record{
		"id": ulid.Make().String(), "workspace_id": actor.WorkspaceID, "owner_user_id": actor.UserID,
		"name": server.Name, "url": server.URL, "headers": headers, "auth": auth,
	}).Returning(workspaceLocalMCPColumns...).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build create workspace local MCP server query: %w", err)
	}

	var row workspaceLocalMCPRow
	if err := scanWorkspaceLocalMCP(p.db.QueryRowContext(ctx, sqlStr), &row); err != nil {
		return nil, fmt.Errorf("create workspace local MCP server: %w", workspaceLocalMCPStoreError(err))
	}

	return p.workspaceLocalMCPRecord(row, actor.UserID)
}

func (p *Postgres) UpdateWorkspaceLocalMCPServer(ctx context.Context, id string, server service.WorkspaceLocalMCPServer) (*service.WorkspaceLocalMCPServer, error) {
	actor, err := p.workspaceChatCommandActor(ctx, server.WorkspaceID)
	if err != nil {
		return nil, err
	}

	p.encKeyMu.RLock()
	key := p.encKey
	p.encKeyMu.RUnlock()
	headers, err := encodeLocalMCPHeaders(server.Headers, key)
	if err != nil {
		return nil, err
	}
	auth, err := encodeLocalMCPAuth(server.Auth)
	if err != nil {
		return nil, err
	}

	sqlStr, _, err := p.goqu.Update(p.workspaceTable("workspace_local_mcp_servers")).Set(goqu.Record{
		"name": server.Name, "url": server.URL, "headers": headers, "auth": auth, "updated_at": goqu.L("clock_timestamp()"),
	}).Where(
		goqu.I("id").Eq(id), goqu.I("workspace_id").Eq(actor.WorkspaceID), goqu.I("owner_user_id").Eq(actor.UserID),
	).Returning(workspaceLocalMCPColumns...).ToSQL()
	if err != nil {
		return nil, fmt.Errorf("build update workspace local MCP server query: %w", err)
	}

	var row workspaceLocalMCPRow
	err = scanWorkspaceLocalMCP(p.db.QueryRowContext(ctx, sqlStr), &row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("update workspace local MCP server: %w", workspaceLocalMCPStoreError(err))
	}

	return p.workspaceLocalMCPRecord(row, actor.UserID)
}

func (p *Postgres) DeleteWorkspaceLocalMCPServer(ctx context.Context, id string) error {
	actor, err := p.workspaceChatCommandActor(ctx, "")
	if err != nil {
		return err
	}
	sqlStr, _, err := p.goqu.Delete(p.workspaceTable("workspace_local_mcp_servers")).Where(
		goqu.I("id").Eq(id), goqu.I("workspace_id").Eq(actor.WorkspaceID), goqu.I("owner_user_id").Eq(actor.UserID),
	).ToSQL()
	if err != nil {
		return fmt.Errorf("build delete workspace local MCP server query: %w", err)
	}
	result, err := p.db.ExecContext(ctx, sqlStr)
	if err != nil {
		return fmt.Errorf("delete workspace local MCP server: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("read deleted workspace local MCP server count: %w", err)
	} else if count == 0 {
		return sql.ErrNoRows
	}

	return nil
}

// rotateWorkspaceLocalMCPKey re-encrypts shared header maps inside
// RotateEncryptionKey's transaction.
func (p *Postgres) rotateWorkspaceLocalMCPKey(ctx context.Context, tx *sql.Tx, oldKey, newKey []byte) error {
	table := p.workspaceTable("workspace_local_mcp_servers")
	q, _, err := p.goqu.From(table).Select("id", "headers").Where(goqu.I("headers").Neq("")).ForUpdate(goqu.Wait).ToSQL()
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	values := map[string]string{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			_ = rows.Close()
			return err
		}
		values[id] = raw
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for id, raw := range values {
		headers, err := decodeLocalMCPHeaders(raw, oldKey)
		if err != nil {
			return err
		}
		encoded, err := encodeLocalMCPHeaders(headers, newKey)
		if err != nil {
			return err
		}
		q, _, err := p.goqu.Update(table).Set(goqu.Record{"headers": encoded}).Where(goqu.Ex{"id": id}).ToSQL()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}

	return nil
}
