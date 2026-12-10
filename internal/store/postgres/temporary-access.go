package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.TemporaryAccessStorer = (*Postgres)(nil)

type temporaryAccessRow struct {
	ID           string         `db:"id"`
	WorkspaceID  string         `db:"workspace_id"`
	UserID       string         `db:"user_id"`
	Kind         string         `db:"kind"`
	Role         string         `db:"role"`
	PermissionID sql.NullString `db:"permission_id"`
	Reason       string         `db:"reason"`
	GrantedBy    string         `db:"granted_by"`
	CreatedAt    time.Time      `db:"created_at"`
	ExpiresAt    time.Time      `db:"expires_at"`
}

func (r temporaryAccessRow) record() service.TemporaryAccessGrant {
	return service.TemporaryAccessGrant{
		ID: r.ID, WorkspaceID: r.WorkspaceID, UserID: r.UserID, Kind: r.Kind, Role: r.Role,
		PermissionID: r.PermissionID.String, Reason: r.Reason, GrantedBy: r.GrantedBy,
		CreatedAt: r.CreatedAt.UTC(), ExpiresAt: r.ExpiresAt.UTC(),
	}
}

// activeTemporaryAccess reads unexpired grants. Expiry is decided by the
// database clock, the same clock that stamps and sweeps them.
func (p *Postgres) activeTemporaryAccess(ctx context.Context, q workspaceReader, where goqu.Ex) ([]service.TemporaryAccessGrant, error) {
	var rows []temporaryAccessRow
	if err := q.From(p.workspaceTable("workspace_temporary_grants")).Where(where, goqu.C("expires_at").Gt(goqu.L("now()"))).Order(goqu.C("expires_at").Asc(), goqu.C("id").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("read temporary access: %w", err)
	}
	out := make([]service.TemporaryAccessGrant, 0, len(rows))
	names := map[string]string{}
	for _, r := range rows {
		if r.PermissionID.Valid {
			names[r.WorkspaceID+"/"+r.PermissionID.String] = ""
		}
	}
	if len(names) > 0 {
		var bundles []struct {
			WorkspaceID string `db:"workspace_id"`
			ID          string `db:"id"`
			Bundle      []byte `db:"bundle"`
		}
		ids := make([]string, 0, len(names))
		for _, r := range rows {
			if r.PermissionID.Valid {
				ids = append(ids, r.PermissionID.String)
			}
		}
		if err := q.From(p.workspaceTable("workspace_permissions")).Select("workspace_id", "id", "bundle").Where(goqu.C("id").In(ids)).ScanStructsContext(ctx, &bundles); err != nil {
			return nil, fmt.Errorf("read temporary access bundles: %w", err)
		}
		for _, b := range bundles {
			var meta struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(b.Bundle, &meta) == nil {
				names[b.WorkspaceID+"/"+b.ID] = meta.Name
			}
		}
	}
	for _, r := range rows {
		rec := r.record()
		if r.PermissionID.Valid {
			rec.PermissionName = names[r.WorkspaceID+"/"+r.PermissionID.String]
		}
		out = append(out, rec)
	}
	return out, nil
}

func (p *Postgres) bumpMembershipVersion(ctx context.Context, tx *goqu.TxDatabase, workspaceID, userID string) error {
	if _, err := tx.Update(p.workspaceTable("workspace_memberships")).Set(goqu.Record{"version": goqu.L("version + 1")}).Where(goqu.Ex{"workspace_id": workspaceID, "user_id": userID}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("bump membership version: %w", err)
	}
	return nil
}

// authorizeTemporaryAccess applies the same authority a permanent change of
// the same kind needs, plus the rules specific to temporary grants.
func (p *Postgres) authorizeTemporaryAccess(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, g service.TemporaryAccessGrant) error {
	if g.UserID == a.UserID {
		// Nobody hands themselves authority, temporary or not.
		return service.ErrAccessDenied
	}
	if err := p.workspacePermissionTarget(ctx, tx, a, g.UserID, true); err != nil {
		return err
	}
	var m service.WorkspaceMembership
	found, err := tx.From(p.workspaceTable("workspace_memberships")).Where(goqu.Ex{"workspace_id": a.WorkspaceID, "user_id": g.UserID, "status": "active"}).ScanStructContext(ctx, &m)
	if err != nil {
		return fmt.Errorf("read temporary access member: %w", err)
	}
	if !found {
		return service.ErrAccessResourceNotFound
	}
	switch g.Kind {
	case service.TemporaryAccessRole:
		if !a.PlatformAdmin && !a.Allows("members.manage", service.AccessResource{WorkspaceID: a.WorkspaceID}) {
			return service.ErrAccessDenied
		}
		if g.Role == "owner" || !workspaceMayGrantRole(a, g.Role) {
			return service.ErrAccessDenied
		}
		if service.WorkspaceRoleRank(g.Role) <= service.WorkspaceRoleRank(m.Role) {
			// An elevation that does not elevate is a mistake, not a grant.
			return service.ErrWorkspaceConflict
		}
	case service.TemporaryAccessPermission:
		if !a.PlatformAdmin && !a.Allows("permissions.manage", service.AccessResource{WorkspaceID: a.WorkspaceID}) {
			return service.ErrAccessDenied
		}
		if _, err := p.workspacePermission(ctx, tx, a, g.PermissionID); err != nil {
			return err
		}
	default:
		return service.ErrWorkspaceConflict
	}
	return nil
}

