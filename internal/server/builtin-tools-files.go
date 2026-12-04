package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/blob"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// Workspace Files live in the storage backend (filesystem or S3), while tools
// run in the execution directory. These two tools are the bridge, so an agent
// can use what a person uploaded to Files and publish its results there,
// independently of where storage is configured.

// executionDestination resolves a tool path against the run's work directory
// (AT_WORK_DIR) when it has one, otherwise against the execution root.
// Authorization and containment are decided later by OpenExecutionRoot.
func executionDestination(ctx context.Context, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || filepath.IsAbs(raw) {
		return raw
	}
	if workDir := workflow.WorkDirFromContext(ctx); workDir != "" {
		return filepath.Join(workDir, raw)
	}
	return raw
}

func (s *Server) execFilesGet(ctx context.Context, args map[string]any) (string, error) {
	logical, err := normalizeStorageFilePath(stringArg(args, "path"), true)
	if err != nil {
		return "", fmt.Errorf("path: %w", err)
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "file", Name: "files.read", Path: logical}); err != nil {
		return "", err
	}
	principal, _, ok := service.ExecutionFromContext(ctx)
	if !ok || principal.WorkspaceID == "" {
		return "", fmt.Errorf("files_get requires a workspace-bound run")
	}
	_, target, settings, err := s.openFilesStorage(ctx)
	if err != nil {
		return "", err
	}
	root := storageFilesRoot(settings, principal.WorkspaceID)

	if lister, ok := target.(blob.DirectoryLister); ok {
		prefix := root
		if logical != "" {
			prefix += logical + "/"
		}
		entries, err := lister.ListDirectory(ctx, prefix)
		if err == nil && (logical == "" || len(entries) > 0) {
			list := make([]map[string]any, 0, len(entries))
			for _, e := range entries {
				list = append(list, map[string]any{"path": strings.TrimPrefix(e.Key, root), "is_dir": e.IsDir, "size": e.Size})
			}
			out, err := json.Marshal(map[string]any{"directory": logical, "entries": list})
			return string(out), err
		}
	}
	if logical == "" {
		return "", fmt.Errorf("path is required")
	}

	reader, _, err := target.Get(ctx, root+logical)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%q was not found in Files", logical)
	}
	if err != nil {
		return "", fmt.Errorf("read %q from Files: %w", logical, err)
	}
	defer reader.Close() //nolint:errcheck

	dest := executionDestination(ctx, stringArg(args, "destination"))
	if dest == "" {
		dest = executionDestination(ctx, path.Base(logical))
	}
	execRoot, name, err := service.OpenExecutionRoot(ctx, dest, true)
	if err != nil {
		return "", err
	}
	defer execRoot.Close() //nolint:errcheck
	if dir := filepath.Dir(name); dir != "." {
		if err := service.MkdirExecutionAll(execRoot, dir, 0o700); err != nil {
			return "", fmt.Errorf("create directory: %w", err)
		}
	}
	size, err := service.ReplaceExecutionFile(execRoot, name, reader)
	if err != nil {
		return "", fmt.Errorf("write %q: %w", dest, err)
	}
	out, err := json.Marshal(map[string]any{"path": logical, "file": dest, "size": size})
	return string(out), err
}

func (s *Server) execFilesPut(ctx context.Context, args map[string]any) (string, error) {
	source := executionDestination(ctx, stringArg(args, "source"))
	if source == "" {
		return "", fmt.Errorf("source is required")
	}
	dir, err := normalizeStorageFilePath(stringArg(args, "path"), true)
	if err != nil {
		return "", fmt.Errorf("path: %w", err)
	}
	name := strings.TrimSpace(stringArg(args, "name"))
	if name == "" {
		name = filepath.Base(source)
	}
	logical, err := normalizeStorageFilePath(path.Join(dir, name), false)
	if err != nil || path.Base(logical) != name {
		return "", fmt.Errorf("invalid file name %q", name)
	}
	principal, _, ok := service.ExecutionFromContext(ctx)
	if !ok || principal.WorkspaceID == "" {
		return "", fmt.Errorf("files_put requires a workspace-bound run")
	}
	objects, target, settings, err := s.openFilesStorage(ctx)
	if err != nil {
		return "", err
	}
	if err := blob.ValidateKey(storageFilesRoot(settings, principal.WorkspaceID) + logical); err != nil {
		return "", fmt.Errorf("invalid Files path %q: %w", logical, err)
	}
	overwrite, _ := args["overwrite"].(bool)
	if !overwrite {
		existing, err := objects.GetStorageObject(ctx, principal.WorkspaceID, service.StorageNamespaceFiles, logical)
		if err != nil && !errors.Is(err, service.ErrStorageObjectNotFound) {
			return "", fmt.Errorf("check %q in Files: %w", logical, err)
		}
		if err == nil && existing != nil {
			return "", fmt.Errorf("%q already exists in Files; pass overwrite=true to replace it", logical)
		}
	}
	if err := storeTaskArtifact(ctx, objects, target, settings, principal, source, logical); err != nil {
		return "", fmt.Errorf("put %q: %w", logical, err)
	}
	out, err := json.Marshal(map[string]any{"path": logical, "link": taskArtifactFolderLink(path.Dir(logical))})
	return string(out), err
}
