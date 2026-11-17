package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rakunlabs/query"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

type memoryAgentStore struct{ agents map[string]*service.Agent }

func (m memoryAgentStore) ListAgents(context.Context, *query.Query) (*service.ListResult[service.Agent], error) {
	out := &service.ListResult[service.Agent]{}
	for _, a := range m.agents {
		out.Data = append(out.Data, *a)
	}
	return out, nil
}
func (m memoryAgentStore) GetAgent(_ context.Context, id string) (*service.Agent, error) {
	return m.agents[id], nil
}
func (m memoryAgentStore) CreateAgent(context.Context, service.Agent) (*service.Agent, error) {
	return nil, nil
}
func (m memoryAgentStore) UpdateAgent(context.Context, string, service.Agent) (*service.Agent, error) {
	return nil, nil
}
func (m memoryAgentStore) DeleteAgent(context.Context, string) error { return nil }

func withMemoryAssets(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := workflow.ConfigureAssetsDir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = workflow.ConfigureAssetsDir("") })
	return filepath.Join(root, "assets")
}

func memoryCall(t *testing.T, s *Server, ctx context.Context, name string, args map[string]any) map[string]any {
	t.Helper()
	raw, err := s.dispatchBuiltinTool(ctx, name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("%s result: %v (%s)", name, err, raw)
	}
	return out
}

// TestMemoryTools: an agent's notes land in its own folder, shared notes are
// visible to another agent, links resolve across the two, a person in Chats
// without an agent has a separate folder, and deleting the account removes
// it.
func TestMemoryTools(t *testing.T) {
	assets := withMemoryAssets(t)
	tools := []string{"memory_write", "memory_read", "memory_search", "memory_list", "memory_links", "memory_daily", "memory_delete"}
	s := &Server{agentStore: memoryAgentStore{agents: map[string]*service.Agent{
		"a1": {ID: "a1", Name: "researcher"}, "a2": {ID: "a2", Name: "writer"},
	}}}
	base := nonHostToolContext(t, "u1", "w1", "r1", "s1", tools...)
	a1 := contextWithAgentID(base, "a1")
	a2 := contextWithAgentID(base, "a2")

	memoryCall(t, s, a1, "memory_write", map[string]any{"note": "Projects/AT", "content": "Gateway; deploys behind [[Turna]]. #project/at", "tags": []any{"work"}})
	memoryCall(t, s, a1, "memory_write", map[string]any{"note": "Turna", "content": "The service proxy.", "scope": "shared"})
	if _, err := os.Stat(filepath.Join(assets, "memory", "w1", "agents", "a1", "Projects", "AT.md")); err != nil {
		t.Fatalf("agent note not in its folder: %v", err)
	}

	// The other agent sees shared notes, not a1's own.
	got := memoryCall(t, s, a2, "memory_search", map[string]any{"query": "proxy"})
	if got["count"].(float64) != 1 {
		t.Fatalf("shared search: %v", got)
	}
	if got = memoryCall(t, s, a2, "memory_search", map[string]any{"query": "gateway"}); got["count"].(float64) != 0 {
		t.Fatalf("a2 sees a1's notes: %v", got)
	}
	if got = memoryCall(t, s, a1, "memory_search", map[string]any{"query": "#project"}); got["count"].(float64) != 1 {
		t.Fatalf("nested tag search: %v", got)
	}

	links := memoryCall(t, s, a1, "memory_links", map[string]any{"note": "Turna"})
	if back := links["backlinks"].([]any); len(back) != 1 || back[0].(map[string]any)["note"] != "Projects/AT" {
		t.Fatalf("backlinks: %v", links)
	}
	read := memoryCall(t, s, a1, "memory_read", map[string]any{"note": "Projects/AT"})
	if !strings.Contains(read["body"].(string), "[[Turna]]") {
		t.Fatalf("read: %v", read)
	}

	daily := memoryCall(t, s, a1, "memory_daily", map[string]any{"entry": "Mapped the gateway"})
	if !strings.HasPrefix(daily["note"].(string), "daily/") {
		t.Fatalf("daily: %v", daily)
	}
	if day := memoryCall(t, s, a1, "memory_daily", nil); !strings.Contains(day["body"].(string), "Mapped the gateway") {
		t.Fatalf("daily read: %v", day)
	}

	// Chats without an agent: the person's own folder.
	memoryCall(t, s, base, "memory_write", map[string]any{"note": "Prefs", "content": "Likes short answers."})
	userDir := filepath.Join(assets, "memory", "w1", "users", "u1")
	if _, err := os.Stat(filepath.Join(userDir, "Prefs.md")); err != nil {
		t.Fatalf("user note: %v", err)
	}
	if got := memoryCall(t, s, base, "memory_list", nil); got["total"].(float64) != 2 {
		t.Fatalf("user list (own + shared): %v", got)
	}

	// Bad names never leave the vault.
	if _, err := s.dispatchBuiltinTool(a1, "memory_write", map[string]any{"note": "../../escape", "content": "x"}); err == nil {
		t.Fatal("path traversal accepted")
	}
	// An agent the run cannot see is refused.
	if _, err := s.dispatchBuiltinTool(contextWithAgentID(base, "ghost"), "memory_list", nil); err == nil {
		t.Fatal("unknown agent accepted")
	}

	memoryCall(t, s, a1, "memory_delete", map[string]any{"note": "Projects/AT"})
	if _, err := s.dispatchBuiltinTool(a1, "memory_read", map[string]any{"note": "Projects/AT"}); err == nil {
		t.Fatal("deleted note still readable")
	}

	s.removeUserMemory("u1")
	if _, err := os.Stat(userDir); !os.IsNotExist(err) {
		t.Fatalf("account notes kept: %v", err)
	}
	if err := removeWorkspaceMemory("w1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(assets, "memory", "w1")); !os.IsNotExist(err) {
		t.Fatalf("workspace vault kept: %v", err)
	}
}