func (p *Postgres) ListTemporaryAccess(ctx context.Context, userID string) ([]service.TemporaryAccessGrant, error) {
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin list temporary access: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	a, err := p.workspaceActor(ctx, tx, "workspace.read")
	if err != nil {
		return nil, err
	}
	// Whoever may manage either kind of grant may see them.
	resource := service.AccessResource{WorkspaceID: a.WorkspaceID}
	if !a.PlatformAdmin && !a.Allows("permissions.read", resource) && !a.Allows("members.read", resource) {
		return nil, service.ErrAccessDenied
	}
	where := goqu.Ex{"workspace_id": a.WorkspaceID}
	if userID != "" {
		where["user_id"] = userID
	}
	return p.activeTemporaryAccess(ctx, tx, where)
}

func (p *Postgres) ListMyTemporaryAccess(ctx context.Context) ([]service.TemporaryAccessGrant, error) {
	a, ok := service.AccessPrincipalFromContext(ctx)
	if !ok || a.WorkspaceID == "" {
		return nil, service.ErrWorkspaceRequired
	}
	return p.activeTemporaryAccess(ctx, p.goqu, goqu.Ex{"workspace_id": a.WorkspaceID, "user_id": a.UserID})
}

func (p *Postgres) GrantTemporaryAccess(ctx context.Context, g service.TemporaryAccessGrant) (*service.TemporaryAccessGrant, error) {
	g.Reason = strings.TrimSpace(g.Reason)
	if len(g.Reason) > service.TemporaryAccessReasonMax || g.UserID == "" {
		return nil, service.ErrWorkspaceConflict
	}
	switch g.Kind {
	case service.TemporaryAccessRole:
		g.PermissionID = ""
	case service.TemporaryAccessPermission:
		g.Role = ""
		if g.PermissionID == "" {
			return nil, service.ErrWorkspaceConflict
		}
	default:
		return nil, service.ErrWorkspaceConflict
	}
	if !service.ValidTemporaryAccessExpiry(time.Now(), g.ExpiresAt) {
		return nil, service.ErrWorkspaceConflict
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin temporary access: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	a, err := p.workspaceActor(ctx, tx, "workspace.read")
	if err != nil {
		return nil, err
	}
	if err = p.authorizeTemporaryAccess(ctx, tx, a, g); err != nil {
		return nil, err
	}
	n, err := tx.From(p.workspaceTable("workspace_temporary_grants")).Where(goqu.Ex{"workspace_id": a.WorkspaceID, "user_id": g.UserID}, goqu.C("expires_at").Gt(goqu.L("now()"))).CountContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("count temporary access: %w", err)
	}
	if n >= service.TemporaryAccessMaxPerUser {
		return nil, service.ErrWorkspaceConflict
	}
	row := goqu.Record{
		"id": ulid.Make().String(), "workspace_id": a.WorkspaceID, "user_id": g.UserID, "kind": g.Kind,
		"role": g.Role, "reason": g.Reason, "granted_by": a.UserID, "expires_at": g.ExpiresAt.UTC(),
	}
	if g.PermissionID != "" {
		row["permission_id"] = g.PermissionID
	}
	var out temporaryAccessRow
	if _, err = tx.Insert(p.workspaceTable("workspace_temporary_grants")).Rows(row).Returning(goqu.Star()).Executor().ScanStructContext(ctx, &out); err != nil {
		return nil, fmt.Errorf("save temporary access: %w", err)
	}
	if err = p.bumpMembershipVersion(ctx, tx, a.WorkspaceID, g.UserID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit temporary access: %w", err)
	}
	rec := out.record()
	slog.Info("temporary access granted", "workspace_id", rec.WorkspaceID, "user_id", rec.UserID, "granted_by", rec.GrantedBy, "kind", rec.Kind, "role", rec.Role, "permission_id", rec.PermissionID, "expires_at", rec.ExpiresAt, "reason", rec.Reason)
	return &rec, nil
}

