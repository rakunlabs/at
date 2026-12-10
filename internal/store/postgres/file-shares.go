package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.FileShareStorer = (*Postgres)(nil)

type fileShareRow struct {
	ID          string    `db:"id"`
	WorkspaceID string    `db:"workspace_id"`
	Path        string    `db:"path"`
	CreatedBy   string    `db:"created_by"`
	Downloads   int64     `db:"downloads"`
	CreatedAt   time.Time `db:"created_at"`
	ExpiresAt   time.Time `db:"expires_at"`
}

var fileShareColumns = []interface{}{"id", "workspace_id", "path", "created_by", "downloads", "created_at", "expires_at"}

func fileShareRecord(row fileShareRow) service.FileShareLink {
	return service.FileShareLink{
		ID: row.ID, WorkspaceID: row.WorkspaceID, Path: row.Path, CreatedBy: row.CreatedBy, Downloads: row.Downloads,
		CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339), ExpiresAt: row.ExpiresAt.UTC().Format(time.RFC3339),
	}
}

func (p *Postgres) CreateFileShare(ctx context.Context, link service.FileShareLink, keyHash string) (*service.FileShareLink, error) {
	expires, err := time.Parse(time.RFC3339, link.ExpiresAt)
	if err != nil {
		return nil, fmt.Errorf("invalid share expiry: %w", err)
	}
	table := p.workspaceTable("file_shares")
	// Expired links are dead weight; drop this workspace's on each create.
	if _, err := p.goqu.Delete(table).Where(goqu.Ex{"workspace_id": link.WorkspaceID}, goqu.I("expires_at").Lte(goqu.L("clock_timestamp()"))).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("sweep expired file shares: %w", err)
	}
	var live int64
	if _, err := p.goqu.From(table).Select(goqu.COUNT("*")).Where(
		goqu.Ex{"workspace_id": link.WorkspaceID, "path": link.Path}, goqu.I("expires_at").Gt(goqu.L("clock_timestamp()")),
	).ScanValContext(ctx, &live); err != nil {
		return nil, fmt.Errorf("count file shares: %w", err)
	}
	if live >= service.FileShareMaxPerPath {
		return nil, fmt.Errorf("a file can have at most %d active links", service.FileShareMaxPerPath)
	}
	var row fileShareRow
	ok, err := p.goqu.Insert(table).Rows(goqu.Record{
		"id": ulid.Make().String(), "workspace_id": link.WorkspaceID, "path": link.Path,
		"created_by": link.CreatedBy, "key_hash": keyHash, "expires_at": expires.UTC(),
	}).Returning(fileShareColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("create file share: %w", err)
	}
	if !ok {
		return nil, errors.New("create file share: no row returned")
	}
	rec := fileShareRecord(row)
	return &rec, nil
}

func (p *Postgres) ListFileShares(ctx context.Context, workspaceID, path string) ([]service.FileShareLink, error) {
	where := []goqu.Expression{goqu.Ex{"workspace_id": workspaceID}, goqu.I("expires_at").Gt(goqu.L("clock_timestamp()"))}
	if path != "" {
		where = append(where, goqu.Ex{"path": path})
	}
	var rows []fileShareRow
	if err := p.goqu.From(p.workspaceTable("file_shares")).Select(fileShareColumns...).Where(where...).
		Order(goqu.I("created_at").Desc()).Limit(500).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list file shares: %w", err)
	}
	items := make([]service.FileShareLink, 0, len(rows))
	for _, row := range rows {
		items = append(items, fileShareRecord(row))
	}
	return items, nil
}

func (p *Postgres) DeleteFileShare(ctx context.Context, workspaceID, id string) error {
	result, err := p.goqu.Delete(p.workspaceTable("file_shares")).Where(goqu.Ex{"id": id, "workspace_id": workspaceID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("delete file share: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return service.ErrFileShareNotFound
	}
	return nil
}

func (p *Postgres) DeleteFileSharesForPath(ctx context.Context, workspaceID, path string) error {
	if _, err := p.goqu.Delete(p.workspaceTable("file_shares")).Where(goqu.Ex{"workspace_id": workspaceID, "path": path}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("delete file shares: %w", err)
	}
	return nil
}

func (p *Postgres) ResolveFileShare(ctx context.Context, keyHash string) (*service.FileShareLink, error) {
	var row fileShareRow
	ok, err := p.goqu.Update(p.workspaceTable("file_shares")).Set(goqu.Record{"downloads": goqu.L("downloads + 1")}).
		Where(goqu.Ex{"key_hash": keyHash}, goqu.I("expires_at").Gt(goqu.L("clock_timestamp()"))).
		Returning(fileShareColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("resolve file share: %w", err)
	}
	if !ok {
		return nil, service.ErrFileShareNotFound
	}
	rec := fileShareRecord(row)
	return &rec, nil
}
