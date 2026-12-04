package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
	"github.com/rakunlabs/at/internal/service/workflow"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

func TestFilesGetPutRoundTrip(t *testing.T) {
	executiontest.RequireExecutionFileAccess(t)
	store := postgrestest.New(t, nil)
	if _, err := store.SaveStorageSettings(t.Context(), service.StorageSettings{
		Version:    1,
		Backend:    service.StorageBackendFilesystem,
		Filesystem: service.StorageFilesystemSettings{Root: t.TempDir()},
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	workDir := filepath.Join(root, "tasks", "t1")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "preview.mp4"), []byte("video bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := workflow.ContextWithWorkDir(executiontest.WithRoot(t, root), workDir)
	s := &Server{store: store}

	out, err := s.execFilesPut(ctx, map[string]any{"source": "preview.mp4", "path": "qbl/pilot"})
	if err != nil {
		t.Fatalf("files_put: %v", err)
	}
	if !strings.Contains(out, `"path":"qbl/pilot/preview.mp4"`) {
		t.Fatalf("files_put result = %s", out)
	}
	if _, err := s.execFilesPut(ctx, map[string]any{"source": "preview.mp4", "path": "qbl/pilot"}); err == nil {
		t.Fatal("files_put replaced an existing file without overwrite")
	}
	if _, err := s.execFilesPut(ctx, map[string]any{"source": "preview.mp4", "path": "qbl/pilot", "overwrite": true}); err != nil {
		t.Fatalf("files_put overwrite: %v", err)
	}
	if _, err := s.execFilesPut(ctx, map[string]any{"source": filepath.Join(t.TempDir(), "x"), "path": "qbl"}); err == nil {
		t.Fatal("files_put read a file outside the execution root")
	}
	if _, err := s.execFilesPut(ctx, map[string]any{"source": "preview.mp4", "path": "../escape"}); err == nil {
		t.Fatal("files_put accepted a traversal path")
	}

	listing, err := s.execFilesGet(ctx, map[string]any{"path": "qbl/pilot"})
	if err != nil {
		t.Fatalf("files_get list: %v", err)
	}
	var dir struct {
		Entries []struct {
			Path string `json:"path"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(listing), &dir); err != nil || len(dir.Entries) != 1 || dir.Entries[0].Path != "qbl/pilot/preview.mp4" {
		t.Fatalf("files_get list = %s, %v", listing, err)
	}

	if _, err := s.execFilesGet(ctx, map[string]any{"path": "qbl/pilot/preview.mp4", "destination": "inputs/ref.mp4"}); err != nil {
		t.Fatalf("files_get download: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(workDir, "inputs", "ref.mp4"))
	if err != nil || string(got) != "video bytes" {
		t.Fatalf("downloaded = %q, %v", got, err)
	}
	if _, err := s.execFilesGet(ctx, map[string]any{"path": "qbl/missing.mp4"}); err == nil {
		t.Fatal("files_get returned a missing file")
	}
}
