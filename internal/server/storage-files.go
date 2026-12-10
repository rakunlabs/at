package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/blob"
)

// storageFolderMarker is an empty object that keeps a folder created from the
// Files page visible: S3 has no directories, only key prefixes. It is hidden
// from listings and removed with its folder.
const storageFolderMarker = ".at-folder"

func normalizeStorageFilePath(raw string, rootOK bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "." {
		if rootOK {
			return "", nil
		}
		return "", errors.New("path is required")
	}
	if strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, '\\') {
		return "", errors.New("path must be relative")
	}
	for _, part := range strings.Split(raw, "/") {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("path contains an invalid segment")
		}
	}
	clean := path.Clean(raw)
	if clean == "." || strings.HasPrefix(clean, "../") {
		return "", errors.New("path must stay inside storage")
	}
	return clean, nil
}

func (s *Server) durableStorage(w http.ResponseWriter, r *http.Request, action, logicalPath string) (service.StorageObjectStorer, blob.Store, service.StorageSettings, service.ExecutionProvenance, bool) {
	if err := service.CheckExecution(r.Context(), service.ExecutionAction{Kind: "file", Name: action, Path: logicalPath}); err != nil {
		fileAccessError(w, err)
		return nil, nil, service.StorageSettings{}, service.ExecutionProvenance{}, false
	}
	principal, _, ok := service.ExecutionFromContext(r.Context())
	if !ok || principal.WorkspaceID == "" {
		http.Error(w, "storage requires a selected workspace", http.StatusForbidden)
		return nil, nil, service.StorageSettings{}, principal, false
	}
	objects, target, settings, err := s.openFilesStorage(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return nil, nil, service.StorageSettings{}, principal, false
	}
	return objects, target, settings, principal, true
}

func (s *Server) openFilesStorage(ctx context.Context) (service.StorageObjectStorer, blob.Store, service.StorageSettings, error) {
	objects, ok := s.store.(service.StorageObjectStorer)
	if !ok {
		return nil, nil, service.StorageSettings{}, errors.New("storage object catalog unavailable")
	}
	settingsStore, ok := s.store.(service.StorageSettingsStorer)
	if !ok {
		return nil, nil, service.StorageSettings{}, errors.New("storage settings unavailable")
	}
	settings, err := settingsStore.GetStorageSettings(ctx)
	if err != nil || settings == nil || !settings.Enabled() {
		return nil, nil, service.StorageSettings{}, errors.New("storage is disabled")
	}
	target, err := blob.New(*settings)
	if err != nil {
		return nil, nil, service.StorageSettings{}, errors.New("storage is misconfigured")
	}
	return objects, target, *settings, nil
}

func storageFilesRoot(settings service.StorageSettings, workspace string) string {
	root := "workspaces/" + workspace + "/files/"
	if settings.Backend == service.StorageBackendS3 {
		root = service.NormalizeStoragePrefix(settings.S3.Prefix) + root
	}
	return root
}

// StorageFileBrowseAPI lists actual backend entries inside the workspace root.
func (s *Server) StorageFileBrowseAPI(w http.ResponseWriter, r *http.Request) {
	dir, err := normalizeStorageFilePath(r.URL.Query().Get("path"), true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, target, settings, principal, ok := s.durableStorage(w, r, "files.read", dir)
	if !ok {
		return
	}
	prefix := dir
	if prefix != "" {
		prefix += "/"
	}
	root := storageFilesRoot(settings, principal.WorkspaceID)
	lister, supported := target.(blob.DirectoryLister)
	if !supported {
		http.Error(w, "storage does not support browsing", http.StatusServiceUnavailable)
		return
	}
	stored, err := lister.ListDirectory(r.Context(), root+prefix)
	if err != nil {
		http.Error(w, "could not list storage files: "+err.Error(), http.StatusBadGateway)
		return
	}
	entries := make(map[string]fileEntry)
	for _, object := range stored {
		logical := strings.TrimPrefix(object.Key, root)
		name := path.Base(logical)
		if name == storageFolderMarker {
			continue
		}
		modified := ""
		if !object.Modified.IsZero() {
			modified = object.Modified.UTC().Format(time.RFC3339Nano)
		}
		entries[name] = fileEntry{Name: name, Path: logical, IsDir: object.IsDir, Size: object.Size, ModTime: modified}
	}
	list := make([]fileEntry, 0, len(entries))
	for _, entry := range entries {
		list = append(list, entry)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].IsDir != list[j].IsDir {
			return list[i].IsDir
		}
		return list[i].Name < list[j].Name
	})
	parent := "."
	if dir != "" {
		parent = path.Dir(dir)
	}
	shown := dir
	if shown == "" {
		shown = "."
	}
	httpResponseJSON(w, map[string]any{"path": shown, "parent": parent, "entries": list}, http.StatusOK)
}

