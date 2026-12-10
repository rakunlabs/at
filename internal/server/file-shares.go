package server

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// Files page share links. A link names one workspace file and carries its own
// random key, so whoever has it can download the file without an account
// until it expires or is revoked. Only the key's SHA-256 is stored.

func (s *Server) fileShareStore(w http.ResponseWriter) (service.FileShareStorer, bool) {
	shares, ok := s.store.(service.FileShareStorer)
	if !ok {
		http.Error(w, "file sharing is not available", http.StatusServiceUnavailable)
	}
	return shares, ok
}

func fileShareURLPath(key string) string {
	return "gateway/v1/shared-files/" + key
}

// StorageFileSharesAPI handles GET (list, ?path=) and POST (create) on
// /api/v1/storage/files/shares.
func (s *Server) StorageFileSharesAPI(w http.ResponseWriter, r *http.Request) {
	shares, ok := s.fileShareStore(w)
	if !ok {
		return
	}
	if r.Method == http.MethodGet {
		logicalPath, err := normalizeStorageFilePath(r.URL.Query().Get("path"), true)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _, _, principal, ok := s.durableStorage(w, r, "files.read", logicalPath)
		if !ok {
			return
		}
		items, err := shares.ListFileShares(r.Context(), principal.WorkspaceID, logicalPath)
		if err != nil {
			slog.Error("list file shares failed", "error", err)
			http.Error(w, "could not list share links", http.StatusInternalServerError)
			return
		}
		httpResponseJSON(w, map[string]any{"data": items}, http.StatusOK)
		return
	}

	var req struct {
		Path             string `json:"path"`
		ExpiresInSeconds int64  `json:"expires_in_seconds"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	logicalPath, err := normalizeStorageFilePath(req.Path, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ttl := service.FileShareDefaultTTL
	if req.ExpiresInSeconds > 0 {
		ttl = time.Duration(req.ExpiresInSeconds) * time.Second
	}
	if ttl < service.FileShareMinTTL || ttl > service.FileShareMaxTTL {
		http.Error(w, "expiry must be between 5 minutes and 30 days", http.StatusBadRequest)
		return
	}
	// Sharing exposes the file outside the workspace, so it needs write access.
	_, target, settings, principal, ok := s.durableStorage(w, r, "files.write", logicalPath)
	if !ok {
		return
	}
	reader, _, err := target.Get(r.Context(), storageFilesRoot(settings, principal.WorkspaceID)+logicalPath)
	if errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "storage could not read the file", http.StatusBadGateway)
		return
	}
	_ = reader.Close()

	key, hash := newGatewayMediaKey()
	if key == "" {
		http.Error(w, "could not generate a link", http.StatusInternalServerError)
		return
	}
	link, err := shares.CreateFileShare(r.Context(), service.FileShareLink{
		WorkspaceID: principal.WorkspaceID, Path: logicalPath, CreatedBy: principal.UserID,
		ExpiresAt: time.Now().Add(ttl).UTC().Format(time.RFC3339),
	}, hash)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	slog.Info("file share link created", "workspace", principal.WorkspaceID, "path", logicalPath, "user", principal.UserID, "expires_at", link.ExpiresAt)
	httpResponseJSON(w, map[string]any{"share": link, "url_path": fileShareURLPath(key)}, http.StatusOK)
}

// StorageFileShareDeleteAPI handles DELETE /api/v1/storage/files/shares/{id}.
func (s *Server) StorageFileShareDeleteAPI(w http.ResponseWriter, r *http.Request) {
	shares, ok := s.fileShareStore(w)
	if !ok {
		return
	}
	_, _, _, principal, ok := s.durableStorage(w, r, "files.write", "")
	if !ok {
		return
	}
	if err := shares.DeleteFileShare(r.Context(), principal.WorkspaceID, r.PathValue("id")); err != nil {
		if errors.Is(err, service.ErrFileShareNotFound) {
			http.Error(w, "share link not found", http.StatusNotFound)
			return
		}
		http.Error(w, "could not revoke the link", http.StatusInternalServerError)
		return
	}
	httpResponseJSON(w, map[string]any{"deleted": r.PathValue("id")}, http.StatusOK)
}

// SharedFileAPI handles GET /gateway/v1/shared-files/{key}: the public,
// credential-free download. Unknown, revoked and expired keys answer 404.
func (s *Server) SharedFileAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	shares, ok := s.store.(service.FileShareStorer)
	if !ok {
		http.Error(w, "file sharing is not available", http.StatusServiceUnavailable)
		return
	}
	if enabled, err := s.isFeatureEnabled(r.Context(), service.FeatureFiles); err == nil && !enabled {
		http.Error(w, "link not found or expired", http.StatusNotFound)
		return
	}
	key := r.PathValue("key")
	if len(key) != 64 {
		http.Error(w, "link not found or expired", http.StatusNotFound)
		return
	}
	link, err := shares.ResolveFileShare(r.Context(), gatewayMediaKeyHash(key))
	if errors.Is(err, service.ErrFileShareNotFound) {
		http.Error(w, "link not found or expired", http.StatusNotFound)
		return
	}
	if err != nil {
		slog.Error("resolve file share failed", "error", err)
		http.Error(w, "share lookup failed", http.StatusInternalServerError)
		return
	}
	_, target, settings, err := s.openFilesStorage(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	reader, _, err := target.Get(r.Context(), storageFilesRoot(settings, link.WorkspaceID)+link.Path)
	if errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "link not found or expired", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "storage could not return the file", http.StatusBadGateway)
		return
	}
	defer reader.Close() //nolint:errcheck
	serveStorageReader(w, r, reader, path.Base(link.Path), "attachment")
}
