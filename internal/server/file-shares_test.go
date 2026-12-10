package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

func TestStorageFoldersAndShareLinks(t *testing.T) {
	store := postgrestest.New(t, nil)
	if _, err := store.SaveStorageSettings(t.Context(), service.StorageSettings{
		Version: 1, Backend: service.StorageBackendFilesystem,
		Filesystem: service.StorageFilesystemSettings{Root: t.TempDir()},
	}); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: store}
	ctx := executiontest.Context(t)
	call := func(handler http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body)).WithContext(ctx)
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}

	// An empty folder is listed, its marker is not, and it can be deleted.
	if w := call(s.StorageFolderCreateAPI, "POST", "/api/v1/storage/files/folder", `{"path":"releases"}`); w.Code != 200 {
		t.Fatalf("create folder: %d %s", w.Code, w.Body.String())
	}
	w := call(s.StorageFileBrowseAPI, "GET", "/api/v1/storage/files/browse?path=releases", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), storageFolderMarker) {
		t.Fatalf("browse folder: %d %s", w.Code, w.Body.String())
	}
	if w := call(s.StorageFileBrowseAPI, "GET", "/api/v1/storage/files/browse?path=.", ""); !strings.Contains(w.Body.String(), `"releases"`) {
		t.Fatalf("folder missing from root: %s", w.Body.String())
	}
	if w := call(s.StorageFileDeleteAPI, "DELETE", "/api/v1/storage/files?path=releases", ""); w.Code != 200 {
		t.Fatalf("delete empty folder: %d %s", w.Code, w.Body.String())
	}

	// Share link round trip.
	upload := httptest.NewRecorder()
	s.StorageFileUploadAPI(upload, storageFileUploadRequest(t, "releases/tool.bin", "program bytes"))
	if upload.Code != 200 {
		t.Fatalf("upload: %d %s", upload.Code, upload.Body.String())
	}
	if w := call(s.StorageFileSharesAPI, "POST", "/api/v1/storage/files/shares", `{"path":"releases/tool.bin","expires_in_seconds":10}`); w.Code != 400 {
		t.Fatalf("too short expiry accepted: %d", w.Code)
	}
	if w := call(s.StorageFileSharesAPI, "POST", "/api/v1/storage/files/shares", `{"path":"releases/missing.bin"}`); w.Code != 404 {
		t.Fatalf("missing file shared: %d", w.Code)
	}
	w = call(s.StorageFileSharesAPI, "POST", "/api/v1/storage/files/shares", `{"path":"releases/tool.bin","expires_in_seconds":3600}`)
	if w.Code != 200 {
		t.Fatalf("create share: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Share   service.FileShareLink `json:"share"`
		URLPath string                `json:"url_path"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	key := strings.TrimPrefix(created.URLPath, "gateway/v1/shared-files/")

	download := func(k string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/gateway/v1/shared-files/"+k, nil)
		r.SetPathValue("key", k)
		w := httptest.NewRecorder()
		s.SharedFileAPI(w, r)
		return w
	}
	got := download(key)
	if got.Code != 200 || got.Body.String() != "program bytes" || !strings.Contains(got.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("public download: %d %q %v", got.Code, got.Body.String(), got.Header())
	}
	if got := download(strings.Repeat("0", 64)); got.Code != 404 {
		t.Fatalf("unknown key: %d", got.Code)
	}

	w = call(s.StorageFileSharesAPI, "GET", "/api/v1/storage/files/shares?path=releases/tool.bin", "")
	if !strings.Contains(w.Body.String(), `"downloads":1`) {
		t.Fatalf("list shares: %s", w.Body.String())
	}

	// Revoking stops the link; deleting the file removes remaining links.
	r := httptest.NewRequest("DELETE", "/api/v1/storage/files/shares/"+created.Share.ID, nil).WithContext(ctx)
	r.SetPathValue("id", created.Share.ID)
	rw := httptest.NewRecorder()
	s.StorageFileShareDeleteAPI(rw, r)
	if rw.Code != 200 || download(key).Code != 404 {
		t.Fatalf("revoke: %d", rw.Code)
	}
	w = call(s.StorageFileSharesAPI, "POST", "/api/v1/storage/files/shares", `{"path":"releases/tool.bin"}`)
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	call(s.StorageFileDeleteAPI, "DELETE", "/api/v1/storage/files?path=releases/tool.bin", "")
	if got := download(strings.TrimPrefix(created.URLPath, "gateway/v1/shared-files/")); got.Code != 404 {
		t.Fatalf("link survived file deletion: %d", got.Code)
	}
}
