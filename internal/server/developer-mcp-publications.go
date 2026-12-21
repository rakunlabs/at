package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

const sharedSpacePrefix = "dev_mcps_"

func spaceMCPPin(m service.DeveloperMCPServer) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(developerMCPDefinition(m))))
}

// Only fields explicitly previewed by the publisher become template data.
func spaceMCPTemplate(m service.DeveloperMCPServer) service.DeveloperMCPServer {
	m.Headers, m.Env, m.Auth = nil, nil, nil
	m.URL, _, _ = strings.Cut(m.URL, "?")
	m.Path, _, _ = strings.Cut(m.Path, "?")
	return m
}

func (s *Server) DeveloperMCPPublicationsAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.DeveloperMCPPublisher)
	if !ok {
		httpResponse(w, "MCP publication storage unavailable", 503)
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, err := store.ListDeveloperMCPPublications(r.Context(), "")
		if err != nil {
			developerSpaceError(w, err)
			return
		}
		httpResponseJSON(w, items, 200)
		return
	case http.MethodDelete:
		if err := store.UnpublishDeveloperMCP(r.Context(), r.PathValue("id")); err != nil {
			developerSpaceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var req struct {
		Name     string                      `json:"name"`
		Kind     string                      `json:"kind"`
		Tools    []string                    `json:"tools"`
		Template *service.DeveloperMCPServer `json:"template"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid publication", 400)
		return
	}
	h, ok := s.developerRuntimeAdmission(w, r, true)
	if !ok {
		return
	}
	for _, m := range h.space.Config.MCPServers {
		if m.Name != req.Name {
			continue
		}
		pub := service.DeveloperMCPPublication{Space: h.space.ID, Name: m.Name, Kind: req.Kind}
		switch req.Kind {
		case "template":
			template := spaceMCPTemplate(m)
			if req.Template == nil || developerMCPDefinition(*req.Template) != developerMCPDefinition(template) {
				httpResponse(w, "The template changed. Refresh and review it again.", 409)
				return
			}
			pub.Template = &template
		case "live":
			if len(req.Tools) == 0 || len(req.Tools) > 64 || m.Auth != nil {
				httpResponse(w, "Select 1–64 tools from a server without personal OAuth", 400)
				return
			}
			if h.space.ExecutionSuspended || s.developerMCPUsable(h) != nil {
				httpResponse(w, "Start the space first", 409)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), developerMCPInitTime)
			defer cancel()
			entry, err := s.developerMCP.get(ctx, developerMCPKey(h.space, m.Name), developerMCPDefinition(m), s.startDeveloperMCP(h, m))
			if err != nil {
				httpResponse(w, "Check this server before sharing it", 409)
				return
			}
			for _, t := range entry.tools {
				if slices.Contains(req.Tools, t.Name) {
					pub.Tools = append(pub.Tools, service.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
				}
			}
			if len(pub.Tools) != len(req.Tools) {
				httpResponse(w, "Tool list changed; check the server again", 409)
				return
			}
			pub.Pin = spaceMCPPin(m)
		default:
			httpResponse(w, "expected live or template", 400)
			return
		}
		if data, err := json.Marshal(pub); err != nil || len(data) > 256<<10 {
			httpResponse(w, "Publication exceeds 256 KiB", 400)
			return
		}
		if err := store.PublishDeveloperMCP(r.Context(), pub); err != nil {
			httpResponse(w, "Could not publish. Remove any existing publication of this kind first.", 409)
			return
		}
		w.WriteHeader(http.StatusCreated)
		return
	}
	httpResponse(w, "server not found", 404)
}

func sharedSpaceToolName(id, name string) string {
	digest := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%s%s_%x", sharedSpacePrefix, id, digest[:10])
}

func (s *Server) sharedSpaceTools(ctx context.Context) []service.Tool {
	refs, _ := ctx.Value(developerMCPSelectionKey{}).([]string)
	store, ok := s.store.(service.DeveloperMCPPublisher)
	if !ok || !slices.ContainsFunc(refs, func(ref string) bool { return strings.HasPrefix(ref, "shared:") }) {
		return nil
	}
	pubs, err := store.ListDeveloperMCPPublications(ctx, "")
	if err != nil {
		return nil
	}
	var out []service.Tool
	for _, p := range pubs {
		if p.Kind != "live" || !slices.Contains(refs, "shared:"+p.ID) {
			continue
		}
		for _, tool := range p.Tools {
			tool.Description = fmt.Sprintf("[Shared MCP %s · %s] %s", p.Name, tool.Name, tool.Description)
			tool.Name = sharedSpaceToolName(p.ID, tool.Name)
			out = append(out, tool)
		}
	}
	return out
}

// Resolve a publication afresh on every call. Never accept a space ID,
// command or upstream tool name from the subscriber. A fresh client keeps
// stateful MCP sessions separate from the owner and other subscribers.
func (s *Server) callSharedSpaceTool(ctx context.Context, name string, args map[string]any) (string, error) {
	id, _, ok := strings.Cut(strings.TrimPrefix(name, sharedSpacePrefix), "_")
	refs, _ := ctx.Value(developerMCPSelectionKey{}).([]string)
	a, hasActor := service.AccessPrincipalFromContext(ctx)
	if !ok || len(id) != 26 || !hasActor || !slices.Contains(refs, "shared:"+id) || !a.Allows("agents.execute", service.AccessResource{WorkspaceID: a.WorkspaceID}) {
		return "", service.ErrAccessDenied
	}
	store, ok := s.store.(interface {
		service.DeveloperMCPPublisher
		service.DeveloperSpaceStorer
		service.WorkspaceStorer
	})
	if !ok {
		return "", service.ErrAccessDenied
	}
	pubs, err := store.ListDeveloperMCPPublications(ctx, id)
	if err != nil || len(pubs) != 1 || pubs[0].Kind != "live" {
		return "", service.ErrAccessDenied
	}
	p := pubs[0]
	i := slices.IndexFunc(p.Tools, func(t service.Tool) bool { return sharedSpaceToolName(id, t.Name) == name })
	if i < 0 {
		return "", service.ErrAccessDenied
	}
	bound, err := s.bindRuntimePrincipal(ctx, "developer_space")
	if err != nil || service.CheckExecution(bound, service.ExecutionAction{Kind: "resource", Name: "execution.run", ResourceID: p.Space}) != nil {
		return "", service.ErrExecutionDenied
	}
	owner, _, err := store.ResolveWorkspaceAccess(ctx, a.WorkspaceID, p.Owner, "")
	if err != nil || !owner.Allows("agents.execute", service.AccessResource{WorkspaceID: a.WorkspaceID}) {
		return "", service.ErrAccessDenied
	}
	ownerCtx := service.WithAccessPrincipal(bound, owner)
	space, err := store.GetDeveloperSpace(ownerCtx, p.Space)
	if err != nil || space == nil || space.ExecutionSuspended {
		return "", errors.New("shared space unavailable")
	}
	for _, m := range space.Config.MCPServers {
		if m.Name != p.Name || m.Auth != nil || spaceMCPPin(m) != p.Pin {
			continue
		}
		manager, err := s.developerManagerFor(space)
		if err != nil {
			return "", errors.New("shared space offline")
		}
		h, err := s.developerHandleFor(ownerCtx, store, space, manager)
		if err != nil || s.developerMCPUsable(h) != nil {
			return "", errors.New("shared space unavailable")
		}
		callCtx, cancel := context.WithTimeout(bound, developerMCPCallTime)
		defer cancel()
		client, err := s.startDeveloperMCP(h, m)(callCtx)
		if err != nil {
			return "", errors.New("shared MCP server unavailable")
		}
		defer client.Close()
		out, err := client.CallTool(callCtx, p.Tools[i].Name, args)
		if err != nil {
			return "", errors.New("shared MCP tool failed")
		}
		return out, nil
	}
	return "", errors.New("shared MCP definition changed; ask the owner to republish")
}
