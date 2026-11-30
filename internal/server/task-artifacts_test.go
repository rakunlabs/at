package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
	"github.com/rakunlabs/at/internal/service/workflow"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

func TestTaskCompleteDeliversArtifactsToFiles(t *testing.T) {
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
	ctx := executiontest.WithRoot(t, root)
	principal, _, _ := service.ExecutionFromContext(ctx)
	task := service.Task{ID: "test-task", WorkspaceID: principal.WorkspaceID}
	tasks := &mockTaskStoreForDelegation{tasks: []service.Task{task}}
	s := &Server{store: store, taskStore: tasks}

	workDir := filepath.Join(root, "tasks", task.ID)
	if err := os.MkdirAll(workDir, 0700); err != nil {
		t.Fatal(err)
	}
	preview := filepath.Join(workDir, "preview.txt")
	if err := os.WriteFile(preview, []byte("preview media"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx = workflow.ContextWithWorkDir(contextWithTaskID(ctx, task.ID), workDir)
	args := map[string]any{"result": "Review draft", "artifact_paths": []any{preview}}
	if _, err := s.execTaskComplete(ctx, args); err != nil {
		t.Fatal(err)
	}
	result, err := tasks.GetTask(ctx, task.ID)
	if err != nil || result.Status != service.TaskStatusDone || !strings.Contains(result.Result, "[Open in Files](#/files?path=tasks%2Ftest-task)") {
		t.Fatalf("completed task = %+v, %v", result, err)
	}
	object, err := store.GetStorageObject(ctx, task.WorkspaceID, service.StorageNamespaceFiles, "tasks/test-task/preview.txt")
	if err != nil || object.SizeBytes != int64(len("preview media")) {
		t.Fatalf("stored artifact = %+v, %v", object, err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/storage/files/serve?path=tasks/test-task/preview.txt", nil).WithContext(ctx)
	recorder := httptest.NewRecorder()
	s.StorageFileServeAPI(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "preview media" {
		t.Fatalf("artifact download = %d %q", recorder.Code, recorder.Body.String())
	}

	// A sparse source exceeds the former cap without constructing a large
	// request or response in the test. Verify seeking near its end.
	const largeSize = 65 << 20
	large, err := os.Create(filepath.Join(workDir, "long-video.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := large.WriteAt([]byte("END"), largeSize-3)
	closeErr := large.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write large fixture: %v, %v", writeErr, closeErr)
	}
	if _, err := s.execTaskComplete(ctx, map[string]any{"result": "Long video", "artifact_paths": []string{"long-video.mp4"}}); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodGet, "/api/v1/storage/files/serve?path=tasks/test-task/long-video.mp4", nil).WithContext(ctx)
	request.Header.Set("Range", "bytes=-3")
	recorder = httptest.NewRecorder()
	s.StorageFileServeAPI(recorder, request)
	if recorder.Code != http.StatusPartialContent || recorder.Body.String() != "END" {
		t.Fatalf("large artifact range = %d %q", recorder.Code, recorder.Body.String())
	}

	args["artifact_paths"] = []any{"preview.txt", "missing.txt"}
	outcome, err := s.execTaskComplete(ctx, args)
	result, _ = tasks.GetTask(ctx, task.ID)
	if err != nil || !strings.Contains(outcome, `"status":"blocked"`) || result.Status != service.TaskStatusBlocked ||
		!strings.Contains(result.Result, "Partial delivery: [Open in Files]") {
		t.Fatalf("delivery failure = %s, %+v, %v", outcome, result, err)
	}
	if _, err := s.deliverTaskArtifacts(ctx, &task, []string{filepath.Join(root, "assets", "other.txt")}); err == nil {
		t.Fatal("accepted a path outside the task work directory")
	}
}
