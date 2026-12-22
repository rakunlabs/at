package server

import (
	"context"
	"slices"

	"github.com/rakunlabs/at/internal/service"
)

// The same narrow surface serves agent loops and workflow agent_call. Never
// attach the selected spaces to the file/shell context or expose browser tools.
func (s *Server) spaceMCPToolset(ctx context.Context, refs []string) *service.CodeModeToolset {
	if len(refs) == 0 {
		return nil
	}
	actor, ok := service.AccessPrincipalFromContext(ctx)
	if !ok || !actor.Allows("agents.execute", service.AccessResource{WorkspaceID: actor.WorkspaceID}) {
		return nil
	}
	if enabled, err := s.isFeatureEnabled(ctx, service.FeatureDeveloperSpaces); err != nil || !enabled {
		return nil
	}
	refs = slices.Clone(refs)
	tools := s.developerMCPToolList(withDeveloperMCPSelection(ctx, refs))
	if len(tools) == 0 {
		return nil
	}
	return &service.CodeModeToolset{Tools: tools, Call: func(callCtx context.Context, name string, args map[string]any) (string, error) {
		if !slices.ContainsFunc(tools, func(t service.Tool) bool { return t.Name == name }) {
			return "", service.ErrAccessDenied
		}
		return s.callDeveloperMCPTool(withDeveloperMCPSelection(callCtx, refs), name, args)
	}}
}

func (m *agentMCPTools) addSpaceTools(ctx context.Context, refs []string) {
	set := m.server.spaceMCPToolset(ctx, refs)
	if set == nil {
		return
	}
	m.spaceTools = make(map[string]*service.CodeModeToolset)
	for _, tool := range set.Tools {
		if m.Owns(tool.Name) || (m.accept != nil && !m.accept(tool)) {
			continue
		}
		m.tools = append(m.tools, tool)
		m.spaceTools[tool.Name] = set
	}
}
