package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rakunlabs/ada"
	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/query"
)

type packSourceStoreStub struct {
	sources map[string]*service.PackSource
	deleted []string
}

func (m *packSourceStoreStub) ListPackSources(context.Context, *query.Query) (*service.ListResult[service.PackSource], error) {
	return &service.ListResult[service.PackSource]{}, nil
}

func (m *packSourceStoreStub) GetPackSource(_ context.Context, id string) (*service.PackSource, error) {
	return m.sources[id], nil
}

func (m *packSourceStoreStub) CreatePackSource(context.Context, service.PackSource) (*service.PackSource, error) {
	return nil, nil
}

func (m *packSourceStoreStub) UpdatePackSource(context.Context, string, service.PackSource) (*service.PackSource, error) {
	return nil, nil
}

func (m *packSourceStoreStub) DeletePackSource(_ context.Context, id string) error {
	m.deleted = append(m.deleted, id)
	delete(m.sources, id)

	return nil
}

// The ID in DELETE /pack-sources/{id} is attacker input and, since ada v0.6.0,
// may carry a decoded "/". It must never reach the filesystem unchecked.
func TestDeletePackSourceRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	packsDir := filepath.Join(root, "packs")
	victim := filepath.Join(root, "victim")
	userPack := filepath.Join(packsDir, "mine")
	clone := filepath.Join(packsDir, "_repos", "01JSRC")

	for _, dir := range []string{victim, userPack, clone} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	store := &packSourceStoreStub{sources: map[string]*service.PackSource{
		"01JSRC": {ID: "01JSRC"},
	}}
	s := &Server{packSourceStore: store, config: config.Server{PacksDir: packsDir}}

	mux := ada.NewMux()
	mux.DELETE("/api/v1/pack-sources/{id}", s.DeletePackSourceAPI)

	for _, target := range []string{
		"/api/v1/pack-sources/..",
		"/api/v1/pack-sources/%2E%2E",
		"/api/v1/pack-sources/..%2F..%2Fvictim",
		"/api/v1/pack-sources/..%2Fmine",
		"/api/v1/pack-sources/unknown",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, target, nil))

		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", target, rec.Code)
		}
	}

	for _, dir := range []string{victim, userPack, clone} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s was removed: %v", dir, err)
		}
	}

	if len(store.deleted) != 0 {
		t.Fatalf("store deletes = %v, want none", store.deleted)
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/pack-sources/01JSRC", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("delete existing = %d, want 200", rec.Code)
	}
	if _, err := os.Stat(clone); !os.IsNotExist(err) {
		t.Errorf("clone not removed: %v", err)
	}
}

func TestRepoDirConfinesToReposDir(t *testing.T) {
	s := &Server{config: config.Server{PacksDir: "/packs"}}

	for _, id := range []string{"", ".", "..", "../x", "a/b", `a\b`, "/abs"} {
		if got := s.repoDir(id); got != "" {
			t.Errorf("repoDir(%q) = %q, want \"\"", id, got)
		}
	}

	if got, want := s.repoDir("01JSRC"), filepath.Join("/packs", "_repos", "01JSRC"); got != want {
		t.Errorf("repoDir = %q, want %q", got, want)
	}
}