func (s *Server) StorageFileUploadAPI(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		http.Error(w, "could not read multipart upload", http.StatusBadRequest)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll() //nolint:errcheck
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file field is required", http.StatusBadRequest)
		return
	}
	defer file.Close() //nolint:errcheck
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = header.Filename
	}
	dir, err := normalizeStorageFilePath(r.FormValue("path"), true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	logicalPath, err := normalizeStorageFilePath(path.Join(dir, name), false)
	if err != nil || path.Base(logicalPath) != name || name == storageFolderMarker {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}
	objects, target, settings, principal, ok := s.durableStorage(w, r, "files.write", logicalPath)
	if !ok {
		return
	}
	contentType, size, checksum, err := inspectStorageFile(file)
	if err != nil || size == 0 {
		http.Error(w, "could not read uploaded file", http.StatusBadRequest)
		return
	}
	key := storageFilesRoot(settings, principal.WorkspaceID) + logicalPath
	if err := target.PutReader(r.Context(), key, contentType, file, size, checksum); err != nil {
		http.Error(w, "storage rejected the upload", http.StatusBadGateway)
		return
	}
	stored, err := objects.PutStorageObject(r.Context(), service.StoredObject{
		WorkspaceID: principal.WorkspaceID, OwnerUserID: principal.UserID,
		Namespace: service.StorageNamespaceFiles, Path: logicalPath,
		Backend: settings.Backend, StorageKey: key, ContentType: contentType,
		SizeBytes: size, Checksum: checksum,
	})
	if err != nil {
		http.Error(w, "could not record uploaded file", http.StatusInternalServerError)
		return
	}
	httpResponseJSON(w, map[string]any{"id": stored.ID, "path": stored.Path, "name": path.Base(stored.Path), "size": stored.SizeBytes}, http.StatusOK)
}

