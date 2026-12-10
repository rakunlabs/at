package server

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/rakunlabs/at/internal/service"
)

// Workspace local MCP servers are personal local MCP servers shared with the
// whole workspace: every Chats member sees them and enables them on their own
// device, and only the creator edits them. As with personal entries the server
// stores and validates but never dials one. Header values are visible to every
// member through reveal, because the browser that dials needs them.

type workspaceLocalMCPList struct {
	Servers []service.WorkspaceLocalMCPServer `json:"servers"`
}

func redactWorkspaceLocalMCPServer(srv service.WorkspaceLocalMCPServer) service.WorkspaceLocalMCPServer {
	srv.LocalMCPServer = redactLocalMCPServers([]service.LocalMCPServer{srv.LocalMCPServer})[0]

	return srv
}

func (s *Server) workspaceLocalMCPAccess(w http.ResponseWriter, r *http.Request) (service.WorkspaceLocalMCPServerStorer, string, bool) {
	_, owner := s.playgroundAccess(w, r)
	if owner == "" {
		return nil, "", false
	}
	store, ok := s.store.(service.WorkspaceLocalMCPServerStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "workspace local MCP storage unavailable")
		return nil, "", false
	}
	actor, ok := service.AccessPrincipalFromContext(r.Context())
	if !ok || actor.WorkspaceID == "" {
		nativeError(w, http.StatusForbidden, "workspace selection is required")
		return nil, "", false
	}

	return store, actor.WorkspaceID, true
}

// WorkspaceLocalMCPServersAPI handles GET/POST
// /api/v1/chats/workspace-local-mcp-servers and PUT/DELETE .../{id}.
func (s *Server) WorkspaceLocalMCPServersAPI(w http.ResponseWriter, r *http.Request) {
	store, workspace, ok := s.workspaceLocalMCPAccess(w, r)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		servers, err := store.ListWorkspaceLocalMCPServers(r.Context(), workspace)
		if err != nil {
			workspaceLocalMCPError(w, err)
			return
		}
		out := make([]service.WorkspaceLocalMCPServer, 0, len(servers))
		for _, srv := range servers {
			out = append(out, redactWorkspaceLocalMCPServer(srv))
		}
		httpResponseJSON(w, workspaceLocalMCPList{Servers: out}, http.StatusOK)
	case http.MethodPost, http.MethodPut:
		var req service.LocalMCPServer
		if !decodePlaygroundBody(w, r, &req) {
			return
		}
		id := r.PathValue("id")
		var prev *service.WorkspaceLocalMCPServer
		if r.Method == http.MethodPut {
			if id == "" {
				nativeError(w, http.StatusBadRequest, "server id is required")
				return
			}
			found, err := store.GetWorkspaceLocalMCPServer(r.Context(), id)
			if err != nil {
				workspaceLocalMCPError(w, err)
				return
			}
			if found == nil || !found.CanEdit {
				nativeError(w, http.StatusNotFound, "workspace local MCP server not found or not owned by you")
				return
			}
			prev = found
			req.ID = id
		} else {
			req.ID = ""
		}

		var stored []service.LocalMCPServer
		if prev != nil {
			stored = []service.LocalMCPServer{prev.LocalMCPServer}
		}
		merged, err := mergeLocalMCPServers(stored, []service.LocalMCPServer{req})
		if err != nil {
			nativeError(w, http.StatusBadRequest, err.Error())
			return
		}
		normalized, err := service.NormalizeLocalMCPServers(merged)
		if err != nil {
			nativeError(w, http.StatusBadRequest, err.Error())
			return
		}
		record := service.WorkspaceLocalMCPServer{LocalMCPServer: normalized[0], WorkspaceID: workspace}

		if r.Method == http.MethodPost {
			created, err := store.CreateWorkspaceLocalMCPServer(r.Context(), record)
			if err != nil {
				workspaceLocalMCPError(w, err)
				return
			}
			httpResponseJSON(w, redactWorkspaceLocalMCPServer(*created), http.StatusCreated)
			return
		}
		updated, err := store.UpdateWorkspaceLocalMCPServer(r.Context(), id, record)
		if err != nil {
			workspaceLocalMCPError(w, err)
			return
		}
		if updated == nil {
			nativeError(w, http.StatusNotFound, "workspace local MCP server not found or not owned by you")
			return
		}
		httpResponseJSON(w, redactWorkspaceLocalMCPServer(*updated), http.StatusOK)
	case http.MethodDelete:
		id := r.PathValue("id")
		if id == "" {
			nativeError(w, http.StatusBadRequest, "server id is required")
			return
		}
		if err := store.DeleteWorkspaceLocalMCPServer(r.Context(), id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				nativeError(w, http.StatusNotFound, "workspace local MCP server not found or not owned by you")
				return
			}
			workspaceLocalMCPError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// WorkspaceLocalMCPServerRevealAPI handles POST
// /api/v1/chats/workspace-local-mcp-servers/{id}/reveal. Any member of the
// workspace admitted to Chats may reveal, since their browser dials it.
func (s *Server) WorkspaceLocalMCPServerRevealAPI(w http.ResponseWriter, r *http.Request) {
	store, _, ok := s.workspaceLocalMCPAccess(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if id == "" {
		nativeError(w, http.StatusBadRequest, "server id is required")
		return
	}
	srv, err := store.GetWorkspaceLocalMCPServer(r.Context(), id)
	if err != nil {
		workspaceLocalMCPError(w, err)
		return
	}
	if srv == nil {
		nativeError(w, http.StatusNotFound, "workspace local MCP server not found")
		return
	}
	headers := srv.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	httpResponseJSON(w, map[string]any{"headers": headers}, http.StatusOK)
}

func workspaceLocalMCPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrLocalMCPNameConflict):
		nativeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, service.ErrAccessDenied):
		nativeError(w, http.StatusForbidden, "workspace local MCP access denied")
	default:
		nativeError(w, http.StatusServiceUnavailable, "workspace local MCP storage unavailable")
	}
}