func (p *Postgres) lockTemporaryAccess(ctx context.Context, tx *goqu.TxDatabase, workspaceID, id string) (*temporaryAccessRow, error) {
	var row temporaryAccessRow
	found, err := tx.From(p.workspaceTable("workspace_temporary_grants")).Where(goqu.Ex{"id": id, "workspace_id": workspaceID}, goqu.C("expires_at").Gt(goqu.L("now()"))).ForUpdate(goqu.Wait).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("read temporary access: %w", err)
	}
	if !found {
		return nil, service.ErrAccessResourceNotFound
	}
	return &row, nil
}

func (p *Postgres) ExtendTemporaryAccess(ctx context.Context, id string, expiresAt time.Time) (*service.TemporaryAccessGrant, error) {
	if !service.ValidTemporaryAccessExpiry(time.Now(), expiresAt) {
		return nil, service.ErrWorkspaceConflict
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin extend temporary access: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	a, err := p.workspaceActor(ctx, tx, "workspace.read")
	if err != nil {
		return nil, err
	}
	row, err := p.lockTemporaryAccess(ctx, tx, a.WorkspaceID, id)
	if err != nil {
		return nil, err
	}
	// Changing the expiry is a new decision, so it is authorized as one.
	// A conflict here means the member's own role caught up with the elevation.
	if err = p.authorizeTemporaryAccess(ctx, tx, a, row.record()); err != nil {
		return nil, err
	}
	var out temporaryAccessRow
	if _, err = tx.Update(p.workspaceTable("workspace_temporary_grants")).Set(goqu.Record{"expires_at": expiresAt.UTC()}).Where(goqu.Ex{"id": id}).Returning(goqu.Star()).Executor().ScanStructContext(ctx, &out); err != nil {
		return nil, fmt.Errorf("extend temporary access: %w", err)
	}
	if err = p.bumpMembershipVersion(ctx, tx, a.WorkspaceID, row.UserID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit extend temporary access: %w", err)
	}
	rec := out.record()
	slog.Info("temporary access changed", "workspace_id", rec.WorkspaceID, "user_id", rec.UserID, "actor_id", a.UserID, "grant_id", rec.ID, "expires_at", rec.ExpiresAt)
	return &rec, nil
}

func (p *Postgres) RevokeTemporaryAccess(ctx context.Context, id string) error {
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin revoke temporary access: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	a, err := p.workspaceActor(ctx, tx, "workspace.read")
	if err != nil {
		return err
	}
	row, err := p.lockTemporaryAccess(ctx, tx, a.WorkspaceID, id)
	if err != nil {
		return err
	}
	// Anyone may give up their own grant; ending someone else's needs the
	// authority that manages that kind of access.
	if row.UserID != a.UserID && !a.PlatformAdmin {
		capability := "permissions.manage"
		if row.Kind == service.TemporaryAccessRole {
			capability = "members.manage"
		}
		if !a.Allows(capability, service.AccessResource{WorkspaceID: a.WorkspaceID}) {
			return service.ErrAccessDenied
		}
		if err = p.workspacePermissionTarget(ctx, tx, a, row.UserID, true); err != nil {
			return err
		}
	}
	if _, err = tx.Delete(p.workspaceTable("workspace_temporary_grants")).Where(goqu.Ex{"id": id}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("revoke temporary access: %w", err)
	}
	if err = p.bumpMembershipVersion(ctx, tx, a.WorkspaceID, row.UserID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit revoke temporary access: %w", err)
	}
	slog.Info("temporary access revoked", "workspace_id", a.WorkspaceID, "user_id", row.UserID, "actor_id", a.UserID, "grant_id", id)
	return nil
}

func (p *Postgres) ExpireTemporaryAccess(ctx context.Context) (int, error) {
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin expire temporary access: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var rows []temporaryAccessRow
	if err = tx.Delete(p.workspaceTable("workspace_temporary_grants")).Where(goqu.C("expires_at").Lte(goqu.L("now()"))).Returning(goqu.Star()).Executor().ScanStructsContext(ctx, &rows); err != nil {
		return 0, fmt.Errorf("expire temporary access: %w", err)
	}
	seen := map[[2]string]bool{}
	for _, r := range rows {
		key := [2]string{r.WorkspaceID, r.UserID}
		if !seen[key] {
			seen[key] = true
			if err = p.bumpMembershipVersion(ctx, tx, r.WorkspaceID, r.UserID); err != nil {
				return 0, err
			}
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit expire temporary access: %w", err)
	}
	for _, r := range rows {
		slog.Info("temporary access expired", "workspace_id", r.WorkspaceID, "user_id", r.UserID, "grant_id", r.ID, "kind", r.Kind, "role", r.Role, "permission_id", r.PermissionID.String)
	}
	return len(rows), nil
}
