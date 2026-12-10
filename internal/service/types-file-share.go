package service

import (
	"context"
	"errors"
	"time"
)

// FileShareLink is a credential-free download link for one workspace Files
// path. Only the SHA-256 of the link key is stored; the key is shown once.
type FileShareLink struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Path        string `json:"path"`
	CreatedBy   string `json:"created_by"`
	CreatedAt   string `json:"created_at"`
	ExpiresAt   string `json:"expires_at"`
	Downloads   int64  `json:"downloads"`
}

const (
	FileShareDefaultTTL = 7 * 24 * time.Hour
	FileShareMinTTL     = 5 * time.Minute
	FileShareMaxTTL     = 30 * 24 * time.Hour
	// FileShareMaxPerPath bounds live links on one file.
	FileShareMaxPerPath = 20
)

var ErrFileShareNotFound = errors.New("file share not found")

type FileShareStorer interface {
	CreateFileShare(ctx context.Context, link FileShareLink, keyHash string) (*FileShareLink, error)
	ListFileShares(ctx context.Context, workspaceID, path string) ([]FileShareLink, error)
	DeleteFileShare(ctx context.Context, workspaceID, id string) error
	// DeleteFileSharesForPath removes every link on path, used when the file goes.
	DeleteFileSharesForPath(ctx context.Context, workspaceID, path string) error
	// ResolveFileShare returns an unexpired link by key hash and counts the
	// download. It takes no principal: the key is the credential.
	ResolveFileShare(ctx context.Context, keyHash string) (*FileShareLink, error)
}
