package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/blob"
	"github.com/rakunlabs/at/internal/service/workflow"
)

const maxTaskArtifacts = 16

// deliverTaskArtifacts copies only the files selected by the agent. The task
// directory also contains inputs and intermediate files that are not deliverables.
func (s *Server) deliverTaskArtifacts(ctx context.Context, task *service.Task, argument any) (string, error) {
	var paths []string
	raw, err := json.Marshal(argument)
	if err != nil || json.Unmarshal(raw, &paths) != nil || len(paths) > maxTaskArtifacts {
		return "", fmt.Errorf("artifact_paths must be an array of up to %d file paths", maxTaskArtifacts)
	}
	if len(paths) == 0 {
		return "", nil
	}
	enabled, err := s.isFeatureEnabled(ctx, service.FeatureFiles)
	if err != nil || !enabled {
		return "", fmt.Errorf("the Files feature is unavailable")
	}
	principal, workspaceRoot, ok := service.ExecutionFromContext(ctx)
	workDir := workflow.WorkDirFromContext(ctx)
	if !ok || principal.WorkspaceID == "" || principal.WorkspaceID != task.WorkspaceID || workDir == "" {
		return "", fmt.Errorf("artifact delivery requires a workspace-bound task work directory")
	}
	relativeWorkDir, err := filepath.Rel(workspaceRoot, workDir)
	if err != nil || relativeWorkDir == "." || !filepath.IsLocal(relativeWorkDir) {
		return "", fmt.Errorf("task work directory is outside the execution workspace")
	}
	if task.ID == "" || path.Base(task.ID) != task.ID {
		return "", fmt.Errorf("invalid task ID")
	}

	folder := "tasks/" + task.ID
	objects, target, settings, err := s.openFilesStorage(ctx)
	if err != nil {
		return "", err
	}
	type artifactSource struct{ source, destination string }
	sources := make([]artifactSource, 0, len(paths))
	names := make(map[string]bool, len(paths))
	for _, source := range paths {
		rel := source
		if filepath.IsAbs(rel) {
			rel, err = filepath.Rel(workDir, rel)
			if err != nil {
				return "", fmt.Errorf("resolve artifact path %q: %w", source, err)
			}
		}
		rel, err = normalizeStorageFilePath(filepath.ToSlash(rel), false)
		if err != nil {
			return "", fmt.Errorf("artifact %q must be inside the task work directory: %w", source, err)
		}
		name := path.Base(rel)
		if names[name] {
			return "", fmt.Errorf("artifact filename is repeated: %q", name)
		}
		names[name] = true
		destination := folder + "/" + name
		if err := blob.ValidateKey(storageFilesRoot(settings, principal.WorkspaceID) + destination); err != nil {
			return "", fmt.Errorf("invalid artifact filename %q: %w", name, err)
		}
		sources = append(sources, artifactSource{filepath.Join(relativeWorkDir, rel), destination})
	}
	for i, src := range sources {
		if err := storeTaskArtifact(ctx, objects, target, settings, principal, src.source, src.destination); err != nil {
			if i == 0 {
				folder = ""
			}
			return folder, fmt.Errorf("deliver %q: %w", path.Base(src.destination), err)
		}
	}
	return folder, nil
}

func storeTaskArtifact(ctx context.Context, objects service.StorageObjectStorer, target blob.Store, settings service.StorageSettings, principal service.ExecutionProvenance, source, destination string) error {
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "file", Name: "files.write", Path: destination}); err != nil {
		return err
	}
	root, name, err := service.OpenExecutionRoot(ctx, source, false)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck
	file, err := service.OpenExecutionFile(root, name, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("open task output: %w", err)
	}
	defer file.Close() //nolint:errcheck
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect task output: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("task output must be a non-empty regular file")
	}
	// Do not read past the size observed when the completed file was opened.
	content := io.NewSectionReader(file, 0, info.Size())
	contentType, size, checksum, err := inspectStorageFile(content)
	if err != nil {
		return fmt.Errorf("read task output: %w", err)
	}
	current, err := file.Stat()
	if err != nil {
		return fmt.Errorf("recheck task output: %w", err)
	}
	if size != info.Size() || current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
		return fmt.Errorf("task output changed while reading; finish writing it before delivery")
	}
	key := storageFilesRoot(settings, principal.WorkspaceID) + destination
	if err := target.PutReader(ctx, key, contentType, content, size, checksum); err != nil {
		return fmt.Errorf("storage rejected the task output")
	}
	_, err = objects.PutStorageObject(ctx, service.StoredObject{
		WorkspaceID: principal.WorkspaceID, OwnerUserID: principal.UserID,
		Namespace: service.StorageNamespaceFiles, Path: destination,
		Backend: settings.Backend, StorageKey: key, ContentType: contentType,
		SizeBytes: size, Checksum: checksum,
	})
	if err != nil {
		return fmt.Errorf("record stored task output: %w", err)
	}
	return nil
}

func taskArtifactFolderLink(folder string) string {
	return "[Open in Files](#/files?" + url.Values{"path": {folder}}.Encode() + ")"
}