func memoryAPI(t *testing.T, h http.HandlerFunc, ctx context.Context, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader).WithContext(ctx)
	w := httptest.NewRecorder()
	h(w, req)
	return w
}

// TestMemoryAPI: the Files → Memory browser reads an agent's vault, follows
// links into shared, edits with a conflict check, and refuses a member who
// cannot write the agent and an agent the store does not show them.
func TestMemoryAPI(t *testing.T) {
	withMemoryAssets(t)
	s := &Server{agentStore: memoryAgentStore{agents: map[string]*service.Agent{
		"a1": {ID: "a1", Name: "researcher"},
	}}}
	tools := nonHostToolContext(t, "u1", "w1", "r1", "s1", "memory_write")
	memoryCall(t, s, contextWithAgentID(tools, "a1"), "memory_write", map[string]any{"note": "Projects/AT", "content": "Behind [[Turna]]. #ops"})
	memoryCall(t, s, contextWithAgentID(tools, "a1"), "memory_write", map[string]any{"note": "Turna", "content": "Proxy.", "scope": "shared"})

	reader := service.WithAccessPrincipal(t.Context(), service.AccessPrincipal{UserID: "u1", WorkspaceID: "w1", Role: "viewer"})
	writer := service.WithAccessPrincipal(t.Context(), service.AccessPrincipal{UserID: "u1", WorkspaceID: "w1", Grants: []service.AccessGrant{{Capability: "agents.write"}}})

	w := memoryAPI(t, s.ListMemoryVaultsAPI, reader, http.MethodGet, "/", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"agent:a1"`) {
		t.Fatalf("vaults: %d %s", w.Code, w.Body.String())
	}
	w = memoryAPI(t, s.ListMemoryNotesAPI, reader, http.MethodGet, "/?vault=agent:a1&q=%23ops", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"note":"Projects/AT"`) {
		t.Fatalf("search: %d %s", w.Code, w.Body.String())
	}
	w = memoryAPI(t, s.GetMemoryNoteAPI, reader, http.MethodGet, "/?vault=agent:a1&note=Projects/AT", nil)
	var detail struct {
		Raw      string `json:"raw"`
		Writable bool   `json:"writable"`
		Links    struct {
			Outgoing []map[string]string `json:"outgoing"`
		} `json:"links"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &detail)
	if w.Code != http.StatusOK || detail.Writable || len(detail.Links.Outgoing) != 1 || detail.Links.Outgoing[0]["scope"] != "shared" {
		t.Fatalf("note: %d %s", w.Code, w.Body.String())
	}
	w = memoryAPI(t, s.ResolveMemoryLinkAPI, reader, http.MethodGet, "/?vault=agent:a1&from=agent:a1&target=Turna", nil)
	if !strings.Contains(w.Body.String(), `"scope":"shared"`) {
		t.Fatalf("resolve: %s", w.Body.String())
	}

	// Without agents.write the agent's notes are read-only.
	if w = memoryAPI(t, s.PutMemoryNoteAPI, reader, http.MethodPut, "/", map[string]any{"vault": "agent:a1", "note": "Projects/AT", "content": "x", "expect": detail.Raw}); w.Code != http.StatusForbidden {
		t.Fatalf("read-only put: %d", w.Code)
	}
	// A stale editor is refused; the current one saves exactly what it sent.
	stale := "old"
	if w = memoryAPI(t, s.PutMemoryNoteAPI, writer, http.MethodPut, "/", map[string]any{"vault": "agent:a1", "note": "Projects/AT", "content": "x", "expect": stale}); w.Code != http.StatusConflict {
		t.Fatalf("stale put: %d %s", w.Code, w.Body.String())
	}
	edited := "# AT\nNo tags now.\n"
	if w = memoryAPI(t, s.PutMemoryNoteAPI, writer, http.MethodPut, "/", map[string]any{"vault": "agent:a1", "note": "Projects/AT", "content": edited, "expect": detail.Raw}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"tags":[]`) {
		t.Fatalf("put: %d %s", w.Code, w.Body.String())
	}
	// An agent the store does not show (e.g. someone else's personal agent).
	if w = memoryAPI(t, s.ListMemoryNotesAPI, reader, http.MethodGet, "/?vault=agent:theirs", nil); w.Code != http.StatusNotFound {
		t.Fatalf("hidden agent: %d %s", w.Code, w.Body.String())
	}
	if w = memoryAPI(t, s.ListMemoryNotesAPI, reader, http.MethodGet, "/?vault=agent:..%2Fx", nil); w.Code != http.StatusNotFound {
		t.Fatalf("unsafe agent id: %d", w.Code)
	}
	// Own notes are always writable.
	if w = memoryAPI(t, s.PutMemoryNoteAPI, reader, http.MethodPut, "/", map[string]any{"vault": "me", "note": "Mine", "content": "hello", "expect": ""}); w.Code != http.StatusOK {
		t.Fatalf("own put: %d %s", w.Code, w.Body.String())
	}
	if w = memoryAPI(t, s.DeleteMemoryNoteAPI, reader, http.MethodDelete, "/?vault=me&note=Mine", nil); w.Code != http.StatusOK {
		t.Fatalf("own delete: %d", w.Code)
	}
}
