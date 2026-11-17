package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/memoryvault"
)

// Memory browser API (Files → Memory). A vault ID names one scope:
// "me" (the caller's own notes), "shared", or "agent:<id>". Each vault is
// read together with "shared", which is where links resolve when they are
// not in the vault itself. Reading needs agents.read; an agent's notes need
// that agent to be visible to the caller (personal agents only to their
// owner), and changing them needs agents.write unless it is the caller's own
// personal agent.

const (
	memoryVaultMe     = "me"
	memoryVaultShared = "shared"
	memoryVaultAgent  = "agent:"
)

type memoryVaultInfo struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Kind     string `json:"kind"` // me | shared | agent
	Writable bool   `json:"writable"`
	Notes    int    `json:"notes"`
}

type memoryAPIVault struct {
	vault  memoryvault.Vault
	scope  memoryvault.Scope
	shared memoryvault.Scope
	info   memoryVaultInfo
}

func (v memoryAPIVault) scopes() []memoryvault.Scope {
	if v.scope.Name == memoryVaultShared {
		return []memoryvault.Scope{v.shared}
	}
	return []memoryvault.Scope{v.scope, v.shared}
}

func (v memoryAPIVault) byName(name string) (memoryvault.Scope, bool) {
	switch name {
	case v.scope.Name:
		return v.scope, true
	case v.shared.Name:
		return v.shared, true
	}
	return memoryvault.Scope{}, false
}

func (s *Server) memoryPrincipal(w http.ResponseWriter, r *http.Request) (service.AccessPrincipal, string, bool) {
	p, ok := service.AccessPrincipalFromContext(r.Context())
	if !ok || p.UserID == "" || p.WorkspaceID == "" {
		workspaceError(w, service.ErrWorkspaceRequired)
		return p, "", false
	}
	base, err := memoryVaultBase(p.WorkspaceID)
	if err != nil || !memorySafeID(p.UserID) {
		httpResponse(w, "memory is not available in this workspace", http.StatusForbidden)
		return p, "", false
	}
	return p, base, true
}

func (s *Server) resolveMemoryVault(w http.ResponseWriter, r *http.Request, id string) (*memoryAPIVault, bool) {
	p, base, ok := s.memoryPrincipal(w, r)
	if !ok {
		return nil, false
	}
	v := &memoryAPIVault{
		vault:  memoryvault.Vault{Base: base},
		shared: memoryvault.Scope{Name: memoryVaultShared, Dir: "shared"},
	}
	switch {
	case id == "" || id == memoryVaultMe:
		v.scope = memoryvault.Scope{Name: memoryVaultMe, Dir: "users/" + p.UserID}
		v.info = memoryVaultInfo{ID: memoryVaultMe, Label: "My notes", Kind: "me", Writable: true}
	case id == memoryVaultShared:
		v.scope = v.shared
		v.info = memoryVaultInfo{ID: memoryVaultShared, Label: "Shared", Kind: "shared", Writable: true}
	case strings.HasPrefix(id, memoryVaultAgent):
		agentID := strings.TrimPrefix(id, memoryVaultAgent)
		if !memorySafeID(agentID) || s.agentStore == nil {
			httpResponse(w, "memory vault not found", http.StatusNotFound)
			return nil, false
		}
		agent, err := s.agentStore.GetAgent(r.Context(), agentID)
		if err != nil {
			if workspaceBusinessError(w, err) {
				return nil, false
			}
			httpResponse(w, "could not read the agent", http.StatusInternalServerError)
			return nil, false
		}
		if agent == nil {
			httpResponse(w, "memory vault not found", http.StatusNotFound)
			return nil, false
		}
		v.scope = memoryvault.Scope{Name: id, Dir: "agents/" + agentID}
		v.info = memoryVaultInfo{ID: id, Label: agent.Name, Kind: "agent", Writable: memoryAgentWritable(p, agent)}
	default:
		httpResponse(w, "vault must be me, shared or agent:<id>", http.StatusBadRequest)
		return nil, false
	}
	return v, true
}

func memoryAgentWritable(p service.AccessPrincipal, a *service.Agent) bool {
	if a.OwnerUserID != "" {
		return a.OwnerUserID == p.UserID || p.PlatformAdmin
	}
	return p.Allows("agents.write", service.AccessResource{Kind: "agent", ID: a.ID, WorkspaceID: p.WorkspaceID})
}

func memoryHTTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, memoryvault.ErrNotFound):
		httpResponse(w, "note not found", http.StatusNotFound)
	case errors.Is(err, memoryvault.ErrConflict):
		httpResponse(w, err.Error(), http.StatusConflict)
	case errors.Is(err, memoryvault.ErrInvalid):
		httpResponse(w, err.Error(), http.StatusBadRequest)
	default:
		httpResponse(w, "memory error: "+err.Error(), http.StatusInternalServerError)
	}
}

func memoryCount(v memoryvault.Vault, s memoryvault.Scope) int {
	_, total, err := v.List([]memoryvault.Scope{s}, memoryvault.ListOptions{Limit: 1})
	if err != nil {
		return 0
	}
	return total
}

// ListMemoryVaultsAPI handles GET /api/v1/memory/vaults: the caller's own
// notes, shared notes and every visible agent that has notes.
func (s *Server) ListMemoryVaultsAPI(w http.ResponseWriter, r *http.Request) {
	p, base, ok := s.memoryPrincipal(w, r)
	if !ok {
		return
	}
	vault := memoryvault.Vault{Base: base}
	out := []memoryVaultInfo{
		{ID: memoryVaultMe, Label: "My notes", Kind: "me", Writable: true, Notes: memoryCount(vault, memoryvault.Scope{Name: memoryVaultMe, Dir: "users/" + p.UserID})},
		{ID: memoryVaultShared, Label: "Shared", Kind: "shared", Writable: true, Notes: memoryCount(vault, memoryvault.Scope{Name: memoryVaultShared, Dir: "shared"})},
	}
	if s.agentStore != nil {
		agents, err := s.agentStore.ListAgents(r.Context(), nil)
		if err != nil {
			if workspaceBusinessError(w, err) {
				return
			}
			httpResponse(w, "could not list agents", http.StatusInternalServerError)
			return
		}
		var agentVaults []memoryVaultInfo
		if agents != nil {
			for i := range agents.Data {
				a := &agents.Data[i]
				if !memorySafeID(a.ID) {
					continue
				}
				n := memoryCount(vault, memoryvault.Scope{Name: memoryVaultAgent + a.ID, Dir: "agents/" + a.ID})
				if n == 0 && r.URL.Query().Get("all") != "true" {
					continue
				}
				agentVaults = append(agentVaults, memoryVaultInfo{ID: memoryVaultAgent + a.ID, Label: a.Name, Kind: "agent", Writable: memoryAgentWritable(p, a), Notes: n})
			}
		}
		sort.Slice(agentVaults, func(i, j int) bool {
			return strings.ToLower(agentVaults[i].Label) < strings.ToLower(agentVaults[j].Label)
		})
		out = append(out, agentVaults...)
	}
	httpResponseJSON(w, map[string]any{"vaults": out}, http.StatusOK)
}

// ListMemoryNotesAPI handles GET /api/v1/memory/notes?vault=&q=&tag=&folder=:
// a listing, or a search when q is set. Only the vault itself is listed.
func (s *Server) ListMemoryNotesAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for key := range q {
		switch key {
		case "vault", "q", "tag", "folder", "limit":
		default:
			httpResponse(w, "unknown query parameter "+strconv.Quote(key), http.StatusBadRequest)
			return
		}
	}
	v, ok := s.resolveMemoryVault(w, r, q.Get("vault"))
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	only := []memoryvault.Scope{v.scope}
	if text := strings.TrimSpace(q.Get("q")); text != "" || q.Get("tag") != "" {
		var tags []string
		if t := q.Get("tag"); t != "" {
			tags = []string{t}
		}
		hits, err := v.vault.Search(only, text, memoryvault.SearchOptions{Tags: tags, Folder: q.Get("folder"), Limit: limit})
		if err != nil {
			memoryHTTPError(w, err)
			return
		}
		httpResponseJSON(w, map[string]any{"vault": v.info, "notes": nonNilSummaries(hits), "total": len(hits)}, http.StatusOK)
		return
	}
	if limit <= 0 {
		limit = 200
	}
	notes, total, err := v.vault.List(only, memoryvault.ListOptions{Folder: q.Get("folder"), Limit: limit})
	if err != nil {
		memoryHTTPError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"vault": v.info, "notes": nonNilSummaries(notes), "total": total}, http.StatusOK)
}

func nonNilSummaries(s []memoryvault.Summary) []memoryvault.Summary {
	if s == nil {
		return []memoryvault.Summary{}
	}
	return s
}