// inspectStorageFile sniffs and hashes a seekable upload without retaining its
// contents in memory. The blob backends need the size and checksum before PUT.
func inspectStorageFile(file io.ReadSeeker) (string, int64, string, error) {
	var head [512]byte
	n, err := io.ReadFull(file, head[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return "", 0, "", err
	}
	hash := sha256.New()
	_, _ = hash.Write(head[:n])
	tail, err := io.Copy(hash, file)
	if err != nil {
		return "", 0, "", err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", 0, "", err
	}
	contentType, _, _ := strings.Cut(http.DetectContentType(head[:n]), ";")
	return contentType, int64(n) + tail, hex.EncodeToString(hash.Sum(nil)), nil
}

func (s *Server) StorageFileServeAPI(w http.ResponseWriter, r *http.Request) {
	logicalPath, err := normalizeStorageFilePath(r.URL.Query().Get("path"), false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, target, settings, principal, ok := s.durableStorage(w, r, "files.read", logicalPath)
	if !ok {
		return
	}
	reader, _, err := target.Get(r.Context(), storageFilesRoot(settings, principal.WorkspaceID)+logicalPath)
	if errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "path not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "storage could not return the file", http.StatusBadGateway)
		return
	}
	defer reader.Close() //nolint:errcheck
	serveStorageReader(w, r, reader, path.Base(logicalPath), "inline")
}

func (s *Server) StorageFileDeleteAPI(w http.ResponseWriter, r *http.Request) {
	logicalPath, err := normalizeStorageFilePath(r.URL.Query().Get("path"), false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	objects, target, settings, principal, ok := s.durableStorage(w, r, "files.write", logicalPath)
	if !ok {
		return
	}
	key := storageFilesRoot(settings, principal.WorkspaceID) + logicalPath
	// Directories are never recursively deleted, including S3 virtual folders.
	lister := target.(blob.DirectoryLister)
	children, err := lister.ListDirectory(r.Context(), key+"/")
	if err != nil && !errors.Is(err, syscall.ENOTDIR) {
		http.Error(w, "could not inspect storage directory", http.StatusBadGateway)
		return
	}
	if len(children) == 1 && path.Base(children[0].Key) == storageFolderMarker {
		if err := target.Delete(r.Context(), key+"/"+storageFolderMarker); err != nil {
			http.Error(w, "storage rejected deletion", http.StatusBadGateway)
			return
		}
		children = nil
	}
	if len(children) > 0 {
		http.Error(w, "directory is not empty", http.StatusConflict)
		return
	}
	if err := target.Delete(r.Context(), key); err != nil {
		http.Error(w, "storage rejected deletion", http.StatusBadGateway)
		return
	}
	if _, err := objects.DeleteStorageObject(r.Context(), principal.WorkspaceID, service.StorageNamespaceFiles, logicalPath); err != nil && !errors.Is(err, service.ErrStorageObjectNotFound) {
		http.Error(w, "file deleted but catalog cleanup failed", http.StatusInternalServerError)
		return
	}
	if shares, ok := s.store.(service.FileShareStorer); ok {
		_ = shares.DeleteFileSharesForPath(r.Context(), principal.WorkspaceID, logicalPath)
	}
	httpResponseJSON(w, map[string]any{"deleted": logicalPath}, http.StatusOK)
}

// serveStorageReader serves a stored file with range support. Remote readers
// lack seeking, so they are staged on disk rather than buffered in memory.
func serveStorageReader(w http.ResponseWriter, r *http.Request, reader io.Reader, name, disposition string) {
	content, ok := reader.(io.ReadSeeker)
	if !ok {
		// ServeContent handles ranges and conditionals. Remote readers lack
		// seeking, so stage them on disk rather than buffering a video in RAM.
		staged, err := os.CreateTemp("", "at-storage-download-*")
		if err != nil {
			http.Error(w, "could not stage stored file", http.StatusServiceUnavailable)
			return
		}
		defer os.Remove(staged.Name()) //nolint:errcheck
		defer staged.Close()           //nolint:errcheck
		if _, err := io.Copy(staged, reader); err != nil {
			http.Error(w, "stored file is incomplete", http.StatusBadGateway)
			return
		}
		content = staged
	}
	var header [512]byte
	if _, err := content.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "could not read stored file", http.StatusBadGateway)
		return
	}
	n, err := io.ReadFull(content, header[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		http.Error(w, "could not read stored file", http.StatusBadGateway)
		return
	}
	if _, err := content.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "could not rewind stored file", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(header[:n]))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disposition, name))
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, name, time.Time{}, content)
}

// StorageFolderCreateAPI handles POST /api/v1/storage/files/folder {path}.
func (s *Server) StorageFolderCreateAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	dir, err := normalizeStorageFilePath(req.Path, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, target, settings, principal, ok := s.durableStorage(w, r, "files.write", dir)
	if !ok {
		return
	}
	if err := target.Put(r.Context(), storageFilesRoot(settings, principal.WorkspaceID)+dir+"/"+storageFolderMarker, "application/octet-stream", []byte{}); err != nil {
		http.Error(w, "storage rejected the folder", http.StatusBadGateway)
		return
	}
	httpResponseJSON(w, map[string]any{"path": dir}, http.StatusOK)
}
