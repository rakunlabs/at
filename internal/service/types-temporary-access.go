package service

import (
	"context"
	"time"
)

// Temporary access is a role elevation or a permission bundle granted to an
// existing workspace member until ExpiresAt. The member's stored role is never
// changed, so expiry restores nothing: resolution ignores expired grants and
// the janitor removes them, bumping the membership version so running work
// re-checks.
const (
	TemporaryAccessRole       = "role"
	TemporaryAccessPermission = "permission"

	TemporaryAccessMinDuration = 5 * time.Minute
	TemporaryAccessMaxDuration = 90 * 24 * time.Hour
	TemporaryAccessMaxPerUser  = 20
	TemporaryAccessReasonMax   = 500
)

type TemporaryAccessGrant struct {
	ID           string `json:"id"`
	WorkspaceID  string `json:"workspace_id"`
	UserID       string `json:"user_id"`
	Kind         string `json:"kind"`
	Role         string `json:"role,omitempty"`
	PermissionID string `json:"permission_id,omitempty"`
	// PermissionName is the bundle name at read time, so a holder who cannot
	// read bundles still sees what they hold.
	PermissionName string    `json:"permission_name,omitempty"`
	Reason         string    `json:"reason"`
	GrantedBy      string    `json:"granted_by"`
	CreatedAt      time.Time `json:"created_at"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// ValidTemporaryAccessExpiry reports whether expiresAt lies within the allowed
// window measured from now.
func ValidTemporaryAccessExpiry(now, expiresAt time.Time) bool {
	d := expiresAt.Sub(now)
	return d >= TemporaryAccessMinDuration && d <= TemporaryAccessMaxDuration
}

type TemporaryAccessStorer interface {
	// ListTemporaryAccess lists active grants of the selected workspace; an
	// empty user ID lists every member's.
	ListTemporaryAccess(ctx context.Context, userID string) ([]TemporaryAccessGrant, error)
	// ListMyTemporaryAccess lists the caller's own active grants.
	ListMyTemporaryAccess(ctx context.Context) ([]TemporaryAccessGrant, error)
	GrantTemporaryAccess(ctx context.Context, g TemporaryAccessGrant) (*TemporaryAccessGrant, error)
	ExtendTemporaryAccess(ctx context.Context, id string, expiresAt time.Time) (*TemporaryAccessGrant, error)
	RevokeTemporaryAccess(ctx context.Context, id string) error
	// ExpireTemporaryAccess deletes grants past their expiry and bumps the
	// affected memberships. It runs without a principal.
	ExpireTemporaryAccess(ctx context.Context) (int, error)
}