// GetMemoryNoteAPI handles GET /api/v1/memory/note?vault=&note=[&scope=]:
// the parsed note, its raw file (for editing) and its links. scope may be
// "shared" to open a shared note reached by a link from another vault.
func (s *Server) GetMemoryNoteAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v, ok := s.resolveMemoryVault(w, r, q.Get("vault"))
	if !ok {
		return
	}
	scope := v.scope
	if name := q.Get("scope"); name != "" {
		if scope, ok = v.byName(name); !ok {
			httpResponse(w, "scope must be the vault or shared", http.StatusBadRequest)
			return
		}
	}
	name := q.Get("note")
	note, err := v.vault.Read(scope, name)
	if err != nil {
		memoryHTTPError(w, err)
		return
	}
	raw, err := v.vault.ReadRaw(scope, name)
	if err != nil {
		memoryHTTPError(w, err)
		return
	}
	links, err := v.vault.LinksOf(v.scopes(), scope.Name, name)
	if err != nil {
		memoryHTTPError(w, err)
		return
	}
	writable := v.info.Writable
	if scope.Name == memoryVaultShared {
		writable = true
	}
	httpResponseJSON(w, map[string]any{"note": note, "raw": raw, "links": links, "writable": writable}, http.StatusOK)
}

// ResolveMemoryLinkAPI handles GET /api/v1/memory/resolve?vault=&from=&target=:
// where a [[link]] in a note of the vault (or shared) points.
func (s *Server) ResolveMemoryLinkAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v, ok := s.resolveMemoryVault(w, r, q.Get("vault"))
	if !ok {
		return
	}
	from := q.Get("from")
	if _, ok := v.byName(from); !ok {
		from = v.scope.Name
	}
	ref, ok, err := v.vault.Resolve(v.scopes(), from, q.Get("target"))
	if err != nil {
		memoryHTTPError(w, err)
		return
	}
	if !ok {
		httpResponseJSON(w, map[string]any{"found": false}, http.StatusOK)
		return
	}
	httpResponseJSON(w, map[string]any{"found": true, "scope": ref.Scope, "note": ref.Note}, http.StatusOK)
}

type memoryPutRequest struct {
	Vault   string  `json:"vault"`
	Scope   string  `json:"scope"`
	Note    string  `json:"note"`
	Content string  `json:"content"`
	Expect  *string `json:"expect"`
}

func (s *Server) memoryWritableScope(w http.ResponseWriter, r *http.Request, vaultID, scopeName string) (*memoryAPIVault, memoryvault.Scope, bool) {
	v, ok := s.resolveMemoryVault(w, r, vaultID)
	if !ok {
		return nil, memoryvault.Scope{}, false
	}
	scope := v.scope
	if scopeName != "" {
		if scope, ok = v.byName(scopeName); !ok {
			httpResponse(w, "scope must be the vault or shared", http.StatusBadRequest)
			return nil, scope, false
		}
	}
	if scope.Name != memoryVaultShared && !v.info.Writable {
		workspaceError(w, service.ErrAccessDenied)
		return nil, scope, false
	}
	return v, scope, true
}

// PutMemoryNoteAPI handles PUT /api/v1/memory/note: store the file as
// edited. expect is the content the editor opened ("" for a new note);
// a different stored content answers 409.
func (s *Server) PutMemoryNoteAPI(w http.ResponseWriter, r *http.Request) {
	var req memoryPutRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, memoryvault.MaxNoteBytes+64<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	v, scope, ok := s.memoryWritableScope(w, r, req.Vault, req.Scope)
	if !ok {
		return
	}
	note, err := v.vault.PutRaw(scope, req.Note, req.Content, req.Expect)
	if err != nil {
		memoryHTTPError(w, err)
		return
	}
	raw, _ := v.vault.ReadRaw(scope, req.Note)
	httpResponseJSON(w, map[string]any{"note": note, "raw": raw}, http.StatusOK)
}

// DeleteMemoryNoteAPI handles DELETE /api/v1/memory/note?vault=&note=[&scope=].
func (s *Server) DeleteMemoryNoteAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v, scope, ok := s.memoryWritableScope(w, r, q.Get("vault"), q.Get("scope"))
	if !ok {
		return
	}
	if err := v.vault.Delete(scope, q.Get("note")); err != nil {
		memoryHTTPError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"deleted": true}, http.StatusOK)
}
