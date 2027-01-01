package server

import (
	"context"
	"log/slog"

	"github.com/rakunlabs/at/internal/service"
)

// spaceMCPClient offers the instructions, resources and skills of an MCP
// server inside a Developer Space to an agent run. It holds no connection:
// every request goes through withDeveloperMCPClient, so a server that was
// restarted, removed or whose space stopped is noticed at the next request.
// Its tools are listed separately, under their dev_mcp_* names.
type spaceMCPClient struct {
	server       *Server
	refs         []string
	tag, name    string
	instructions string
	caps         service.MCPServerCapabilities
}

var (
	_ service.MCPClient         = (*spaceMCPClient)(nil)
	_ service.MCPServerFeatures = (*spaceMCPClient)(nil)
	_ service.MCPSkillFeatures  = (*spaceMCPClient)(nil)
)

func spaceMCPRequest[C, T any](ctx context.Context, c *spaceMCPClient, fn func(context.Context, C) (T, error)) (T, error) {
	var out T
	err := c.server.withDeveloperMCPClient(withDeveloperMCPSelection(ctx, c.refs), c.tag, c.name, func(callCtx context.Context, entry *developerMCPEntry) error {
		client, ok := entry.client.(C)
		if !ok {
			return service.ErrUnsupportedOperation
		}
		var err error
		out, err = fn(callCtx, client)
		return err
	})
	return out, err
}

func (c *spaceMCPClient) ListTools(context.Context) ([]service.Tool, error) { return nil, nil }

func (c *spaceMCPClient) CallTool(context.Context, string, map[string]any) (string, error) {
	return "", service.ErrUnsupportedOperation
}

func (c *spaceMCPClient) Close() error { return nil }

func (c *spaceMCPClient) ServerName() string                          { return c.name }
func (c *spaceMCPClient) Instructions() string                        { return c.instructions }
func (c *spaceMCPClient) Capabilities() service.MCPServerCapabilities { return c.caps }

func (c *spaceMCPClient) ListResources(ctx context.Context) ([]service.MCPResource, []service.MCPResourceTemplate, error) {
	var templates []service.MCPResourceTemplate
	resources, err := spaceMCPRequest(ctx, c, func(ctx context.Context, f service.MCPServerFeatures) ([]service.MCPResource, error) {
		list, t, err := f.ListResources(ctx)
		templates = t
		return list, err
	})
	return resources, templates, err
}

func (c *spaceMCPClient) ReadResource(ctx context.Context, uri string) ([]service.MCPResourceContents, error) {
	return spaceMCPRequest(ctx, c, func(ctx context.Context, f service.MCPServerFeatures) ([]service.MCPResourceContents, error) {
		return f.ReadResource(ctx, uri)
	})
}

func (c *spaceMCPClient) ListPrompts(ctx context.Context) ([]service.MCPPrompt, error) {
	return spaceMCPRequest(ctx, c, func(ctx context.Context, f service.MCPServerFeatures) ([]service.MCPPrompt, error) {
		return f.ListPrompts(ctx)
	})
}

func (c *spaceMCPClient) GetPrompt(ctx context.Context, name string, args map[string]string) (string, []service.MCPPromptMessage, error) {
	var messages []service.MCPPromptMessage
	description, err := spaceMCPRequest(ctx, c, func(ctx context.Context, f service.MCPServerFeatures) (string, error) {
		d, m, err := f.GetPrompt(ctx, name, args)
		messages = m
		return d, err
	})
	return description, messages, err
}

func (c *spaceMCPClient) ListSkills(ctx context.Context) ([]service.MCPSkillEntry, error) {
	return spaceMCPRequest(ctx, c, func(ctx context.Context, f service.MCPSkillFeatures) ([]service.MCPSkillEntry, error) {
		return f.ListSkills(ctx)
	})
}

func (c *spaceMCPClient) GetSkill(ctx context.Context, uri string) (*service.MCPSkillEntry, error) {
	return spaceMCPRequest(ctx, c, func(ctx context.Context, f service.MCPSkillFeatures) (*service.MCPSkillEntry, error) {
		return f.GetSkill(ctx, uri)
	})
}

func (c *spaceMCPClient) ReadDirectory(ctx context.Context, uri string) ([]service.MCPResource, error) {
	return spaceMCPRequest(ctx, c, func(ctx context.Context, f service.MCPSkillFeatures) ([]service.MCPResource, error) {
		return f.ReadDirectory(ctx, uri)
	})
}

// addSpaceFeatures adds the instructions, resources and skills of the
// selected space servers. nil refs follow the context's attached spaces.
// Shared publications are left out: their owner published chosen tools only.
func (m *agentMCPTools) addSpaceFeatures(ctx context.Context, refs []string) {
	s := m.server
	if refs != nil && len(refs) == 0 || !s.spaceMCPAllowed(ctx) {
		return
	}
	selected := developerMCPContext(withDeveloperMCPSelection(ctx, refs))
	spaces, _, err := s.developerAttachedSpaces(selected)
	if err != nil {
		return
	}
	for i := range spaces {
		tag := ""
		if i > 0 {
			tag = developerSpaceTag(spaces[i].ID)
		}
		for _, srv := range selectedDeveloperServers(selected, &spaces[i]) {
			client := &spaceMCPClient{server: s, refs: refs, tag: tag, name: srv.Name}
			_, err := spaceMCPRequest(ctx, client, func(_ context.Context, f service.MCPServerFeatures) (struct{}, error) {
				client.instructions, client.caps = f.Instructions(), f.Capabilities()
				return struct{}{}, nil
			})
			if err != nil {
				slog.Warn(m.logPrefix+": space MCP server unavailable, skipping", "server", srv.Name, "error", err)
				continue
			}
			m.features.add(client, srv.Name)
		}
	}
}
