package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"path/filepath"
)

// FolderStore keeps empty folders visible. Object stores have no
// directories, only key prefixes, so S3 and GCS use the convention their own
// consoles (and turna's filemanager) use: a zero-byte object named
// "<folder>/". Directory listings already skip it, because its name relative
// to the folder is empty. The filesystem backend makes a real directory.
type FolderStore interface {
	// CreateFolder makes key (no trailing slash) an empty, listed folder.
	CreateFolder(ctx context.Context, key string) error
	// DeleteFolderMarker removes the "<key>/" marker; a missing one is fine.
	DeleteFolderMarker(ctx context.Context, key string) error
}

var (
	_ FolderStore = (*filesystemStore)(nil)
	_ FolderStore = (*s3Store)(nil)
	_ FolderStore = (*gcsStore)(nil)
)

func (f *filesystemStore) CreateFolder(_ context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	root, err := f.open()
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck
	if err := rejectStorageSymlinks(root, key); err != nil {
		return err
	}
	return root.MkdirAll(filepath.FromSlash(key), 0o700)
}

// DeleteFolderMarker is a no-op: removing the (empty) directory itself is
// Delete's job.
func (f *filesystemStore) DeleteFolderMarker(context.Context, string) error { return nil }

func (s *s3Store) CreateFolder(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	sum := sha256.Sum256(nil)
	resp, err := s.doReader(ctx, http.MethodPut, s.objectURL(key+"/"), http.NoBody, 0, "application/x-directory", hex.EncodeToString(sum[:]))
	if err != nil {
		return err
	}
	return s3Drain(resp)
}

func (s *s3Store) DeleteFolderMarker(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	resp, err := s.do(ctx, http.MethodDelete, s.objectURL(key+"/"), nil, "")
	if err != nil {
		var status *s3StatusError
		if errors.As(err, &status) && status.code == http.StatusNotFound {
			return nil
		}
		return err
	}
	return s3Drain(resp)
}

func (g *gcsStore) CreateFolder(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	return g.upload(ctx, key+"/", "application/x-directory", http.NoBody, 0)
}

func (g *gcsStore) DeleteFolderMarker(ctx context.Context, key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	return g.deleteObject(ctx, key+"/")
}
