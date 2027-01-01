package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// Developer Space tools of an agent outside channels (Sessions, organization
// tasks, workflows), switched on by AgentConfig.DeveloperRuns. They work in
// the default space of the account the run executes as. The account's own
// personal agent runs ordinary commands at once (Chats' auto mode). A shared
// agent asks for every command, because its author is somebody else and the
// space holds the person's keys. Sessions asks; a run nobody watches refuses.

type developerApprovedKey struct{}

// contextWithDeveloperApproval marks the one call the person just approved.
func contextWithDeveloperApproval(ctx context.Context) context.Context {
	return context.WithValue(ctx, developerApprovedKey{}, true)
}

func developerRunMode(ctx context.Context, agent *service.Agent) string {
	// The owner chose this agent for the task and its worktree.
	if work := taskWorkAgentFromContext(ctx); work != nil && work.agentID == agent.ID {
		return developerModeAuto
	}
	p, _, ok := service.ExecutionFromContext(ctx)
	if ok && agent.OwnerUserID != "" && agent.OwnerUserID == p.UserID {
		return developerModeAuto
	}
	return developerModeAsk
}

func (m *agentMCPTools) developerNeedsApproval(name string, args map[string]any) bool {
	return m.ownsDeveloper(name) && developerCallNeedsApproval(name, args, nil, m.developerMode)
}

// developerRunAllowed refuses runs steered by somebody other than the
// account: bots, webhooks, gateway MCP servers, MCP sign-ins and the agent
// gateway act as an account while outsiders write the messages. A schedule's
// prompt is its owner's own. Channels have their own
// path with approval cards.
func (s *Server) developerRunAllowed(ctx context.Context, agent *service.Agent) bool {
	if agent == nil || isChannelRun(ctx) {
		return false
	}
	if work := taskWorkAgentFromContext(ctx); work != nil && work.agentID == agent.ID {
		return work.project != "" && s.spaceMCPAllowed(ctx)
	}
	if !agent.Config.DeveloperTools || !agent.Config.DeveloperRuns {
		return false
	}
	p, _, ok := service.ExecutionFromContext(ctx)
	if !ok || p.ActorTokenID != "" || p.GrantID != "" {
		return false
	}
	if _, scheduled := workflow.LookupCronRun(ctx); p.ServiceID != "" && !scheduled {
		return false
	}
	return s.spaceMCPAllowed(ctx)
}

var developerReadTools = map[string]bool{
	"dev_projects": true, "dev_read_file": true, "dev_glob": true, "dev_search": true, "dev_lsp": true, "dev_git_status": true, "dev_git_diff": true,
}

func (s *Server) developerRunToolset(ctx context.Context, agent *service.Agent, mode string) *service.CodeModeToolset {
	if !s.developerRunAllowed(ctx, agent) {
		return nil
	}
	tools := slices.DeleteFunc(slices.Clone(developerToolDefs), func(t service.Tool) bool { return developerMCPEdits[t.Name] })
	project := ""
	if work := taskWorkAgentFromContext(ctx); work != nil && work.agentID == agent.ID {
		project = work.project
		if work.readOnly {
			tools = slices.DeleteFunc(tools, func(t service.Tool) bool { return !developerReadTools[t.Name] })
		}
	}
	for i := range tools {
		if tools[i].Name == "dev_bash" {
			tools[i].Description = developerBashDescription + " Some or all commands need the person's approval; where nobody is watching, those are refused."
		}
	}
	// Terminals are kept per session, or per run where there is none.
	scope := sessionIDFromContext(ctx)
	if scope == "" {
		p, _, _ := service.ExecutionFromContext(ctx)
		scope = "run:" + p.RunID
	}
	var mu sync.Mutex
	return &service.CodeModeToolset{Tools: tools, Call: func(ctx context.Context, name string, args map[string]any) (string, error) {
		if !slices.ContainsFunc(tools, func(t service.Tool) bool { return t.Name == name }) {
			return "", fmt.Errorf("unknown tool %q", name)
		}
		if developerCallNeedsApproval(name, args, nil, mode) && ctx.Value(developerApprovedKey{}) == nil {
			return "", errors.New("this command needs a person's approval, which is not available in this run; do not retry or work around it, report what is left to do")
		}
		if sessionIDFromContext(ctx) == "" {
			ctx = contextWithSessionID(ctx, scope)
		}
		mu.Lock()
		current := project
		mu.Unlock()
		run := s.executeDeveloperTool
		if s.channelDeveloperExec != nil {
			run = s.channelDeveloperExec
		}
		result, err := run(ctx, name, args, current)
		if err != nil {
			return "", err
		}
		if _, explicit := args["project"].(string); result.Error == "" && result.Space == "" && (explicit || name == "dev_clone") {
			mu.Lock()
			project = result.Project
			mu.Unlock()
		}
		return developerToolResultText(result), nil
	}}
}

const developerRunPrompt = "## Developer Space\n" +
	"You have Developer Space tools (dev_*). They work in the persistent environment of the person you act for, with their Git keys. " +
	"Use dev_projects to list projects and pass project to choose one; dev_clone brings a repository in. " +
	"Commits are made as that person. Pushing is not a tool: say which project and branch the work is on. " +
	"If a tool reports that the space is stopped or offline, report it; do not work around it."

// addDeveloperTools gives the run the agent's dev_* tools. They stay out of
// Tools, so MCP code mode never hides them and scripts cannot reach them.
func (m *agentMCPTools) addDeveloperTools(ctx context.Context, agent *service.Agent) {
	if agent != nil {
		m.developerMode = developerRunMode(ctx, agent)
	}
	m.developer = m.server.developerRunToolset(ctx, agent, m.developerMode)
}

// DeveloperTools are the agent's dev_* tools, which loops list separately.
func (m *agentMCPTools) DeveloperTools() []service.Tool {
	if m == nil || m.developer == nil {
		return nil
	}
	return m.developer.Tools
}

func (m *agentMCPTools) ownsDeveloper(name string) bool {
	return slices.ContainsFunc(m.DeveloperTools(), func(t service.Tool) bool { return t.Name == name })
}

// workflowAgentExtras serves agent_call nodes what the other loops get from
// agentMCPTools besides plain MCP tools: server instructions, resources and
// skills, and the agent's Developer Space tools.
func (s *Server) workflowAgentExtras(ctx context.Context, req workflow.AgentExtrasRequest) *workflow.AgentExtras {
	m := s.newAgentMCPTools("agent_call", nil)
	m.featuresOnly = true
	m.Connect(ctx, req.MCPSets, req.MCPURLs)
	m.addSpaceFeatures(ctx, append([]string{}, req.SpaceMCP...))
	m.addDeveloperTools(ctx, req.Agent)
	prompt := m.InstructionsPrompt()
	if req.Agent != nil {
		prompt += "\n\n" + s.memoryIndexPrompt(ctx, func(name string) bool { return slices.Contains(req.Agent.Config.BuiltinTools, name) })
	}
	return &workflow.AgentExtras{
		Toolset: service.CodeModeToolset{
			Tools: append(m.ResourceTools(), m.DeveloperTools()...),
			Call: func(ctx context.Context, name string, args map[string]any) (string, error) {
				return m.Call(ctx, name, args, 0)
			},
		},
		Prompt: strings.TrimSpace(prompt),
		Close:  m.Close,
	}
}
